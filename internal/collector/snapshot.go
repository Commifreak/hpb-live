package collector

import (
	"encoding/json"
	"math"
	"time"
)

// Snapshot is the complete live state at one point in time. It is sent to the
// browser as JSON. It may contain client IP addresses (shown in the UI) but is
// never written to the database; only Metrics are persisted.
type Snapshot struct {
	Time      time.Time         `json:"time"`
	Version   string            `json:"version"`
	Interval  float64           `json:"interval"`
	Signaling SignalingSnapshot `json:"signaling"`
	Janus     JanusSnapshot     `json:"janus"`
	System    SystemSnapshot    `json:"system"`
	Alerts    []Alert           `json:"alerts"`
	Metrics   Metrics           `json:"metrics"`
	TURNTest  *TURNTestSnapshot `json:"turn_test,omitempty"`
}

// Alert is a highlighted problem in the UI.
type Alert struct {
	Level   string `json:"level"` // info, warn, crit
	Source  string `json:"source"`
	Message string `json:"message"`
}

// SignalingSnapshot describes the signaling server.
type SignalingSnapshot struct {
	OK       bool     `json:"ok"`
	Error    string   `json:"error,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Version  string   `json:"version,omitempty"`
	Features []string `json:"features,omitempty"`

	Rooms          int            `json:"rooms"`
	Sessions       int            `json:"sessions"`
	SessionsByType map[string]int `json:"sessions_by_type"`
	CallSessions   int            `json:"call_sessions"`
	CallRooms      int            `json:"call_rooms"`
	RoomList       []RoomInfo     `json:"room_list"`

	MCU *MCUInfo `json:"mcu,omitempty"`

	Publishers        map[string]float64 `json:"publishers"`
	Subscribers       map[string]float64 `json:"subscribers"`
	PublisherStreams  map[string]float64 `json:"publisher_streams"`
	SubscriberStreams map[string]float64 `json:"subscriber_streams"`

	ClientRTTP50 *float64 `json:"client_rtt_p50_ms,omitempty"`
	ClientRTTP95 *float64 `json:"client_rtt_p95_ms,omitempty"`

	BackendRequestRate *float64 `json:"backend_request_rate,omitempty"`
	BackendErrorRate   *float64 `json:"backend_error_rate,omitempty"`
	BackendAvgMs       *float64 `json:"backend_avg_ms,omitempty"`
	MessageRate        *float64 `json:"message_rate,omitempty"`
	ClientRxBps        *float64 `json:"client_rx_bps,omitempty"`
	ClientTxBps        *float64 `json:"client_tx_bps,omitempty"`

	SessionsTotal float64 `json:"sessions_total"`
	Goroutines    float64 `json:"goroutines"`
	OpenFDs       float64 `json:"open_fds"`
	MaxFDs        float64 `json:"max_fds"`
}

// RoomInfo is one Talk conversation as seen by the signaling server. ID is a
// salted hash of the room token.
type RoomInfo struct {
	ID       string         `json:"id"`
	Sessions int            `json:"sessions"`
	InCall   int            `json:"in_call"`
	ByType   map[string]int `json:"by_type"`
}

// MCUInfo is the signaling server's view of its Janus connection.
type MCUInfo struct {
	Connected  bool       `json:"connected"`
	Uptime     *time.Time `json:"connected_since,omitempty"`
	Publishers int64      `json:"publishers"`
	Clients    int64      `json:"clients"`
}

// JanusSnapshot describes the media server.
type JanusSnapshot struct {
	Enabled  bool      `json:"enabled"`
	OK       bool      `json:"ok"`
	Error    string    `json:"error,omitempty"`
	Name     string    `json:"name,omitempty"`
	Version  string    `json:"version,omitempty"`
	PolledAt time.Time `json:"polled_at"`
	PollMs   int64     `json:"poll_ms"`

	// Config describes the Admin API configuration inside the HPB container.
	Config *JanusConfigStatus `json:"config,omitempty"`

	Sessions   int `json:"sessions"`
	Handles    int `json:"handles"`
	VideoRooms int `json:"video_rooms"`

	Publishers []PublisherInfo `json:"publishers"`
	Clients    []ClientInfo    `json:"clients"`
	Orphans    int             `json:"orphan_subscribers"`
	Totals     JanusTotals     `json:"totals"`
}

// JanusTotals are aggregates over all connections.
type JanusTotals struct {
	Publishers   int      `json:"publishers"`
	Subscribers  int      `json:"subscribers"`
	InBps        float64  `json:"in_bps"`
	OutBps       float64  `json:"out_bps"`
	Connected    int      `json:"connected"`
	Relay        int      `json:"relay"`
	TCP          int      `json:"tcp"`
	IPv6         int      `json:"ipv6"`
	Failed       int      `json:"failed"`
	LossPct      *float64 `json:"loss_pct,omitempty"`
	RTTMs        *float64 `json:"rtt_ms,omitempty"`
	JitterMs     *float64 `json:"jitter_ms,omitempty"`
	BadLinks     int      `json:"bad_links"`
	Participants int      `json:"participants"`
}

// ConnInfo describes the transport of one PeerConnection.
type ConnInfo struct {
	ClientIP      string `json:"client_ip,omitempty"`
	RemoteIP      string `json:"remote_ip,omitempty"`
	CandidateType string `json:"candidate_type,omitempty"`
	Transport     string `json:"transport,omitempty"`
	IPVersion     string `json:"ip_version,omitempty"`
	ICEState      string `json:"ice_state,omitempty"`
	DTLSState     string `json:"dtls_state,omitempty"`
	ConnectedSec  int64  `json:"connected_sec"`
}

// MediaInfo describes one audio/video track of a connection.
type MediaInfo struct {
	Type     string   `json:"type"`
	MID      string   `json:"mid"`
	Codec    string   `json:"codec,omitempty"`
	Bps      float64  `json:"bps"`
	PPS      float64  `json:"pps"`
	LossPct  *float64 `json:"loss_pct,omitempty"`
	JitterMs *float64 `json:"jitter_ms,omitempty"`
	RTTMs    *float64 `json:"rtt_ms,omitempty"`
	Quality  *int64   `json:"quality,omitempty"`
	NACKRate float64  `json:"nack_rate"`
	Layers   int      `json:"layers,omitempty"`
}

// PublisherInfo is one published stream (camera/microphone or screen).
type PublisherInfo struct {
	HandleID    uint64           `json:"handle_id"`
	Participant string           `json:"participant,omitempty"`
	Stream      string           `json:"stream"`
	Room        uint64           `json:"room"`
	Conn        ConnInfo         `json:"conn"`
	Media       []MediaInfo      `json:"media"`
	InBps       float64          `json:"in_bps"`
	LossPct     *float64         `json:"loss_pct,omitempty"`
	RTTMs       *float64         `json:"rtt_ms,omitempty"`
	Quality     *int64           `json:"quality,omitempty"`
	Talking     *bool            `json:"talking,omitempty"`
	Bitrate     int64            `json:"bitrate_limit,omitempty"`
	Subscribers []SubscriberInfo `json:"subscribers"`
	SubsOutBps  float64          `json:"subs_out_bps"`
}

// SubscriberInfo is one receiving connection of a published stream.
type SubscriberInfo struct {
	HandleID uint64      `json:"handle_id"`
	Conn     ConnInfo    `json:"conn"`
	Media    []MediaInfo `json:"media"`
	OutBps   float64     `json:"out_bps"`
	LossPct  *float64    `json:"loss_pct,omitempty"`
	RTTMs    *float64    `json:"rtt_ms,omitempty"`
	JitterMs *float64    `json:"jitter_ms,omitempty"`
	Quality  *int64      `json:"quality,omitempty"`
	Paused   bool        `json:"paused,omitempty"`
}

// ClientInfo groups connections by client address (approximately one
// participant/device).
type ClientInfo struct {
	IP             string   `json:"ip"`
	Participants   []string `json:"participants"`
	Publishing     int      `json:"publishing"`
	Receiving      int      `json:"receiving"`
	UpBps          float64  `json:"up_bps"`
	DownBps        float64  `json:"down_bps"`
	WorstLossPct   *float64 `json:"worst_loss_pct,omitempty"`
	AvgRTTMs       *float64 `json:"avg_rtt_ms,omitempty"`
	CandidateTypes []string `json:"candidate_types"`
	Transports     []string `json:"transports"`
}

// SystemSnapshot describes processes, network and host.
type SystemSnapshot struct {
	PIDNamespaceShared bool        `json:"pid_namespace_shared"`
	Processes          []ProcGroup `json:"processes"`
	Host               HostInfo    `json:"host"`
	Net                NetInfo     `json:"net"`
	Error              string      `json:"error,omitempty"`
}

// ProcGroup aggregates processes with the same role.
type ProcGroup struct {
	Role    string  `json:"role"`
	Count   int     `json:"count"`
	PIDs    []int   `json:"pids"`
	CPUPct  float64 `json:"cpu_pct"`
	RSS     uint64  `json:"rss"`
	Threads int     `json:"threads"`
	FDs     int     `json:"fds"` // -1 if unreadable
	FDLimit uint64  `json:"fd_limit"`
	FDPct   float64 `json:"fd_pct"`
	FDErr   string  `json:"fd_error,omitempty"`
	UptimeS float64 `json:"uptime_s"`
	UID     int     `json:"uid"` // of the first process, -1 if unknown
	GID     int     `json:"gid"`
}

// HostInfo describes the Docker host (values from /proc are host-wide).
type HostInfo struct {
	CPUs       int        `json:"cpus"`
	CPUPct     float64    `json:"cpu_pct"`
	Load       [3]float64 `json:"load"`
	MemTotal   uint64     `json:"mem_total"`
	MemAvail   uint64     `json:"mem_available"`
	MemPct     float64    `json:"mem_pct"`
	FileAlloc  uint64     `json:"file_alloc"`
	FileMax    uint64     `json:"file_max"`
	UptimeSecs float64    `json:"uptime_s"`
}

// NetInfo describes the HPB container's network namespace.
type NetInfo struct {
	Interfaces     []IfaceInfo `json:"interfaces"`
	RxBps          float64     `json:"rx_bps"`
	TxBps          float64     `json:"tx_bps"`
	RxPps          float64     `json:"rx_pps"`
	TxPps          float64     `json:"tx_pps"`
	TCPInUse       uint64      `json:"tcp_inuse"`
	TCPTimeWait    uint64      `json:"tcp_timewait"`
	UDPInUse       uint64      `json:"udp_inuse"`
	UDPInErrPS     float64     `json:"udp_in_err_ps"`
	UDPRcvbufErrPS float64     `json:"udp_rcvbuf_err_ps"`
	UDPSndbufErrPS float64     `json:"udp_sndbuf_err_ps"`
	UDPInPS        float64     `json:"udp_in_ps"`
	UDPOutPS       float64     `json:"udp_out_ps"`
}

// IfaceInfo is one network interface.
type IfaceInfo struct {
	Name   string  `json:"name"`
	RxBps  float64 `json:"rx_bps"`
	TxBps  float64 `json:"tx_bps"`
	RxPps  float64 `json:"rx_pps"`
	TxPps  float64 `json:"tx_pps"`
	Errors uint64  `json:"errors"`
	Drops  uint64  `json:"drops"`
}

// Metrics are the flat values persisted to the database. Missing values are
// NaN internally and encoded as null in JSON.
type Metrics map[string]float64

// MarshalJSON encodes NaN/Inf as null (encoding/json rejects them).
func (m Metrics) MarshalJSON() ([]byte, error) {
	out := make(map[string]*float64, len(m))
	for k, v := range m {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			out[k] = nil
			continue
		}
		v := v
		out[k] = &v
	}
	return json.Marshal(out)
}
