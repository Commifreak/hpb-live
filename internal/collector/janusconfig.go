package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/commifreak/hpb-live/internal/janus"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/procfs"
)

// Janus config states shown in the dashboard.
const (
	CfgActive         = "active"          // Admin API reachable / TURN in use
	CfgRestartPending = "restart_pending" // file changed, running Janus does not use it yet
	CfgNotPatched     = "not_patched"     // stock config, patching disabled
	CfgError          = "error"           // file could not be read or written
	CfgUnknown        = "unknown"         // Janus process / file not visible
	CfgExternal       = "external"        // configured by someone else, left alone
)

// JanusConfigStatus describes the configuration hpb-live checks (and, if
// enabled, changes) inside the HPB container.
type JanusConfigStatus struct {
	// Admin API (janus.transport.websockets.jcfg)
	State     string     `json:"state"`
	Message   string     `json:"message,omitempty"`
	PatchedAt *time.Time `json:"patched_at,omitempty"`

	// TURN for Janus' own relay candidates (janus.jcfg), if JANUS_TURN is set
	TURN *TURNStatus `json:"turn,omitempty"`

	RestartPending bool       `json:"restart_pending"`
	AutoRestart    bool       `json:"auto_restart"`
	RestartedAt    *time.Time `json:"restarted_at,omitempty"`
}

// TURNStatus describes the TURN settings in Janus' core configuration.
type TURNStatus struct {
	State   string     `json:"state"`
	Message string     `json:"message,omitempty"`
	Server  string     `json:"server,omitempty"`
	Port    int        `json:"port,omitempty"`
	Type    string     `json:"type,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
}

const (
	restartHint      = "Restart the HPB container and then hpb-live (e.g. docker restart nextcloud-hpb hpb-live); running calls are interrupted."
	autoRestartHint  = "hpb-live restarts Janus (not the container) as soon as no call is active."
	turnLabel        = "hpb-live-janus"
	restartMinPeriod = 10 * time.Minute
)

// runJanusConfig checks the Janus configuration inside the HPB container
// through /proc/<pid>/root and patches it where enabled. Janus is restarted
// only if JANUS_AUTO_RESTART is set, and then only while no call is active.
func (c *Collector) runJanusConfig(ctx context.Context) {
	// Give the first Admin API poll a moment so a working setup is reported
	// as active right away.
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Second):
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	var last JanusConfigStatus
	for {
		c.janusMu.Lock()
		adminOK := c.janusLatest.OK
		adminErr := c.janusLatest.Error
		c.janusMu.Unlock()

		st := c.checkJanusConfig(adminOK, adminErr)
		logStatusChange("janus config", last.State, last.Message, st.State, st.Message)
		if st.TURN != nil {
			var ls, lm string
			if last.TURN != nil {
				ls, lm = last.TURN.State, last.TURN.Message
			}
			logStatusChange("janus turn", ls, lm, st.TURN.State, st.TURN.Message)
		}
		last = st
		c.janusMu.Lock()
		c.janusConfig = st
		c.janusMu.Unlock()

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func logStatusChange(what, oldState, oldMsg, state, msg string) {
	if state == oldState && msg == oldMsg {
		return
	}
	switch state {
	case CfgError:
		logx.Warnf("%s: %s", what, msg)
	case CfgActive:
		logx.Debugf("%s: %s %s", what, state, msg)
	default:
		logx.Infof("%s: %s: %s", what, state, msg)
	}
}

func (c *Collector) checkJanusConfig(adminOK bool, adminErr string) JanusConfigStatus {
	st := JanusConfigStatus{AutoRestart: c.cfg.JanusAutoRestart, RestartedAt: c.restartedAt}
	proc, err := c.findJanus()
	if err != nil {
		st.State, st.Message = CfgUnknown, err.Error()
		if adminOK {
			st.State, st.Message = CfgActive, ""
		}
		if c.cfg.JanusTURN {
			st.TURN = &TURNStatus{State: CfgUnknown, Message: err.Error()}
		}
		return st
	}
	root := c.fs.ProcPath(strconv.Itoa(proc.PID), "root")
	started, startedOK := c.processStart(proc)
	newer := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && startedOK && fi.ModTime().After(started.Add(time.Second))
	}

	c.checkAdmin(&st, proc, adminOK, adminErr, root, newer)
	if c.cfg.JanusTURN {
		st.TURN = c.checkTURN(proc, root, newer)
	}
	st.RestartPending = st.State == CfgRestartPending || (st.TURN != nil && st.TURN.State == CfgRestartPending)
	if st.RestartPending && c.cfg.JanusAutoRestart {
		c.maybeRestart(proc)
		st.RestartedAt = c.restartedAt
	}
	return st
}

// checkAdmin handles the Admin API in janus.transport.websockets.jcfg.
func (c *Collector) checkAdmin(st *JanusConfigStatus, proc procfs.Process, adminOK bool, adminErr, root string, newer func(string) bool) {
	pendingHint := restartHint
	if c.cfg.JanusAutoRestart {
		pendingHint = autoRestartHint
	}
	if adminOK {
		st.State, st.PatchedAt = CfgActive, c.patchedAt
		return
	}
	path := root + janus.ConfigFile
	b, err := os.ReadFile(path)
	if err != nil {
		st.State, st.Message = CfgError, describeFSErr("read", janus.ConfigFile, err, proc)
		return
	}
	text := string(b)

	switch janus.InspectConfig(text) {
	case janus.ConfigAdminOther:
		st.State, st.Message = CfgError, "Janus Admin API is enabled with a non-localhost binding; hpb-live does not change it. Set admin_ws_ip = \"127.0.0.1\" or point JANUS_ADMIN_URL to it."

	case janus.ConfigAdminDisabled:
		if !c.cfg.JanusPatchConfig {
			st.State, st.Message = CfgNotPatched, "The Janus Admin API is disabled in the HPB container, so per-connection details are missing. Set JANUS_PATCH_CONFIG=true to let hpb-live enable it (localhost only), or mount the config from deploy/."
			return
		}
		patched, err := janus.PatchConfig(text)
		if err != nil {
			st.State, st.Message = CfgError, "cannot patch Janus config: "+err.Error()
			return
		}
		if err := writeVerified(path, patched, func(s string) bool { return janus.InspectConfig(s) == janus.ConfigAdminLocal }); err != nil {
			st.State, st.Message = CfgError, describeFSErr("write", janus.ConfigFile, err, proc)
			return
		}
		now := time.Now().UTC()
		c.patchedAt = &now
		logx.Infof("janus config: patched %s (Admin API on 127.0.0.1)", janus.ConfigFile)
		st.State, st.PatchedAt = CfgRestartPending, c.patchedAt
		st.Message = "Janus config patched to enable the Admin API (localhost only); restart pending. " + pendingHint

	default: // ConfigAdminLocal
		st.PatchedAt = c.patchedAt
		if fi, err := os.Stat(path); err == nil && st.PatchedAt == nil {
			t := fi.ModTime().UTC()
			st.PatchedAt = &t
		}
		if newer(path) {
			st.State = CfgRestartPending
			st.Message = "Janus config enables the Admin API, but Janus has not been restarted yet. " + pendingHint
			return
		}
		st.State, st.Message = CfgError, "Janus config enables the Admin API, but it is not reachable: "+adminErr
	}
}

// desiredTURN combines hpb-live's settings with the HPB container's own
// environment (TURN_DOMAIN, TALK_PORT, TURN_SECRET), as AIO did itself
// before v15.2.0.
func (c *Collector) desiredTURN(proc procfs.Process) (janus.TURNSettings, string, error) {
	t := janus.TURNSettings{Server: c.cfg.JanusTURNServer, Port: c.cfg.JanusTURNPort, Type: c.cfg.JanusTURNType}
	secret := c.cfg.JanusTURNSecret
	if t.Server == "" || t.Port == 0 || secret == "" {
		env, err := c.fs.Environ(proc.PID, "TURN_DOMAIN", "NC_DOMAIN", "TALK_PORT", "TURN_SECRET")
		if err != nil {
			msg := fmt.Sprintf("cannot read the HPB container's environment (%v)", errReason(err))
			if errors.Is(err, fs.ErrPermission) {
				msg += ": " + permissionHint(proc) + ","
			}
			return t, "", errors.New(msg + " or set JANUS_TURN_SERVER, JANUS_TURN_PORT and JANUS_TURN_SECRET")
		}
		if t.Server == "" {
			t.Server = env["TURN_DOMAIN"]
			if t.Server == "" {
				t.Server = env["NC_DOMAIN"]
			}
		}
		if t.Port == 0 {
			t.Port, _ = strconv.Atoi(env["TALK_PORT"])
		}
		if secret == "" {
			secret = env["TURN_SECRET"]
		}
	}
	if t.Port == 0 {
		t.Port = 3478
	}
	switch {
	case t.Server == "":
		return t, "", errors.New("no TURN server: set JANUS_TURN_SERVER (or TURN_DOMAIN in the HPB container)")
	case secret == "":
		return t, "", errors.New("no TURN secret: set JANUS_TURN_SECRET (or TURN_SECRET in the HPB container)")
	}
	return t, secret, t.Validate()
}

// checkTURN handles the TURN settings in janus.jcfg.
func (c *Collector) checkTURN(proc procfs.Process, root string, newer func(string) bool) *TURNStatus {
	ts := &TURNStatus{}
	fail := func(state, msg string) *TURNStatus { ts.State, ts.Message = state, msg; return ts }

	want, secret, err := c.desiredTURN(proc)
	ts.Server, ts.Port, ts.Type = want.Server, want.Port, want.Type
	if err != nil {
		return fail(CfgError, "Janus TURN: "+err.Error())
	}
	cfgFile := coreConfigPath(proc.Cmdline)
	path := root + cfgFile
	b, err := os.ReadFile(path)
	if err != nil {
		return fail(CfgError, describeFSErr("read", cfgFile, err, proc))
	}
	text := string(b)
	cur := janus.InspectTURN(text)
	switch {
	case cur.REST:
		return fail(CfgExternal, "janus.jcfg uses a TURN REST API; hpb-live leaves it alone.")
	case cur.Configured && !cur.Managed:
		ts.Server, ts.Port, ts.Type = cur.Settings.Server, cur.Settings.Port, cur.Settings.Type
		return fail(CfgExternal, "janus.jcfg already configures a TURN server; hpb-live leaves it alone.")
	}

	now := time.Now()
	ttl := c.cfg.JanusTURNTTL
	renewBefore := ttl / 3
	if renewBefore > 14*24*time.Hour {
		renewBefore = 14 * 24 * time.Hour
	}
	exp, expOK := janus.TURNExpiry(cur.Settings.User)
	s := cur.Settings
	need := !cur.Managed || s.Server != want.Server || s.Port != want.Port || s.Type != want.Type ||
		!janus.TURNCredentialsMatch(secret, s.User, s.Pwd) || !expOK || exp.Sub(now) < renewBefore
	if need {
		want.User, want.Pwd = janus.TURNCredentials(secret, turnLabel, now.Add(ttl))
		patched, err := janus.PatchTURN(text, want)
		if err != nil {
			return fail(CfgError, "cannot set TURN in janus.jcfg: "+err.Error())
		}
		if err := writeVerified(path, patched, func(s string) bool { return janus.InspectTURN(s).Settings == want }); err != nil {
			return fail(CfgError, describeFSErr("write", cfgFile, err, proc))
		}
		exp, expOK = janus.TURNExpiry(want.User)
		logx.Infof("janus turn: wrote %s:%d (%s) to %s, credentials valid until %s",
			want.Server, want.Port, want.Type, cfgFile, exp.UTC().Format(time.RFC3339))
	}
	if expOK {
		e := exp.UTC()
		ts.Expires = &e
	}
	target := fmt.Sprintf("%s:%d (%s)", want.Server, want.Port, want.Type)
	if newer(path) {
		hint := restartHint
		if c.cfg.JanusAutoRestart {
			hint = autoRestartHint
		}
		ts.State = CfgRestartPending
		ts.Message = "TURN server " + target + " written to janus.jcfg; Janus uses it only after a restart. " + hint
		return ts
	}
	ts.State = CfgActive
	ts.Message = "Janus gets relay candidates from " + target
	return ts
}

// idle reports whether no call is active, judged by the latest snapshot.
func (c *Collector) idle() bool {
	s := c.Latest()
	if s == nil || !s.Signaling.OK || s.Signaling.CallSessions > 0 {
		return false
	}
	for _, v := range s.Signaling.Publishers {
		if v > 0 {
			return false
		}
	}
	if s.Janus.OK && (s.Janus.Totals.Publishers > 0 || s.Janus.Totals.Subscribers > 0) {
		return false
	}
	return true
}

// maybeRestart stops the Janus process; dinit in the AIO image starts it
// again right away (restart = yes), and the signaling server reconnects.
func (c *Collector) maybeRestart(proc procfs.Process) {
	if c.restartedAt != nil && time.Since(*c.restartedAt) < restartMinPeriod {
		return
	}
	if !c.idle() {
		logx.Debugf("janus restart pending: waiting until no call is active")
		return
	}
	if err := syscall.Kill(proc.PID, syscall.SIGTERM); err != nil {
		logx.Warnf("janus restart: cannot signal pid %d: %v", proc.PID, err)
		return
	}
	now := time.Now().UTC()
	c.restartedAt = &now
	logx.Infof("janus restart: sent SIGTERM to Janus (pid %d) to apply the new configuration; dinit restarts it", proc.PID)
}

// coreConfigPath returns the --config argument of the Janus command line.
func coreConfigPath(cmdline string) string {
	f := strings.Fields(cmdline)
	for i, a := range f {
		switch {
		case strings.HasPrefix(a, "--config="):
			return strings.TrimPrefix(a, "--config=")
		case (a == "--config" || a == "-C") && i+1 < len(f):
			return f[i+1]
		}
	}
	return janus.DefaultCoreConfig
}

func (c *Collector) findJanus() (procfs.Process, error) {
	procs, err := c.fs.Processes()
	if err != nil {
		return procfs.Process{}, fmt.Errorf("cannot list processes: %v", err)
	}
	self := os.Getpid()
	for _, p := range procs {
		if roleOf(p, self) == "janus" {
			return p, nil
		}
	}
	return procfs.Process{}, errors.New("Janus process not visible; share the PID namespace (pid: \"service:<hpb>\") to check or patch its config")
}

func (c *Collector) processStart(p procfs.Process) (time.Time, bool) {
	up, err := c.fs.Uptime()
	if err != nil || p.StartTicks == 0 {
		return time.Time{}, false
	}
	boot := time.Now().Add(-time.Duration(up * float64(time.Second)))
	return boot.Add(time.Duration(p.StartTicks) * time.Second / procfs.ClockTicks), true
}

// writeVerified rewrites the file without replacing its inode (so bind
// mounts, ownership and permissions stay as they are) and reads it back.
func writeVerified(path, content string, ok func(string) bool) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	again, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !ok(string(again)) {
		return errors.New("verification after writing failed")
	}
	return nil
}

func errReason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// permissionHint explains a permission error on /proc/<pid>/root or
// /proc/<pid>/environ of an HPB process. The kernel allows these only when
// UID *and* GID equal those of the process (supplementary groups do not
// count). The AIO talk image runs as 1000:122 (user and group "eturnal"), so
// user: "1000:1000" is not enough.
func permissionHint(target procfs.Process) string {
	return idHint(target.UID, target.GID, os.Getuid(), os.Getgid())
}

func idHint(uid, gid, myUID, myGID int) string {
	switch {
	case uid < 0 || gid < 0:
		return `run hpb-live with the same UID and GID as the HPB processes (user: "<uid>:<gid>", see "docker exec <hpb> id")`
	case uid == myUID && gid == myGID:
		return fmt.Sprintf("hpb-live already runs as %d:%d like the HPB processes; the kernel still refuses access (process not dumpable or different capabilities)", uid, gid)
	default:
		return fmt.Sprintf(`run hpb-live as user: "%d:%d" (the HPB processes run as %d:%d, hpb-live as %d:%d; UID and GID must both match)`, uid, gid, uid, gid, myUID, myGID)
	}
}

func describeFSErr(op, file string, err error, target procfs.Process) string {
	reason := errReason(err)
	msg := fmt.Sprintf("cannot %s %s in the HPB container (%s)", op, filepath.Base(file), reason)
	switch {
	case errors.Is(err, fs.ErrPermission):
		msg += ": " + permissionHint(target)
	case errors.Is(err, fs.ErrNotExist):
		msg += ": unexpected HPB image layout"
	case reason == "read-only file system":
		msg += ": the file is mounted read-only or the container is read-only; edit the mounted file instead"
	}
	return msg
}
