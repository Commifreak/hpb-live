package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/commifreak/hpb-live/internal/collector"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/redact"
)

// handleDebug returns a redacted debug bundle. It is safe to share: IP
// addresses, host names, room tokens, session ids, SDPs, DTLS fingerprints,
// ICE credentials and secrets are replaced by placeholders.
func (s *Server) handleDebug(w http.ResponseWriter, r *http.Request) {
	var extra []string
	if u, err := url.Parse(s.cfg.SignalingURL); err == nil {
		extra = append(extra, u.Hostname())
	}
	if u, err := url.Parse(s.cfg.JanusAdminURL); err == nil {
		extra = append(extra, u.Hostname())
	}
	if h, err := os.Hostname(); err == nil {
		extra = append(extra, h)
	}
	if s.cfg.JanusTURNServer != "" {
		extra = append(extra, s.cfg.JanusTURNServer)
	}
	if snap := s.col.Latest(); snap != nil && snap.Janus.Config != nil && snap.Janus.Config.TURN != nil && snap.Janus.Config.TURN.Server != "" {
		extra = append(extra, snap.Janus.Config.TURN.Server)
	}
	rd := redact.New(extra...)

	d := s.col.Debug()
	bundle := map[string]any{
		"generated_at": time.Now().Format(time.RFC3339), // local time (TZ) with offset
		"note":         "Redacted debug bundle of hpb-live. IPs, host names, room tokens, session ids, SDPs, fingerprints and secrets are replaced by placeholders.",
		"hpb_live": map[string]any{
			"version":    s.version,
			"go":         runtime.Version(),
			"os_arch":    runtime.GOOS + "/" + runtime.GOARCH,
			"uptime_s":   int(time.Since(s.started).Seconds()),
			"uid":        os.Getuid(),
			"gid":        os.Getgid(),
			"debug_mode": logx.DebugEnabled(),
		},
		"config": s.cfg.Summary(),
		"store":  s.st.Stats(),
	}

	sig := map[string]any{"errors": d.SignalingErrors}
	if d.SignalingWelcome != nil {
		sig["welcome"] = rd.JSON(d.SignalingWelcome)
	}
	if d.SignalingStats != nil {
		sig["stats"] = rd.JSON(d.SignalingStats)
	}
	if d.SignalingMetrics != nil {
		sig["metrics"] = filterMetrics(rd.PrometheusText(string(d.SignalingMetrics)))
	}
	bundle["signaling"] = sig

	if d.Janus != nil {
		j := map[string]any{}
		for k, v := range d.Janus {
			val := rd.JSON(v)
			if k == "videoroom_list" {
				val = redactRoomDescriptions(rd, val)
			}
			j[k] = val
		}
		bundle["janus_raw"] = j
	}

	if snap := s.col.Latest(); snap != nil {
		// Field-specific redaction first (stable client placeholders), then
		// every remaining string, so that new snapshot fields cannot leak
		// addresses or host names.
		red := redactSnapshot(rd, snap)
		if raw, err := json.Marshal(red); err == nil {
			bundle["snapshot"] = rd.JSON(raw)
		}
	}
	bundle["procfs"] = s.procDebug(rd)

	logs := logx.Recent()
	for i, l := range logs {
		logs[i] = rd.String(l)
	}
	bundle["recent_logs"] = logs

	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="hpb-live-debug-%s.json"`, time.Now().Format("20060102-150405"))) // local time (TZ), as in the dashboard
	writeJSON(w, bundle)
}

// filterMetrics drops the noisy Go runtime histograms but keeps everything
// from the signaling server and process metrics.
func filterMetrics(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "# HELP") {
			continue
		}
		if strings.HasPrefix(line, "go_gc_") || strings.HasPrefix(line, "go_memstats_") || strings.HasPrefix(line, "# TYPE go_") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// redactRoomDescriptions replaces the "<public session id>|<stream>" room
// descriptions created by the signaling server.
func redactRoomDescriptions(rd *redact.Redactor, v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	resp, ok := m["response"].(map[string]any)
	if !ok {
		return v
	}
	list, ok := resp["list"].([]any)
	if !ok {
		return v
	}
	for _, item := range list {
		if room, ok := item.(map[string]any); ok {
			if desc, ok := room["description"].(string); ok {
				if i := strings.LastIndexByte(desc, '|'); i > 0 {
					room["description"] = rd.Opaque("session", desc[:i]) + desc[i:]
				} else {
					room["description"] = rd.Opaque("desc", desc)
				}
			}
		}
	}
	return v
}

func redactConn(rd *redact.Redactor, c *collector.ConnInfo) {
	c.ClientIP = rd.IP(c.ClientIP)
	c.RemoteIP = rd.IP(c.RemoteIP)
}

// redactSnapshot copies the snapshot and replaces IP addresses. Room ids and
// participant ids in snapshots are already salted hashes.
func redactSnapshot(rd *redact.Redactor, in *collector.Snapshot) collector.Snapshot {
	s := *in
	pubs := make([]collector.PublisherInfo, len(in.Janus.Publishers))
	for i, p := range in.Janus.Publishers {
		redactConn(rd, &p.Conn)
		subs := make([]collector.SubscriberInfo, len(p.Subscribers))
		for j, sub := range p.Subscribers {
			redactConn(rd, &sub.Conn)
			subs[j] = sub
		}
		p.Subscribers = subs
		pubs[i] = p
	}
	s.Janus.Publishers = pubs
	clients := make([]collector.ClientInfo, len(in.Janus.Clients))
	for i, c := range in.Janus.Clients {
		c.IP = rd.IP(c.IP)
		clients[i] = c
	}
	s.Janus.Clients = clients
	s.Janus.Error = rd.String(s.Janus.Error)
	s.Signaling.Error = rd.String(s.Signaling.Error)
	alerts := make([]collector.Alert, len(in.Alerts))
	for i, a := range in.Alerts {
		a.Message = rd.String(a.Message)
		alerts[i] = a
	}
	s.Alerts = alerts
	return s
}

// procDebug lists visible processes (name, uid-relevant info, fd readability).
func (s *Server) procDebug(rd *redact.Redactor) any {
	fs := s.col.ProcFS()
	procs, err := fs.Processes()
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	type p struct {
		PID     int    `json:"pid"`
		Comm    string `json:"comm"`
		Cmdline string `json:"cmdline"`
		State   string `json:"state"`
		FDs     int    `json:"fds"`
		FDErr   string `json:"fd_error,omitempty"`
		FDSoft  uint64 `json:"fd_soft"`
		Threads int    `json:"threads"`
		RSS     uint64 `json:"rss"`
		UID     int    `json:"uid"`
		GID     int    `json:"gid"`
	}
	out := []p{}
	for _, x := range procs {
		cmd := x.Cmdline
		if len(cmd) > 200 {
			cmd = cmd[:200]
		}
		out = append(out, p{x.PID, x.Comm, rd.String(cmd), x.State, x.FDs, x.FDErr, x.FDSoft, x.Threads, x.RSSBytes, x.UID, x.GID})
	}
	devs, _ := fs.NetDevs()
	ifaces := []string{}
	for _, d := range devs {
		ifaces = append(ifaces, d.Name)
	}
	return map[string]any{"processes": out, "interfaces": ifaces}
}
