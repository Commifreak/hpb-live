package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/commifreak/hpb-live/internal/janus"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/procfs"
)

// Janus config states shown in the dashboard.
const (
	CfgActive         = "active"          // Admin API reachable
	CfgRestartPending = "restart_pending" // file enables the API, running Janus does not use it yet
	CfgNotPatched     = "not_patched"     // stock config, patching disabled
	CfgError          = "error"           // file could not be read or written
	CfgUnknown        = "unknown"         // Janus process / file not visible
)

// JanusConfigStatus describes the Admin API configuration of the HPB's Janus.
type JanusConfigStatus struct {
	State     string     `json:"state"`
	Message   string     `json:"message,omitempty"`
	PatchedAt *time.Time `json:"patched_at,omitempty"`
}

const restartHint = "Restart the HPB container and then hpb-live (e.g. docker restart nextcloud-hpb hpb-live); running calls are interrupted."

// runJanusConfig checks (and, if enabled, patches) the Janus websockets
// transport config inside the HPB container through /proc/<pid>/root.
// Janus is never restarted by hpb-live.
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
		if st.State != last.State || st.Message != last.Message {
			switch st.State {
			case CfgError:
				logx.Warnf("janus config: %s", st.Message)
			case CfgActive:
				logx.Debugf("janus config: %s", st.State)
			default:
				logx.Infof("janus config: %s: %s", st.State, st.Message)
			}
			last = st
		}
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

func (c *Collector) checkJanusConfig(adminOK bool, adminErr string) JanusConfigStatus {
	if adminOK {
		return JanusConfigStatus{State: CfgActive, PatchedAt: c.patchedAt}
	}
	proc, err := c.findJanus()
	if err != nil {
		return JanusConfigStatus{State: CfgUnknown, Message: err.Error()}
	}
	path := c.fs.ProcPath(strconv.Itoa(proc.PID), "root") + janus.ConfigFile
	b, err := os.ReadFile(path)
	if err != nil {
		return JanusConfigStatus{State: CfgError, Message: describeFSErr("read", err)}
	}
	text := string(b)

	switch janus.InspectConfig(text) {
	case janus.ConfigAdminOther:
		return JanusConfigStatus{State: CfgError, Message: "Janus Admin API is enabled with a non-localhost binding; hpb-live does not change it. Set admin_ws_ip = \"127.0.0.1\" or point JANUS_ADMIN_URL to it."}

	case janus.ConfigAdminDisabled:
		if !c.cfg.JanusPatchConfig {
			return JanusConfigStatus{State: CfgNotPatched, Message: "The Janus Admin API is disabled in the HPB container, so per-connection details are missing. Set JANUS_PATCH_CONFIG=true to let hpb-live enable it (localhost only), or mount the config from deploy/."}
		}
		patched, err := janus.PatchConfig(text)
		if err != nil {
			return JanusConfigStatus{State: CfgError, Message: "cannot patch Janus config: " + err.Error()}
		}
		if err := writeInPlace(path, patched); err != nil {
			return JanusConfigStatus{State: CfgError, Message: describeFSErr("write", err)}
		}
		if again, err := os.ReadFile(path); err != nil || janus.InspectConfig(string(again)) != janus.ConfigAdminLocal {
			return JanusConfigStatus{State: CfgError, Message: "Janus config was written but verification failed"}
		}
		now := time.Now().UTC()
		c.patchedAt = &now
		logx.Infof("janus config: patched %s (Admin API on 127.0.0.1); restart of the HPB container pending", janus.ConfigFile)
		return JanusConfigStatus{State: CfgRestartPending, PatchedAt: c.patchedAt,
			Message: "Janus config patched to enable the Admin API (localhost only); restart pending. " + restartHint}

	default: // ConfigAdminLocal
		st := JanusConfigStatus{State: CfgRestartPending, PatchedAt: c.patchedAt}
		if fi, err := os.Stat(path); err == nil {
			if t := fi.ModTime().UTC(); st.PatchedAt == nil {
				st.PatchedAt = &t
			}
			if started, ok := c.processStart(proc); ok && started.After(fi.ModTime()) {
				// Janus was started with the patched file, yet the API does not answer.
				st.State = CfgError
				st.Message = "Janus config enables the Admin API, but it is not reachable: " + adminErr
				return st
			}
		}
		st.Message = "Janus config enables the Admin API, but Janus has not been restarted yet. " + restartHint
		return st
	}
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

// writeInPlace rewrites the file without replacing its inode, so bind mounts,
// ownership and permissions stay as they are.
func writeInPlace(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func describeFSErr(op string, err error) string {
	var pe *fs.PathError
	reason := err.Error()
	if errors.As(err, &pe) {
		reason = pe.Err.Error()
	}
	msg := fmt.Sprintf("cannot %s %s in the HPB container (%s)", op, filepath.Base(janus.ConfigFile), reason)
	switch {
	case errors.Is(err, fs.ErrPermission):
		msg += ": run hpb-live with the same UID as Janus (user: \"1000:1000\")"
	case errors.Is(err, fs.ErrNotExist):
		msg += ": unexpected HPB image layout"
	default:
		if reason == "read-only file system" {
			msg += ": the file is mounted read-only; edit the mounted file instead"
		}
	}
	return msg
}
