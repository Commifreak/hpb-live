package janus

import (
	"encoding/json"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

// HandleInfo is the subset of a Janus 1.x handle_info answer that hpb-live uses.
type HandleInfo struct {
	SessionID      uint64          `json:"session_id"`
	HandleID       uint64          `json:"handle_id"`
	OpaqueID       string          `json:"opaque_id"`
	Created        int64           `json:"created"`      // monotonic µs
	CurrentTime    int64           `json:"current_time"` // monotonic µs
	Plugin         string          `json:"plugin"`
	PluginSpecific json.RawMessage `json:"plugin_specific"`
	Flags          map[string]bool `json:"flags"`
	ICEMode        string          `json:"ice-mode"`
	ICERole        string          `json:"ice-role"`
	QueuedPackets  int             `json:"queued-packets"`
	WebRTC         *WebRTCInfo     `json:"webrtc"`
}

// WebRTCInfo is the "webrtc" object of handle_info.
type WebRTCInfo struct {
	ICE struct {
		State            string   `json:"state"`
		Gathered         int64    `json:"gathered"`
		Connected        int64    `json:"connected"`
		LocalCandidates  []string `json:"local-candidates"`
		RemoteCandidates []string `json:"remote-candidates"`
		SelectedPair     string   `json:"selected-pair"`
		Ready            int      `json:"ready"`
	} `json:"ice"`
	DTLS struct {
		Role            string `json:"dtls-role"`
		State           string `json:"dtls-state"`
		Retransmissions int    `json:"retransmissions"`
		Valid           bool   `json:"valid"`
		SRTPProfile     string `json:"srtp-profile"`
		Ready           bool   `json:"ready"`
		Connected       int64  `json:"connected"`
	} `json:"dtls"`
	BWE struct {
		TWCC bool `json:"twcc"`
	} `json:"bwe"`
	Media map[string]MediumInfo `json:"media"`
}

// MediumInfo is one m-line of a PeerConnection.
type MediumInfo struct {
	Type      string `json:"type"`
	MIndex    int    `json:"mindex"`
	MID       string `json:"mid"`
	DoNACKs   bool   `json:"do_nacks"`
	Direction struct {
		Send bool `json:"send"`
		Recv bool `json:"recv"`
	} `json:"direction"`
	Codecs struct {
		Codec string `json:"codec"`
	} `json:"codecs"`
	RTCP  map[string]RTCPStats `json:"rtcp"` // "main", "sim1", "sim2"
	Stats struct {
		In  StreamCounters `json:"in"`
		Out StreamCounters `json:"out"`
	} `json:"stats"`
}

// RTCPStats are the RTCP derived values of a medium.
type RTCPStats struct {
	Base                int64 `json:"base"`
	RTT                 int64 `json:"rtt"`
	Lost                int64 `json:"lost"`
	LostByRemote        int64 `json:"lost-by-remote"`
	JitterLocal         int64 `json:"jitter-local"`
	JitterRemote        int64 `json:"jitter-remote"`
	InLinkQuality       int64 `json:"in-link-quality"`
	InMediaLinkQuality  int64 `json:"in-media-link-quality"`
	OutLinkQuality      int64 `json:"out-link-quality"`
	OutMediaLinkQuality int64 `json:"out-media-link-quality"`
}

// StreamCounters are cumulative packet/byte counters.
type StreamCounters struct {
	Packets         int64           `json:"packets"`
	Bytes           int64           `json:"bytes"`
	BytesLastSec    int64           `json:"bytes_lastsec"`
	NACKs           int64           `json:"nacks"`
	Retransmissions int64           `json:"retransmissions"`
	Sim1            *StreamCounters `json:"video-simulcast-1"`
	Sim2            *StreamCounters `json:"video-simulcast-2"`
}

// VideoRoomInfo is the plugin_specific object of a videoroom handle.
type VideoRoomInfo struct {
	Type      string          `json:"type"` // "publisher", "subscriber", "none"
	Room      json.Number     `json:"room"` // number (or string with string_ids)
	ID        json.RawMessage `json:"id"`
	Display   string          `json:"display"`
	Bitrate   int64           `json:"bitrate"`
	Talking   *bool           `json:"talking"`
	Destroyed int64           `json:"destroyed"`
	Answered  *bool           `json:"answered"`
	Paused    *bool           `json:"paused"`
	Streams   []struct {
		Type      string          `json:"type"`
		MID       string          `json:"mid"`
		Codec     string          `json:"codec"`
		FeedID    json.RawMessage `json:"feed_id"`
		Send      *bool           `json:"send"`
		Simulcast json.RawMessage `json:"simulcast"`
		Substream *int            `json:"substream"`
		Temporal  *int            `json:"temporal"`
	} `json:"streams"`
}

// ParseHandleInfo decodes a raw handle_info "info" object.
func ParseHandleInfo(raw json.RawMessage) (*HandleInfo, *VideoRoomInfo, error) {
	var h HandleInfo
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, nil, err
	}
	var vr *VideoRoomInfo
	if h.Plugin == "janus.plugin.videoroom" && len(h.PluginSpecific) > 0 {
		var v VideoRoomInfo
		if err := json.Unmarshal(h.PluginSpecific, &v); err == nil {
			vr = &v
		}
	}
	return &h, vr, nil
}

// SelectedPair is the parsed "selected-pair" string, e.g.
// "172.18.0.5:10032 [host,udp] <-> 203.0.113.7:51234 [srflx,udp]".
type SelectedPair struct {
	LocalIP, RemoteIP     string
	LocalPort, RemotePort int
	LocalType, RemoteType string
	LocalTransport        string
	RemoteTransport       string
}

// ParseSelectedPair parses Janus' selected-pair string.
func ParseSelectedPair(s string) (SelectedPair, bool) {
	var p SelectedPair
	parts := strings.Split(s, " <-> ")
	if len(parts) != 2 {
		return p, false
	}
	var ok1, ok2 bool
	p.LocalIP, p.LocalPort, p.LocalType, p.LocalTransport, ok1 = parseEndpoint(parts[0])
	p.RemoteIP, p.RemotePort, p.RemoteType, p.RemoteTransport, ok2 = parseEndpoint(parts[1])
	return p, ok1 && ok2
}

func parseEndpoint(s string) (ip string, port int, typ, transport string, ok bool) {
	s = strings.TrimSpace(s)
	sp := strings.LastIndex(s, " [")
	if sp < 0 || !strings.HasSuffix(s, "]") {
		return
	}
	addr := s[:sp]
	meta := strings.Split(strings.TrimSuffix(s[sp+2:], "]"), ",")
	if len(meta) == 2 {
		typ, transport = meta[0], meta[1]
	}
	colon := strings.LastIndex(addr, ":")
	if colon < 0 {
		return
	}
	ip = strings.Trim(addr[:colon], "[]")
	port, _ = strconv.Atoi(addr[colon+1:])
	ok = true
	return
}

// Candidate is a parsed ICE candidate line.
type Candidate struct {
	Transport string
	IP        string
	Port      int
	Type      string
	RelAddr   string
}

// ParseCandidate parses an SDP candidate attribute value like
// "1 1 udp 2122260223 192.0.2.4 54321 typ host" (with or without "candidate:").
func ParseCandidate(s string) (Candidate, bool) {
	var c Candidate
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "a="), "candidate:")
	f := strings.Fields(s)
	if len(f) < 8 || f[6] != "typ" {
		return c, false
	}
	c.Transport = strings.ToLower(f[2])
	c.IP = f[4]
	c.Port, _ = strconv.Atoi(f[5])
	c.Type = f[7]
	for i := 8; i+1 < len(f); i++ {
		if f[i] == "raddr" {
			c.RelAddr = f[i+1]
		}
	}
	return c, true
}

// ClientAddress returns the best guess of the client's public address from
// the remote candidates and the selected pair. In typical AIO setups Janus
// only has container-internal addresses, so media is relayed through a TURN
// server (the bundled eturnal or an external one such as coturn) and the
// selected remote address is the TURN relay; the client's own address is then
// taken from its server-reflexive candidate or the relay candidate's related
// address.
func ClientAddress(remoteCandidates []string, pair SelectedPair) string {
	var srflx, relayRaddr, host string
	for _, cs := range remoteCandidates {
		c, ok := ParseCandidate(cs)
		if !ok {
			continue
		}
		switch c.Type {
		case "srflx":
			if srflx == "" && validPublic(c.IP) {
				srflx = c.IP
			}
		case "relay":
			if relayRaddr == "" && validPublic(c.RelAddr) {
				relayRaddr = c.RelAddr
			}
		case "host":
			if host == "" && validIP(c.IP) {
				host = c.IP
			}
		}
	}
	switch {
	case pair.RemoteType != "relay" && pair.RemoteType != "" && validIP(pair.RemoteIP):
		return pair.RemoteIP
	case srflx != "":
		return srflx
	case relayRaddr != "":
		return relayRaddr
	case host != "":
		return host
	}
	return pair.RemoteIP
}

func validIP(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && !a.IsUnspecified()
}

func validPublic(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && !a.IsUnspecified() && !a.IsLoopback()
}

// SortedMIDs returns medium keys in m-line order.
func SortedMIDs(m map[string]MediumInfo) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]].MIndex < m[keys[j]].MIndex })
	return keys
}
