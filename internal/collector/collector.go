// Package collector polls all data sources and produces snapshots.
package collector

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/commifreak/hpb-live/internal/config"
	"github.com/commifreak/hpb-live/internal/janus"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/procfs"
	"github.com/commifreak/hpb-live/internal/signaling"
)

// Collector periodically gathers data and publishes snapshots.
type Collector struct {
	cfg     *config.Config
	version string
	sig     *signaling.Client
	jp      *janusPoller
	fs      *procfs.FS
	salt    []byte

	mu         sync.RWMutex
	latest     *Snapshot
	subs       map[chan *Snapshot]struct{}
	sigPrev    *signalingPrev
	sigHist    []*signalingPrev // last ~3 minutes, for windowed histograms
	sysPrev    *systemPrev
	welcome    *signaling.Welcome
	welcomeAt  time.Time
	lastSig    *signaling.Result
	rawWelcome []byte
	lastSigErr string

	janusMu     sync.Mutex
	janusLatest JanusSnapshot
	janusBusy   bool
	janusConfig JanusConfigStatus
	patchedAt   *time.Time // only used by runJanusConfig
	restartedAt *time.Time // only used by runJanusConfig

	turnMu   sync.Mutex
	turnTest TURNTestSnapshot
}

// New creates a collector. salt is used to hash room tokens and session ids.
func New(cfg *config.Config, version string, salt []byte) *Collector {
	c := &Collector{
		cfg:     cfg,
		version: version,
		sig:     signaling.New(cfg.SignalingURL, cfg.HTTPTimeout),
		fs:      procfs.New(cfg.ProcRoot),
		salt:    salt,
		subs:    map[chan *Snapshot]struct{}{},
	}
	if cfg.JanusEnabled {
		c.jp = newJanusPoller(janus.NewAdmin(cfg.JanusAdminURL, cfg.JanusAdminSecret), cfg.JanusConcurrency, salt)
	}
	return c
}

// Run polls until ctx is cancelled. onSnapshot is called for every snapshot
// (used to persist metrics).
func (c *Collector) Run(ctx context.Context, onSnapshot func(*Snapshot)) {
	if c.jp != nil {
		go c.runJanus(ctx)
		go c.runJanusConfig(ctx)
	}
	if c.cfg.TURNTestInterval > 0 {
		go c.runTURNTests(ctx)
	}
	tick := time.NewTicker(c.cfg.PollInterval)
	defer tick.Stop()
	for {
		snap := c.collect(ctx)
		c.publish(snap)
		if onSnapshot != nil {
			onSnapshot(snap)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Collector) runJanus(ctx context.Context) {
	tick := time.NewTicker(c.cfg.JanusPollInterval)
	defer tick.Stop()
	var lastErr string
	for {
		pctx, cancel := context.WithTimeout(ctx, c.cfg.JanusPollInterval*3)
		js := c.jp.poll(pctx)
		cancel()
		if js.Error != lastErr {
			if js.Error != "" {
				logx.Warnf("janus admin api: %s", js.Error)
			} else if lastErr != "" {
				logx.Infof("janus admin api reachable again")
			}
			lastErr = js.Error
		}
		logx.Debugf("janus poll: sessions=%d handles=%d publishers=%d subscribers=%d took=%dms",
			js.Sessions, js.Handles, js.Totals.Publishers, js.Totals.Subscribers, js.PollMs)
		c.janusMu.Lock()
		c.janusLatest = js
		c.janusMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Collector) collect(ctx context.Context) *Snapshot {
	now := time.Now()
	snap := &Snapshot{Time: now.UTC(), Version: c.version, Interval: c.cfg.PollInterval.Seconds()}

	// Signaling
	needWelcome := c.welcome == nil || time.Since(c.welcomeAt) > 10*time.Minute
	sctx, cancel := context.WithTimeout(ctx, c.cfg.HTTPTimeout+time.Second)
	res, err := c.sig.Fetch(sctx, needWelcome)
	cancel()
	if res != nil && res.Welcome != nil {
		c.welcome, c.welcomeAt = res.Welcome, now
		c.mu.Lock()
		c.rawWelcome = res.RawWelcome
		c.mu.Unlock()
	}
	errStr := ""
	if err != nil {
		errStr = err.Error()
		c.welcome = nil
	}
	if errStr != c.lastSigErr {
		if errStr != "" {
			logx.Warnf("signaling: %s", errStr)
		} else if c.lastSigErr != "" {
			logx.Infof("signaling server reachable again")
		}
		c.lastSigErr = errStr
	}
	var window *signalingPrev
	for _, h := range c.sigHist {
		if now.Sub(h.at) >= 60*time.Second {
			window = h // newest sample that is at least a minute old
		}
	}
	if window == nil && len(c.sigHist) > 0 {
		window = c.sigHist[0]
	}
	snap.Signaling = buildSignaling(res, err, c.sigPrev, window, c.salt, now, c.welcome)
	if err == nil && res.Metrics != nil {
		c.sigPrev = &signalingPrev{at: now, metrics: res.Metrics}
		c.sigHist = append(c.sigHist, c.sigPrev)
		for len(c.sigHist) > 0 && now.Sub(c.sigHist[0].at) > 3*time.Minute {
			c.sigHist = c.sigHist[1:]
		}
	} else if err != nil {
		c.sigPrev = nil
		c.sigHist = nil
	}
	c.mu.Lock()
	c.lastSig = res
	c.mu.Unlock()
	if logx.DebugEnabled() && res != nil {
		logx.Debugf("signaling poll: rooms=%d sessions=%d call_sessions=%d errors=%v",
			snap.Signaling.Rooms, snap.Signaling.Sessions, snap.Signaling.CallSessions, res.Errors)
	}

	// Janus (polled asynchronously)
	if c.jp != nil {
		c.janusMu.Lock()
		snap.Janus = c.janusLatest
		if cfg := c.janusConfig; cfg.State != "" {
			snap.Janus.Config = &cfg
		}
		c.janusMu.Unlock()
		if snap.Janus.PolledAt.IsZero() {
			snap.Janus.Enabled = true
			snap.Janus.Error = "waiting for first poll"
		}
	}
	snap.TURNTest = c.turnTestSnapshot()
	if snap.Janus.Publishers == nil {
		snap.Janus.Publishers = []PublisherInfo{}
	}
	if snap.Janus.Clients == nil {
		snap.Janus.Clients = []ClientInfo{}
	}

	// System
	snap.System, c.sysPrev = buildSystem(c.fs, c.sysPrev, now, c.cfg.NetInterfaces)

	snap.Metrics = c.metrics(snap)
	snap.Alerts = c.alerts(snap)
	return snap
}

func (c *Collector) publish(s *Snapshot) {
	c.mu.Lock()
	c.latest = s
	for ch := range c.subs {
		select {
		case ch <- s:
		default: // slow client: drop this update
		}
	}
	c.mu.Unlock()
}

// Latest returns the most recent snapshot (nil before the first poll).
func (c *Collector) Latest() *Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latest
}

// Subscribe returns a channel receiving every new snapshot.
func (c *Collector) Subscribe() chan *Snapshot {
	ch := make(chan *Snapshot, 2)
	c.mu.Lock()
	c.subs[ch] = struct{}{}
	c.mu.Unlock()
	return ch
}

// Unsubscribe stops delivery to ch.
func (c *Collector) Unsubscribe(ch chan *Snapshot) {
	c.mu.Lock()
	delete(c.subs, ch)
	c.mu.Unlock()
}

// DailyAverageKeys are the metrics whose daily peak is the highest 1-minute
// average rather than the highest 5-second sample: a loss percentage over a
// few seconds (a client reconnecting, a stream starting) says little about a day.
var DailyAverageKeys = []string{"janus_loss_pct"}

// MetricKeys lists all persisted metrics in a stable order.
var MetricKeys = []string{
	"rooms", "sessions", "call_sessions", "call_rooms",
	"janus_handles", "janus_publishers", "janus_subscribers", "janus_participants", "janus_clients",
	"janus_in_bps", "janus_out_bps", "janus_relay_pct", "janus_loss_pct", "janus_rtt_ms", "janus_jitter_ms", "janus_bad_links",
	"net_rx_bps", "net_tx_bps", "net_rx_pps", "net_tx_pps",
	"tcp_inuse", "udp_inuse", "udp_rcvbuf_err_ps", "udp_in_err_ps",
	"cpu_hpb_pct", "cpu_janus_pct", "cpu_signaling_pct", "cpu_eturnal_pct", "cpu_nats_pct",
	"rss_hpb_bytes",
	"fd_janus", "fd_signaling", "fd_eturnal", "fd_nats", "fd_hpb_total", "fd_max_pct",
	"host_load1", "host_cpu_pct", "host_mem_pct", "host_fd_alloc",
	"client_rtt_ms", "backend_req_ms", "backend_req_rate", "backend_err_rate", "signaling_msg_rate",
}

func (c *Collector) metrics(s *Snapshot) Metrics {
	nan := math.NaN()
	m := Metrics{}
	for _, k := range MetricKeys {
		m[k] = nan
	}
	ptr := func(p *float64) float64 {
		if p == nil {
			return nan
		}
		return *p
	}
	if s.Signaling.OK {
		m["rooms"] = float64(s.Signaling.Rooms)
		m["sessions"] = float64(s.Signaling.Sessions)
		m["call_sessions"] = float64(s.Signaling.CallSessions)
		m["call_rooms"] = float64(s.Signaling.CallRooms)
		m["client_rtt_ms"] = ptr(s.Signaling.ClientRTTP50)
		m["backend_req_ms"] = ptr(s.Signaling.BackendAvgMs)
		m["backend_req_rate"] = ptr(s.Signaling.BackendRequestRate)
		m["backend_err_rate"] = ptr(s.Signaling.BackendErrorRate)
		m["signaling_msg_rate"] = ptr(s.Signaling.MessageRate)
	}
	if j := s.Janus; j.OK {
		m["janus_handles"] = float64(j.Handles)
		m["janus_publishers"] = float64(j.Totals.Publishers)
		m["janus_subscribers"] = float64(j.Totals.Subscribers)
		m["janus_participants"] = float64(j.Totals.Participants)
		m["janus_clients"] = float64(len(j.Clients))
		m["janus_in_bps"] = j.Totals.InBps
		m["janus_out_bps"] = j.Totals.OutBps
		m["janus_bad_links"] = float64(j.Totals.BadLinks)
		if conns := j.Totals.Publishers + j.Totals.Subscribers; conns > 0 {
			m["janus_relay_pct"] = float64(j.Totals.Relay) / float64(conns) * 100
		}
		m["janus_loss_pct"] = ptr(j.Totals.LossPct)
		m["janus_rtt_ms"] = ptr(j.Totals.RTTMs)
		m["janus_jitter_ms"] = ptr(j.Totals.JitterMs)
	}
	n := s.System.Net
	m["net_rx_bps"], m["net_tx_bps"] = n.RxBps, n.TxBps
	m["net_rx_pps"], m["net_tx_pps"] = n.RxPps, n.TxPps
	m["tcp_inuse"], m["udp_inuse"] = float64(n.TCPInUse), float64(n.UDPInUse)
	m["udp_rcvbuf_err_ps"], m["udp_in_err_ps"] = n.UDPRcvbufErrPS, n.UDPInErrPS

	if s.System.PIDNamespaceShared {
		var cpu, rss, fdTotal, fdMax float64
		fdKnown := false
		for _, g := range s.System.Processes {
			if g.Role == "hpb-live" || g.Role == "other" {
				continue
			}
			cpu += g.CPUPct
			rss += float64(g.RSS)
			switch g.Role {
			case "janus", "signaling", "eturnal", "nats":
				m["cpu_"+g.Role+"_pct"] = g.CPUPct
				if g.FDs >= 0 {
					m["fd_"+g.Role] = float64(g.FDs)
				}
			}
			if g.FDs >= 0 {
				fdKnown = true
				fdTotal += float64(g.FDs)
				if g.FDPct > fdMax {
					fdMax = g.FDPct
				}
			}
		}
		m["cpu_hpb_pct"] = cpu
		m["rss_hpb_bytes"] = rss
		if fdKnown {
			m["fd_hpb_total"] = fdTotal
			m["fd_max_pct"] = fdMax
		}
	} else if s.Signaling.OpenFDs > 0 {
		// Fallback without shared PID namespace: the signaling server exports its own FDs.
		m["fd_signaling"] = s.Signaling.OpenFDs
		if s.Signaling.MaxFDs > 0 {
			m["fd_max_pct"] = s.Signaling.OpenFDs / s.Signaling.MaxFDs * 100
		}
	}
	h := s.System.Host
	m["host_load1"] = h.Load[0]
	m["host_cpu_pct"] = h.CPUPct
	m["host_mem_pct"] = h.MemPct
	m["host_fd_alloc"] = float64(h.FileAlloc)
	return m
}

func (c *Collector) alerts(s *Snapshot) []Alert {
	a := []Alert{}
	add := func(level, source, format string, args ...any) {
		a = append(a, Alert{Level: level, Source: source, Message: fmt.Sprintf(format, args...)})
	}
	if !s.Signaling.OK {
		add("crit", "signaling", "%s", upperFirst(s.Signaling.Error))
	} else {
		if s.Signaling.MCU != nil && !s.Signaling.MCU.Connected {
			add("crit", "signaling", "Signaling server is not connected to Janus")
		}
		for _, w := range s.Signaling.Warnings {
			add("warn", "signaling", "%s", w)
		}
	}
	turnAlerts(s.TURNTest, add)
	if cfg := s.Janus.Config; cfg != nil && cfg.TURN != nil && cfg.TURN.State != CfgActive && cfg.TURN.Message != "" {
		switch cfg.TURN.State {
		case CfgExternal:
			add("info", "janus", "%s", cfg.TURN.Message)
		default: // restart pending, error, unknown: media relaying may not work
			add("warn", "janus", "%s", cfg.TURN.Message)
		}
	}
	if cfg := s.Janus.Config; cfg != nil && cfg.State != CfgActive && cfg.Message != "" {
		switch cfg.State {
		case CfgRestartPending, CfgNotPatched:
			add("info", "janus", "%s", cfg.Message)
		default:
			add("warn", "janus", "Janus Admin API: %s", cfg.Message)
		}
	} else if s.Janus.Enabled && !s.Janus.OK && s.Janus.Error != "" {
		add("warn", "janus", "Janus Admin API: %s", s.Janus.Error)
	}
	if s.Janus.OK {
		if s.Janus.Totals.Failed > 0 {
			add("warn", "janus", "%d connection(s) with failed ICE", s.Janus.Totals.Failed)
		}
		if s.Janus.Totals.BadLinks > 0 {
			add("warn", "janus", "%d connection(s) with packet loss ≥ %.0f %%", s.Janus.Totals.BadLinks, badLossPct)
		}
		if l := s.Janus.Totals.LossPct; l != nil && *l >= c.cfg.LossWarnPercent {
			add("warn", "janus", "Average packet loss %.1f %%", *l)
		}
	}
	if !s.System.PIDNamespaceShared {
		add("info", "system", "HPB processes not visible: add pid: \"service:<hpb>\" to see CPU, memory and file descriptors per process")
	}
	for _, g := range s.System.Processes {
		if g.Role == "hpb-live" || g.Role == "other" {
			continue
		}
		if g.FDs < 0 && g.FDErr != "" {
			add("info", "system", "Cannot read file descriptors of %s (%s): %s", g.Role, g.FDErr, idHint(g.UID, g.GID, os.Getuid(), os.Getgid()))
			continue
		}
		switch {
		case g.FDPct >= 95:
			add("crit", "system", "%s uses %.0f %% of its file descriptor limit (%d of %d)", g.Role, g.FDPct, g.FDs, g.FDLimit)
		case g.FDPct >= c.cfg.FDWarnPercent:
			add("warn", "system", "%s uses %.0f %% of its file descriptor limit (%d of %d)", g.Role, g.FDPct, g.FDs, g.FDLimit)
		}
	}
	if h := s.System.Host; h.FileMax > 0 && float64(h.FileAlloc)/float64(h.FileMax) > 0.8 {
		add("warn", "system", "Host file handles at %.0f %% of fs.file-max", float64(h.FileAlloc)/float64(h.FileMax)*100)
	}
	if s.System.Host.MemPct >= 90 {
		add("warn", "system", "Host memory usage %.0f %%", s.System.Host.MemPct)
	}
	if s.System.Net.UDPRcvbufErrPS > 0 {
		add("warn", "system", "UDP receive buffer errors: %.1f/s (packets dropped, consider raising net.core.rmem_max)", s.System.Net.UDPRcvbufErrPS)
	}
	return a
}

// DebugInfo returns unredacted raw responses; callers must redact.
type DebugInfo struct {
	SignalingWelcome []byte
	SignalingStats   []byte
	SignalingMetrics []byte
	SignalingErrors  map[string]string
	Janus            map[string][]byte
}

// Debug returns the last raw responses for the debug bundle.
func (c *Collector) Debug() DebugInfo {
	var d DebugInfo
	c.mu.RLock()
	d.SignalingWelcome = c.rawWelcome
	if r := c.lastSig; r != nil {
		d.SignalingStats = r.RawStats
		d.SignalingMetrics = r.RawMetrics
		d.SignalingErrors = r.Errors
	}
	c.mu.RUnlock()
	if c.jp != nil {
		d.Janus = map[string][]byte{}
		for k, v := range c.jp.debugRaw() {
			d.Janus[k] = v
		}
	}
	return d
}

// ProcFS exposes the proc reader for the debug bundle.
func (c *Collector) ProcFS() *procfs.FS { return c.fs }

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
