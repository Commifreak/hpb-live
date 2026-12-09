package collector

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/commifreak/hpb-live/internal/janus"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/turntest"
)

// TURNTestSnapshot is the latest STUN/TURN server test.
type TURNTestSnapshot struct {
	Interval    float64          `json:"interval"` // seconds, 0 = only on demand
	Running     bool             `json:"running"`
	JanusTarget string           `json:"janus_target,omitempty"` // transport:port Janus uses (JANUS_TURN)
	Error       string           `json:"error,omitempty"`        // configuration problem
	Result      *turntest.Result `json:"result,omitempty"`
}

// ErrTURNTestRunning is returned when a test is already in progress.
var ErrTURNTestRunning = errors.New("a TURN test is already running")

// turnTestConfig resolves server, secret and targets like the Janus TURN
// settings: JANUS_TURN_* or the HPB container's TURN_DOMAIN, TALK_PORT and
// TURN_SECRET.
func (c *Collector) turnTestConfig() (turntest.Config, janus.TURNSettings, error) {
	want := janus.TURNSettings{Server: c.cfg.JanusTURNServer, Port: c.cfg.JanusTURNPort, Type: c.cfg.JanusTURNType}
	secret := c.cfg.JanusTURNSecret
	if want.Server == "" || want.Port == 0 || secret == "" {
		proc, err := c.findJanus()
		if err != nil {
			if want.Server == "" {
				return turntest.Config{}, want, fmt.Errorf("no TURN server: set JANUS_TURN_SERVER (%v)", err)
			}
		} else {
			w, s, err := c.desiredTURN(proc)
			if err != nil && w.Server == "" {
				return turntest.Config{}, want, err
			}
			want, secret = w, s
		}
	}
	if want.Port == 0 {
		want.Port = 3478
	}
	targets := c.cfg.TURNTestTargets
	if len(targets) == 0 {
		targets = []turntest.Target{{Transport: "udp", Port: want.Port}, {Transport: "tcp", Port: want.Port}, {Transport: "tls", Port: want.Port}}
	}
	return turntest.Config{Server: want.Server, Secret: secret, Targets: targets, Timeout: 4 * time.Second, Label: "hpb-live-test"}, want, nil
}

// RunTURNTest tests the TURN server now and returns the result.
func (c *Collector) RunTURNTest(ctx context.Context) (TURNTestSnapshot, error) {
	c.turnMu.Lock()
	if c.turnTest.Running {
		st := c.turnTest
		c.turnMu.Unlock()
		return st, ErrTURNTestRunning
	}
	c.turnTest.Running = true
	c.turnMu.Unlock()

	st := TURNTestSnapshot{Interval: c.cfg.TURNTestInterval.Seconds()}
	cfg, want, err := c.turnTestConfig()
	if err != nil {
		st.Error = err.Error()
	} else {
		if c.cfg.JanusTURN {
			st.JanusTarget = want.Type + ":" + fmt.Sprint(want.Port)
		}
		tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		res := turntest.Run(tctx, cfg)
		cancel()
		st.Result = &res
		logTURNResult(res)
	}
	c.turnMu.Lock()
	c.turnTest = st
	c.turnMu.Unlock()
	return st, nil
}

func logTURNResult(res turntest.Result) {
	if res.Error != "" {
		logx.Warnf("turn test: %s", res.Error)
		return
	}
	var parts []string
	for _, ch := range res.Checks {
		state := "ok"
		if !ch.OK {
			state = "FAILED: " + firstError(ch)
		} else if ch.Relay != nil && ch.Relay.Error != "" {
			state = "ok, relay round trip failed"
		}
		parts = append(parts, ch.Target.String()+" "+state)
	}
	logx.Infof("turn test (%.0f ms): %s", res.DurationMs, strings.Join(parts, "; "))
}

// firstError returns the first failed step of a check.
func firstError(ch turntest.Check) string {
	for _, s := range []*turntest.Step{ch.Connect, ch.STUN, ch.Allocate} {
		if s != nil && s.Error != "" {
			return s.Error
		}
	}
	return "unknown error"
}

func (c *Collector) runTURNTests(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	for {
		if _, err := c.RunTURNTest(ctx); err != nil {
			logx.Debugf("turn test: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.cfg.TURNTestInterval):
		}
	}
}

func (c *Collector) turnTestSnapshot() *TURNTestSnapshot {
	c.turnMu.Lock()
	defer c.turnMu.Unlock()
	st := c.turnTest
	st.Interval = c.cfg.TURNTestInterval.Seconds()
	return &st
}

// turnAlerts adds warnings for failed TURN checks and certificate problems.
func turnAlerts(t *TURNTestSnapshot, add func(level, source, format string, args ...any)) {
	if t == nil || t.Result == nil {
		return
	}
	r := t.Result
	if r.Error != "" {
		add("warn", "turn", "TURN test: %s", r.Error)
		return
	}
	failed := 0
	for _, ch := range r.Checks {
		target := ch.Target.String()
		if ch.TLS != nil && ch.TLS.VerifyError != "" {
			add("warn", "turn", "TURN server certificate on %s is not valid (%s); browsers using turns: reject it", target, ch.TLS.VerifyError)
		} else if ch.TLS != nil && !ch.TLS.NotAfter.IsZero() && time.Until(ch.TLS.NotAfter) < 14*24*time.Hour {
			add("warn", "turn", "TURN server certificate on %s expires %s", target, ch.TLS.NotAfter.Format("2006-01-02"))
		}
		if ch.OK {
			continue
		}
		failed++
		if target == t.JanusTarget {
			add("warn", "turn", "TURN test failed on %s, which Janus uses: %s", target, firstError(ch))
		} else {
			add("info", "turn", "TURN test failed on %s: %s", target, firstError(ch))
		}
	}
	if failed > 0 && failed == len(r.Checks) && t.JanusTarget == "" {
		add("warn", "turn", "TURN server %s failed on all tested transports", r.Server)
	}
}
