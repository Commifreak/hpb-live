package turntest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/turn/v4"
)

const secret = "test-secret"

// startServer runs a pion TURN server on 127.0.0.1 with UDP and TCP on one
// port and TLS on another.
func startServer(t *testing.T) (udpTCPPort, tlsPort int) {
	t.Helper()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := udp.LocalAddr().(*net.UDPAddr).Port
	tcp, err := net.Listen("tcp4", "127.0.0.1:"+itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	tlsL, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}})
	if err != nil {
		t.Fatal(err)
	}
	gen := func() turn.RelayAddressGenerator {
		return &turn.RelayAddressGeneratorStatic{RelayAddress: net.ParseIP("127.0.0.1"), Address: "127.0.0.1"}
	}
	srv, err := turn.NewServer(turn.ServerConfig{
		Realm:             "turn.test",
		AuthHandler:       turn.LongTermTURNRESTAuthHandler(secret, quietLogger{}.NewLogger("")),
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: gen()}},
		ListenerConfigs: []turn.ListenerConfig{
			{Listener: tcp, RelayAddressGenerator: gen()},
			{Listener: tlsL, RelayAddressGenerator: gen()},
		},
		LoggerFactory: quietLogger{},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return port, tlsL.Addr().(*net.TCPAddr).Port
}

func TestRunAllTransports(t *testing.T) {
	port, tlsPort := startServer(t)
	res := Run(context.Background(), Config{
		Server:  "127.0.0.1",
		Secret:  secret,
		Targets: []Target{{"udp", port}, {"tcp", port}, {"tls", tlsPort}},
		Timeout: 3 * time.Second,
	})
	if res.Error != "" || len(res.Checks) != 3 {
		t.Fatalf("unexpected result: %+v", res)
	}
	for _, c := range res.Checks {
		if !c.OK || !c.STUN.OK || !c.Allocate.OK {
			t.Errorf("%s failed: stun=%+v alloc=%+v connect=%+v", c.Target, c.STUN, c.Allocate, c.Connect)
			continue
		}
		if c.Relay == nil || !c.Relay.OK {
			t.Errorf("%s relay round trip failed: %+v", c.Target, c.Relay)
		}
		if !strings.HasPrefix(c.Allocate.Addr, "127.0.0.1:") {
			t.Errorf("%s: unexpected relay address %s", c.Target, c.Allocate.Addr)
		}
	}
	tlsCheck := res.Checks[2]
	if tlsCheck.TLS == nil || tlsCheck.TLS.VerifyError == "" || tlsCheck.TLS.Version == "" {
		t.Errorf("self-signed certificate should be reported: %+v", tlsCheck.TLS)
	}
}

func TestRunWrongSecret(t *testing.T) {
	port, _ := startServer(t)
	res := Run(context.Background(), Config{Server: "127.0.0.1", Secret: "wrong", Targets: []Target{{"udp", port}}, Timeout: 3 * time.Second})
	c := res.Checks[0]
	if c.OK || !c.STUN.OK || c.Allocate == nil || c.Allocate.OK {
		t.Fatalf("expected STUN ok and allocation failure: %+v %+v", c.STUN, c.Allocate)
	}
	if !strings.Contains(c.Allocate.Error, "secret") {
		t.Errorf("error should hint at the secret: %s", c.Allocate.Error)
	}
}

func TestRunUnreachable(t *testing.T) {
	// Nothing listens on this port: UDP times out, TCP is refused.
	l, _ := net.ListenPacket("udp4", "127.0.0.1:0")
	port := l.LocalAddr().(*net.UDPAddr).Port
	l.Close()
	start := time.Now()
	res := Run(context.Background(), Config{Server: "127.0.0.1", Secret: secret, Targets: []Target{{"udp", port}, {"tcp", port}}, Timeout: time.Second})
	if res.Checks[0].OK || res.Checks[0].STUN == nil || res.Checks[0].STUN.Error == "" {
		t.Errorf("udp should fail: %+v", res.Checks[0])
	}
	if res.Checks[1].OK || res.Checks[1].Connect == nil || res.Checks[1].Connect.Error == "" {
		t.Errorf("tcp should fail to connect: %+v", res.Checks[1])
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("timeouts not honoured: %s", time.Since(start))
	}
}

func TestParseTargets(t *testing.T) {
	got, err := ParseTargets("udp:3478, TCP:3478,tls:443")
	if err != nil || len(got) != 3 || got[2] != (Target{"tls", 443}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, bad := range []string{"udp", "dtls:443", "udp:0", "tcp:abc"} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestRunDNSFailure(t *testing.T) {
	res := Run(context.Background(), Config{Server: "does-not-exist.invalid", Targets: []Target{{"udp", 3478}}, Timeout: 2 * time.Second})
	if res.Error == "" || len(res.Checks) != 0 {
		t.Fatalf("expected DNS error: %+v", res)
	}
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "turn.test"},
		DNSNames:     []string{"turn.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func itoa(i int) string { return big.NewInt(int64(i)).String() }

func TestMappedHint(t *testing.T) {
	cases := map[string]string{
		"10.1.2.3":     "private address",
		"192.168.1.20": "private address",
		"100.70.0.1":   "carrier-grade NAT",
		"127.0.0.1":    "loopback",
		"192.0.2.10":   "",
		"203.0.113.5":  "",
	}
	for ip, want := range cases {
		got := mappedHint(&net.UDPAddr{IP: net.ParseIP(ip), Port: 3478})
		if want == "" && got != "" || want != "" && !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
}
