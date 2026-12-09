// Package turntest checks a STUN/TURN server the way Janus and clients use it:
// DNS, STUN binding, TURN allocation with shared-secret credentials and a
// relay round trip, over UDP, TCP and TLS.
package turntest

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/pion/logging"
	"github.com/pion/stun/v3"
	"github.com/pion/turn/v4"

	"github.com/commifreak/hpb-live/internal/janus"
)

// Target is one listener of the TURN server.
type Target struct {
	Transport string `json:"transport"` // udp, tcp or tls
	Port      int    `json:"port"`
}

func (t Target) String() string { return t.Transport + ":" + strconv.Itoa(t.Port) }

// ParseTargets parses "udp:3478,tcp:3478,tls:443".
func ParseTargets(s string) ([]Target, error) {
	var out []Target
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if part == "" {
			continue
		}
		tr, ps, ok := strings.Cut(part, ":")
		port, err := strconv.Atoi(ps)
		if !ok || err != nil || port < 1 || port > 65535 {
			return nil, fmt.Errorf("invalid TURN test target %q (expected transport:port)", part)
		}
		switch tr {
		case "udp", "tcp", "tls":
		default:
			return nil, fmt.Errorf("invalid transport in %q (udp, tcp or tls)", part)
		}
		out = append(out, Target{Transport: tr, Port: port})
	}
	return out, nil
}

// Config describes a test run.
type Config struct {
	Server  string // host name or IPv4 address
	Secret  string // shared secret; empty: STUN only
	Targets []Target
	Timeout time.Duration // per step
	Label   string        // user name suffix of the generated credentials
}

// Step is the outcome of one test step.
type Step struct {
	OK    bool    `json:"ok"`
	Ms    float64 `json:"ms,omitempty"`
	Addr  string  `json:"addr,omitempty"`
	Error string  `json:"error,omitempty"`
	Note  string  `json:"note,omitempty"`
	Hint  string  `json:"hint,omitempty"` // short remark shown next to a passed step
}

// TLSInfo describes the server certificate of a TLS listener.
type TLSInfo struct {
	Version     string    `json:"version"`
	Subject     string    `json:"subject,omitempty"`
	Names       []string  `json:"names,omitempty"`
	NotAfter    time.Time `json:"not_after"`
	VerifyError string    `json:"verify_error,omitempty"`
}

// Check is the result for one target.
type Check struct {
	Target
	OK       bool     `json:"ok"` // STUN and allocation (or STUN alone without secret) worked
	Connect  *Step    `json:"connect,omitempty"`
	STUN     *Step    `json:"stun,omitempty"`
	Allocate *Step    `json:"allocate,omitempty"`
	Relay    *Step    `json:"relay,omitempty"`
	TLS      *TLSInfo `json:"tls,omitempty"`
}

// Result is a complete test run.
type Result struct {
	Time       time.Time `json:"time"`
	Server     string    `json:"server"`
	Addresses  []string  `json:"addresses,omitempty"`
	Error      string    `json:"error,omitempty"`
	DurationMs float64   `json:"duration_ms"`
	Checks     []Check   `json:"checks"`
}

var errTimeout = errors.New("no response (timeout)")

// Run tests all targets one after another.
func Run(ctx context.Context, cfg Config) Result {
	start := time.Now()
	res := Result{Time: start.UTC(), Server: cfg.Server, Checks: []Check{}}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 4 * time.Second
	}
	if cfg.Label == "" {
		cfg.Label = "hpb-live-test"
	}
	ip := net.ParseIP(cfg.Server)
	if ip == nil {
		dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		ips, err := net.DefaultResolver.LookupIP(dctx, "ip4", cfg.Server)
		cancel()
		if err != nil || len(ips) == 0 {
			res.Error = "DNS lookup of " + cfg.Server + " failed: " + errString(err)
			res.DurationMs = ms(time.Since(start))
			return res
		}
		for _, a := range ips {
			res.Addresses = append(res.Addresses, a.String())
		}
		ip = ips[0]
	} else {
		res.Addresses = []string{ip.String()}
	}
	// A UDP target (if any) is used to learn this host's mapped address for
	// the relay round trip.
	var udpPort int
	for _, t := range cfg.Targets {
		if t.Transport == "udp" {
			udpPort = t.Port
			break
		}
	}
	for _, t := range cfg.Targets {
		if ctx.Err() != nil {
			break
		}
		res.Checks = append(res.Checks, runCheck(ctx, cfg, ip, udpPort, t))
	}
	res.DurationMs = ms(time.Since(start))
	return res
}

func runCheck(ctx context.Context, cfg Config, ip net.IP, udpPort int, t Target) Check {
	c := Check{Target: t}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(t.Port))

	// Connect
	t0 := time.Now()
	var conn net.PacketConn
	switch t.Transport {
	case "udp":
		pc, err := net.ListenPacket("udp4", "0.0.0.0:0")
		if err != nil {
			c.Connect = &Step{Error: err.Error()}
			return c
		}
		conn = pc
	case "tcp", "tls":
		d := net.Dialer{Timeout: cfg.Timeout}
		dctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		nc, err := d.DialContext(dctx, "tcp4", addr)
		cancel()
		if err != nil {
			c.Connect = &Step{Error: "connect: " + errString(err)}
			return c
		}
		if t.Transport == "tls" {
			tc, info, err := handshake(ctx, nc, cfg.Server, cfg.Timeout)
			c.TLS = info
			if err != nil {
				nc.Close()
				c.Connect = &Step{Error: "TLS handshake: " + errString(err)}
				return c
			}
			nc = tc
		}
		conn = turn.NewSTUNConn(nc)
		c.Connect = &Step{OK: true, Ms: ms(time.Since(t0)), Addr: addr}
	}
	defer conn.Close()

	user, pwd := "", ""
	if cfg.Secret != "" {
		user, pwd = janus.TURNCredentials(cfg.Secret, cfg.Label, time.Now().Add(time.Hour))
	}
	client, err := turn.NewClient(&turn.ClientConfig{
		STUNServerAddr: addr,
		TURNServerAddr: addr,
		Conn:           conn,
		Username:       user,
		Password:       pwd,
		Software:       "hpb-live",
		RTO:            300 * time.Millisecond,
		LoggerFactory:  quietLogger{},
	})
	if err != nil {
		c.STUN = &Step{Error: err.Error()}
		return c
	}
	defer client.Close()
	if err := client.Listen(); err != nil {
		c.STUN = &Step{Error: err.Error()}
		return c
	}
	abort := func() { client.Close(); conn.Close() }

	// STUN binding
	t0 = time.Now()
	var mapped net.Addr
	err = withTimeout(ctx, cfg.Timeout, abort, func() error {
		var e error
		mapped, e = client.SendBindingRequest()
		return e
	})
	if err != nil {
		c.STUN = &Step{Error: errString(err)}
		return c
	}
	c.STUN = &Step{OK: true, Ms: ms(time.Since(t0)), Addr: mapped.String(), Note: "this host's address as seen by the server", Hint: mappedHint(mapped)}
	if cfg.Secret == "" {
		c.OK = true
		c.Allocate = &Step{Note: "skipped: no TURN secret configured"}
		return c
	}

	// TURN allocation
	t0 = time.Now()
	var relay net.PacketConn
	err = withTimeout(ctx, cfg.Timeout, abort, func() error {
		var e error
		relay, e = client.Allocate()
		return e
	})
	if err != nil {
		c.Allocate = &Step{Error: describeAllocErr(err)}
		return c
	}
	defer relay.Close()
	c.Allocate = &Step{OK: true, Ms: ms(time.Since(t0)), Addr: relay.LocalAddr().String(), Note: "relay address"}
	c.OK = true

	c.Relay = relayRoundTrip(ctx, cfg, ip, udpPort, relay)
	return c
}

// relayRoundTrip sends a packet from a separate UDP socket of this host to
// the relay address and back, like a client sending media to a relay
// candidate of Janus.
func relayRoundTrip(ctx context.Context, cfg Config, ip net.IP, udpPort int, relay net.PacketConn) *Step {
	if udpPort == 0 {
		return &Step{Note: "skipped: needs a UDP target to learn this host's public address"}
	}
	peer, err := net.ListenPacket("udp4", "0.0.0.0:0")
	if err != nil {
		return &Step{Error: err.Error()}
	}
	defer peer.Close()
	server := &net.UDPAddr{IP: ip, Port: udpPort}

	// Mapped address of the peer socket.
	mapped, err := stunBinding(peer, server, cfg.Timeout)
	if err != nil {
		return &Step{Error: "STUN from a second socket: " + errString(err)}
	}
	t0 := time.Now()
	// Permission for the peer (pion creates it on the first write).
	if err := withTimeout(ctx, cfg.Timeout, func() { relay.Close() }, func() error {
		_, e := relay.WriteTo([]byte("hpb-live permission"), mapped)
		return e
	}); err != nil {
		return &Step{Error: "create permission: " + errString(err)}
	}

	relayAddr := relay.LocalAddr()
	step := roundTrip(cfg, peer, relay, relayAddr, t0)
	if step.OK {
		step.Note = "relay forwarded in both directions"
		return step
	}
	step.Note = hairpinNote

	// The TURN server announces a public relay address (coturn external-ip,
	// eturnal relay_ipv4_addr) but its relay sockets listen on the address
	// this host reaches it on, e.g. in the same LAN behind a router without
	// hairpin NAT. Clients in that LAN use this path (peer-reflexive
	// candidates), external clients the public address.
	if ra, ok := relayAddr.(*net.UDPAddr); ok && !ra.IP.Equal(ip) {
		lan := &net.UDPAddr{IP: ip, Port: ra.Port}
		if s2 := roundTrip(cfg, peer, relay, lan, time.Now()); s2.OK {
			s2.Hint = "via the TURN server's own address; the public relay address needs hairpin NAT from here"
			s2.Note = fmt.Sprintf("relay forwarded in both directions through the TURN server's own address %s; its public relay address %s is not reachable from this host (no hairpin NAT). External clients use the public address; clients in this network reach Janus through the TURN server's own address, unless the TURN server denies private peers (coturn denied-peer-ip).", lan, ra)
			return s2
		}
	}
	return step
}

// mappedHint explains a STUN result that is not a public address: the TURN
// server sees this host directly, so it reports the local address instead of
// the router's public one. Janus's relay candidates are unaffected.
func mappedHint(a net.Addr) string {
	ua, ok := a.(*net.UDPAddr)
	if !ok {
		return ""
	}
	ip, ok := netip.AddrFromSlice(ua.IP)
	if !ok {
		return ""
	}
	ip = ip.Unmap()
	switch {
	case ip.IsPrivate():
		return "private address: the TURN server is in the same network, no NAT in between (external clients see your router's public address)"
	case ip.Is4() && cgnat.Contains(ip):
		return "shared address (carrier-grade NAT, 100.64.0.0/10): the TURN server is reached inside the provider's network"
	case ip.IsLoopback():
		return "loopback address: the TURN server runs on this host"
	}
	return ""
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// roundTrip sends a packet from peer to target, expects it on the relay
// allocation and sends an answer back through the relay.
func roundTrip(cfg Config, peer, relay net.PacketConn, target net.Addr, t0 time.Time) *Step {
	token := make([]byte, 8)
	_, _ = rand.Read(token)
	ping := []byte("hpb-live ping " + hex.EncodeToString(token))

	var from net.Addr
	buf := make([]byte, 1500)
	deadline := time.Now().Add(cfg.Timeout)
	for time.Now().Before(deadline) && from == nil {
		_, _ = peer.WriteTo(ping, target)
		_ = relay.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		n, a, err := relay.ReadFrom(buf)
		if err == nil && string(buf[:n]) == string(ping) {
			from = a
		}
	}
	if from == nil {
		return &Step{Error: "packet to the relay address did not arrive"}
	}
	pong := append([]byte("pong "), token...)
	deadline = time.Now().Add(cfg.Timeout)
	for time.Now().Before(deadline) {
		_, _ = relay.WriteTo(pong, from)
		_ = peer.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		n, _, err := peer.ReadFrom(buf)
		if err == nil && string(buf[:n]) == string(pong) {
			return &Step{OK: true, Ms: ms(time.Since(t0)), Addr: target.String()}
		}
	}
	return &Step{Error: "relay received the packet, but the answer did not come back"}
}

const hairpinNote = "This check sends from this host to the relay address. If the TURN server and the HPB are behind the same NAT router, it needs hairpin NAT and can fail although external clients work."

func stunBinding(pc net.PacketConn, server net.Addr, timeout time.Duration) (net.Addr, error) {
	msg := stun.MustBuild(stun.TransactionID, stun.BindingRequest, stun.Fingerprint)
	buf := make([]byte, 1500)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := pc.WriteTo(msg.Raw, server); err != nil {
			return nil, err
		}
		_ = pc.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			continue
		}
		res := &stun.Message{Raw: append([]byte(nil), buf[:n]...)}
		if res.Decode() != nil || res.TransactionID != msg.TransactionID {
			continue
		}
		var xor stun.XORMappedAddress
		if err := xor.GetFrom(res); err != nil {
			return nil, err
		}
		return &net.UDPAddr{IP: xor.IP, Port: xor.Port}, nil
	}
	return nil, errTimeout
}

// handshake connects with TLS and records the certificate. Verification
// errors are reported, not fatal: Janus does not verify TURN certificates,
// browsers (turns:) do.
func handshake(ctx context.Context, nc net.Conn, serverName string, timeout time.Duration) (*tls.Conn, *TLSInfo, error) {
	info := &TLSInfo{}
	sni := serverName
	if net.ParseIP(serverName) != nil {
		sni = ""
	}
	tc := tls.Client(nc, &tls.Config{
		ServerName:         sni,
		InsecureSkipVerify: true, //nolint:gosec // verified below, errors are reported
		MinVersion:         tls.VersionTLS12,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				info.VerifyError = "no certificate"
				return nil
			}
			leaf := cs.PeerCertificates[0]
			info.Subject = leaf.Subject.CommonName
			info.Names = leaf.DNSNames
			info.NotAfter = leaf.NotAfter.UTC()
			inter := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				inter.AddCert(c)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{DNSName: serverName, Intermediates: inter}); err != nil {
				info.VerifyError = err.Error()
			}
			return nil
		},
	})
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		return nil, info, err
	}
	info.Version = tls.VersionName(tc.ConnectionState().Version)
	return tc, info, nil
}

func describeAllocErr(err error) string {
	s := errString(err)
	switch {
	case strings.Contains(s, "401"):
		s += " (credentials rejected: the secret does not match the TURN server's static-auth-secret)"
	case strings.Contains(s, "error 400"):
		s += " (bad request; some TURN servers answer wrong credentials this way: check the secret)"
	case strings.Contains(s, "403"):
		s += " (forbidden by the TURN server's policy)"
	case strings.Contains(s, "486"):
		s += " (allocation quota reached)"
	case strings.Contains(s, "508"):
		s += " (no relay port available on the TURN server)"
	}
	return s
}

func withTimeout(ctx context.Context, d time.Duration, abort func(), fn func() error) error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
	case <-ctx.Done():
	}
	abort()
	<-done
	return errTimeout
}

func errString(err error) string {
	if err == nil {
		return "no result"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errTimeout.Error()
	}
	return err.Error()
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// quietLogger drops pion's internal log output.
type quietLogger struct{}

func (quietLogger) NewLogger(string) logging.LeveledLogger { return nopLogger{} }

type nopLogger struct{}

func (nopLogger) Trace(string)          {}
func (nopLogger) Tracef(string, ...any) {}
func (nopLogger) Debug(string)          {}
func (nopLogger) Debugf(string, ...any) {}
func (nopLogger) Info(string)           {}
func (nopLogger) Infof(string, ...any)  {}
func (nopLogger) Warn(string)           {}
func (nopLogger) Warnf(string, ...any)  {}
func (nopLogger) Error(string)          {}
func (nopLogger) Errorf(string, ...any) {}
