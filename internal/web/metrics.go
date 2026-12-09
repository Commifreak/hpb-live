package web

import (
	"crypto/subtle"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
)

// metricHelp documents the exported gauges.
var metricHelp = map[string]string{
	"rooms":              "Rooms (Talk conversations) known to the signaling server",
	"sessions":           "Signaling sessions",
	"call_sessions":      "Sessions currently in a call",
	"call_rooms":         "Rooms with an active call",
	"janus_handles":      "Janus plugin handles",
	"janus_publishers":   "Published media streams in Janus",
	"janus_subscribers":  "Subscriber connections in Janus",
	"janus_participants": "Distinct publishing participants",
	"janus_clients":      "Distinct client addresses with media connections",
	"janus_in_bps":       "Media bitrate received by Janus (bits/s)",
	"janus_out_bps":      "Media bitrate sent by Janus (bits/s)",
	"janus_relay_pct":    "Share of media connections relayed through TURN (%)",
	"janus_loss_pct":     "Average packet loss of media connections (%)",
	"janus_rtt_ms":       "Average RTCP round trip time (ms)",
	"janus_jitter_ms":    "Average jitter (ms)",
	"janus_bad_links":    "Media connections with packet loss of 5% or more",
	"net_rx_bps":         "HPB container network receive rate (bits/s)",
	"net_tx_bps":         "HPB container network transmit rate (bits/s)",
	"net_rx_pps":         "HPB container network receive rate (packets/s)",
	"net_tx_pps":         "HPB container network transmit rate (packets/s)",
	"tcp_inuse":          "TCP sockets in use in the HPB network namespace",
	"udp_inuse":          "UDP sockets in use in the HPB network namespace",
	"udp_rcvbuf_err_ps":  "UDP receive buffer errors per second",
	"udp_in_err_ps":      "UDP input errors per second",
	"cpu_hpb_pct":        "CPU usage of all HPB processes (% of one core)",
	"cpu_janus_pct":      "CPU usage of Janus (% of one core)",
	"cpu_signaling_pct":  "CPU usage of the signaling server (% of one core)",
	"cpu_eturnal_pct":    "CPU usage of eturnal (% of one core)",
	"cpu_nats_pct":       "CPU usage of NATS (% of one core)",
	"rss_hpb_bytes":      "Resident memory of all HPB processes (bytes)",
	"fd_janus":           "Open file descriptors of Janus",
	"fd_signaling":       "Open file descriptors of the signaling server",
	"fd_eturnal":         "Open file descriptors of eturnal",
	"fd_nats":            "Open file descriptors of NATS",
	"fd_hpb_total":       "Open file descriptors of all HPB processes",
	"fd_max_pct":         "Highest file descriptor usage of any HPB process relative to its limit (%)",
	"host_load1":         "Host load average (1 min)",
	"host_cpu_pct":       "Host CPU usage (%)",
	"host_mem_pct":       "Host memory usage (%)",
	"host_fd_alloc":      "Allocated file handles of the host kernel",
	"client_rtt_ms":      "Median WebSocket RTT of signaling clients (ms)",
	"backend_req_ms":     "Average duration of signaling requests to Nextcloud (ms)",
	"backend_req_rate":   "Signaling requests to Nextcloud per second",
	"backend_err_rate":   "Failed signaling requests to Nextcloud per second",
	"signaling_msg_rate": "Signaling messages per second",
}

func (s *Server) metricsAuthorized(r *http.Request) bool {
	if s.cfg.MetricsToken != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		return subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.MetricsToken)) == 1
	}
	return s.auth.authorized(r)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.metricsAuthorized(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="hpb-live"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	snap := s.col.Latest()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if snap == nil {
		fmt.Fprintln(w, "# no data yet")
		return
	}
	var b strings.Builder
	keys := make([]string, 0, len(snap.Metrics))
	for k := range snap.Metrics {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := snap.Metrics[k]
		if math.IsNaN(v) {
			continue
		}
		name := "hpb_live_" + k
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %g\n", name, metricHelp[k], name, name, v)
	}
	up := func(ok bool) int {
		if ok {
			return 1
		}
		return 0
	}
	fmt.Fprintf(&b, "# HELP hpb_live_up Whether a data source is reachable\n# TYPE hpb_live_up gauge\n")
	fmt.Fprintf(&b, "hpb_live_up{source=\"signaling\"} %d\n", up(snap.Signaling.OK))
	if snap.Janus.Enabled {
		fmt.Fprintf(&b, "hpb_live_up{source=\"janus\"} %d\n", up(snap.Janus.OK))
	}
	if t := snap.TURNTest; t != nil && t.Result != nil && t.Result.Error == "" {
		r := t.Result
		fmt.Fprintf(&b, "# HELP hpb_live_turn_check_ok Whether STUN and TURN allocation worked in the last TURN test\n# TYPE hpb_live_turn_check_ok gauge\n")
		for _, ch := range r.Checks {
			fmt.Fprintf(&b, "hpb_live_turn_check_ok{transport=%q,port=\"%d\"} %d\n", ch.Transport, ch.Port, up(ch.OK))
		}
		fmt.Fprintf(&b, "# HELP hpb_live_turn_allocate_ms Duration of the TURN allocation in the last TURN test\n# TYPE hpb_live_turn_allocate_ms gauge\n")
		for _, ch := range r.Checks {
			if ch.Allocate != nil && ch.Allocate.OK {
				fmt.Fprintf(&b, "hpb_live_turn_allocate_ms{transport=%q,port=\"%d\"} %g\n", ch.Transport, ch.Port, ch.Allocate.Ms)
			}
		}
		fmt.Fprintf(&b, "# HELP hpb_live_turn_test_timestamp_seconds Time of the last TURN test\n# TYPE hpb_live_turn_test_timestamp_seconds gauge\n")
		fmt.Fprintf(&b, "hpb_live_turn_test_timestamp_seconds %d\n", r.Time.Unix())
	}
	fmt.Fprintf(&b, "# HELP hpb_live_process_fds Open file descriptors per HPB process group\n# TYPE hpb_live_process_fds gauge\n")
	for _, g := range snap.System.Processes {
		if g.FDs >= 0 {
			fmt.Fprintf(&b, "hpb_live_process_fds{role=%q} %d\n", g.Role, g.FDs)
		}
	}
	fmt.Fprintf(&b, "# HELP hpb_live_process_fd_limit File descriptor soft limit per HPB process group\n# TYPE hpb_live_process_fd_limit gauge\n")
	for _, g := range snap.System.Processes {
		if g.FDLimit > 0 {
			fmt.Fprintf(&b, "hpb_live_process_fd_limit{role=%q} %d\n", g.Role, g.FDLimit)
		}
	}
	fmt.Fprintf(&b, "# HELP hpb_live_process_cpu_percent CPU usage per HPB process group (%% of one core)\n# TYPE hpb_live_process_cpu_percent gauge\n")
	for _, g := range snap.System.Processes {
		fmt.Fprintf(&b, "hpb_live_process_cpu_percent{role=%q} %g\n", g.Role, g.CPUPct)
	}
	fmt.Fprintf(&b, "# HELP hpb_live_process_rss_bytes Resident memory per HPB process group\n# TYPE hpb_live_process_rss_bytes gauge\n")
	for _, g := range snap.System.Processes {
		fmt.Fprintf(&b, "hpb_live_process_rss_bytes{role=%q} %d\n", g.Role, g.RSS)
	}
	_, _ = w.Write([]byte(b.String()))
}
