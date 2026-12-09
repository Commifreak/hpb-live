package collector

import (
	"math"
	"sort"
	"time"

	"github.com/commifreak/hpb-live/internal/promparse"
	"github.com/commifreak/hpb-live/internal/redact"
	"github.com/commifreak/hpb-live/internal/signaling"
)

type signalingPrev struct {
	at      time.Time
	metrics promparse.Families
}

// buildSignaling converts a fetch result into the snapshot part. prev holds
// the previous metrics for rate calculations.
// window is an older sample (about a minute back) used for the client RTT
// histogram, because WebSocket pings are less frequent than the poll interval.
func buildSignaling(res *signaling.Result, fetchErr error, prev, window *signalingPrev, salt []byte, now time.Time, welcome *signaling.Welcome) SignalingSnapshot {
	s := SignalingSnapshot{
		SessionsByType:    map[string]int{},
		Publishers:        map[string]float64{},
		Subscribers:       map[string]float64{},
		PublisherStreams:  map[string]float64{},
		SubscriberStreams: map[string]float64{},
		RoomList:          []RoomInfo{},
	}
	if welcome != nil {
		s.Version = welcome.Version
		s.Features = welcome.Features
	}
	if fetchErr != nil {
		s.Error = fetchErr.Error()
		return s
	}
	s.OK = true
	for k, v := range res.Errors {
		if k == "welcome" {
			continue
		}
		s.Warnings = append(s.Warnings, k+": "+v)
	}
	sort.Strings(s.Warnings)

	if st := res.Stats; st != nil {
		s.Rooms = st.Rooms
		s.Sessions = st.Sessions
		if st.MCU != nil {
			s.MCU = &MCUInfo{
				Connected:  st.MCU.Connected,
				Uptime:     st.MCU.Uptime,
				Publishers: st.MCU.Publishers,
				Clients:    st.MCU.Clients,
			}
		}
	}

	m := res.Metrics
	if m == nil {
		return s
	}
	if res.Stats == nil {
		s.Rooms = int(m.Sum("signaling_hub_rooms", nil))
		s.Sessions = int(m.Sum("signaling_hub_sessions", nil))
	}

	// Per-room sessions, labelled with the (hashed) room token.
	rooms := map[string]*RoomInfo{}
	getRoom := func(token string) *RoomInfo {
		id := redact.ShortHash(salt, token)
		r, ok := rooms[id]
		if !ok {
			r = &RoomInfo{ID: id, ByType: map[string]int{}}
			rooms[id] = r
		}
		return r
	}
	for _, smp := range m["signaling_room_sessions"] {
		if smp.Value <= 0 {
			continue
		}
		r := getRoom(smp.Labels["room"])
		ct := smp.Labels["clienttype"]
		if ct == "" {
			ct = "client"
		}
		r.ByType[ct] += int(smp.Value)
		r.Sessions += int(smp.Value)
		s.SessionsByType[ct] += int(smp.Value)
	}
	for _, smp := range m["signaling_call_sessions"] {
		if smp.Value <= 0 {
			continue
		}
		r := getRoom(smp.Labels["room"])
		r.InCall += int(smp.Value)
		s.CallSessions += int(smp.Value)
	}
	for _, r := range rooms {
		if r.InCall > 0 {
			s.CallRooms++
		}
		s.RoomList = append(s.RoomList, *r)
	}
	sort.Slice(s.RoomList, func(i, j int) bool {
		a, b := s.RoomList[i], s.RoomList[j]
		if a.InCall != b.InCall {
			return a.InCall > b.InCall
		}
		if a.Sessions != b.Sessions {
			return a.Sessions > b.Sessions
		}
		return a.ID < b.ID
	})

	s.Publishers = m.ByLabel("signaling_mcu_publishers", "type")
	s.Subscribers = m.ByLabel("signaling_mcu_subscribers", "type")
	s.PublisherStreams = m.ByLabel("signaling_mcu_publisher_streams", "type")
	s.SubscriberStreams = m.ByLabel("signaling_mcu_subscriber_streams", "type")
	s.SessionsTotal = m.Sum("signaling_hub_sessions_total", nil)
	s.Goroutines = m.Sum("go_goroutines", nil)
	s.OpenFDs = m.Sum("process_open_fds", nil)
	s.MaxFDs = m.Sum("process_max_fds", nil)

	if prev != nil && prev.metrics != nil {
		dt := now.Sub(prev.at).Seconds()
		if dt > 0 {
			rate := func(name string, filter map[string]string) *float64 {
				if !m.Has(name) {
					return nil
				}
				d := m.Sum(name, filter) - prev.metrics.Sum(name, filter)
				if d < 0 { // counter reset (signaling restart)
					return nil
				}
				v := d / dt
				return &v
			}
			s.MessageRate = rate("signaling_server_messages_total", nil)
			s.ClientRxBps = mul(rate("signaling_client_bytes_total", map[string]string{"direction": "incoming"}), 8)
			s.ClientTxBps = mul(rate("signaling_client_bytes_total", map[string]string{"direction": "outgoing"}), 8)
			s.BackendRequestRate = rate("signaling_backend_client_requests_total", nil)
			s.BackendErrorRate = rate("signaling_backend_client_requests_errors_total", nil)

			// Average backend request duration over the interval.
			dSum := m.Sum("signaling_backend_client_requests_duration_sum", nil) - prev.metrics.Sum("signaling_backend_client_requests_duration_sum", nil)
			dCnt := m.Sum("signaling_backend_client_requests_duration_count", nil) - prev.metrics.Sum("signaling_backend_client_requests_duration_count", nil)
			if dCnt > 0 && dSum >= 0 {
				v := dSum / dCnt * 1000
				s.BackendAvgMs = &v
			}

		}
	}
	if window != nil && window.metrics != nil {
		// Client WebSocket RTT quantiles over the last minute.
		cur, _, _ := m.Histogram("signaling_client_rtt")
		old, _, _ := window.metrics.Histogram("signaling_client_rtt")
		if len(cur) > 0 {
			d := promparse.DeltaBuckets(cur, old)
			if p := promparse.Quantile(0.5, d); !math.IsNaN(p) {
				s.ClientRTTP50 = &p
			}
			if p := promparse.Quantile(0.95, d); !math.IsNaN(p) {
				s.ClientRTTP95 = &p
			}
		}
	}
	return s
}

func mul(v *float64, f float64) *float64 {
	if v == nil {
		return nil
	}
	r := *v * f
	return &r
}
