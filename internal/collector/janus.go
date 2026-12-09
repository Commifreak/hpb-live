package collector

import (
	"context"
	"encoding/json"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/commifreak/hpb-live/internal/janus"
	"github.com/commifreak/hpb-live/internal/logx"
	"github.com/commifreak/hpb-live/internal/redact"
)

// counterKey identifies one medium of one handle.
type counterKey struct {
	handle uint64
	mid    string
}

type mediumCounters struct {
	at         int64 // janus monotonic µs
	inBytes    int64
	outBytes   int64
	inPackets  int64
	outPackets int64
	lost       int64
	lostRemote int64
	nacksIn    int64
	nacksOut   int64
}

// janusPoller polls the Admin API and keeps counter state between polls.
type janusPoller struct {
	admin       *janus.Admin
	concurrency int
	salt        []byte

	mu   sync.Mutex
	prev map[counterKey]mediumCounters

	info     *janus.ServerInfo
	infoAt   time.Time
	rawInfo  json.RawMessage
	rawRooms json.RawMessage
	rawPub   json.RawMessage // one publisher handle_info, for debug bundles
	rawSub   json.RawMessage // one subscriber handle_info, for debug bundles
}

func newJanusPoller(admin *janus.Admin, concurrency int, salt []byte) *janusPoller {
	return &janusPoller{admin: admin, concurrency: concurrency, salt: salt, prev: map[counterKey]mediumCounters{}}
}

type handleResult struct {
	session, handle uint64
	raw             json.RawMessage
	info            *janus.HandleInfo
	vr              *janus.VideoRoomInfo
}

func (p *janusPoller) poll(ctx context.Context) JanusSnapshot {
	start := time.Now()
	js := JanusSnapshot{Enabled: true, PolledAt: start, Publishers: []PublisherInfo{}, Clients: []ClientInfo{}}

	// Server info changes rarely; refresh every 10 minutes.
	if p.info == nil || time.Since(p.infoAt) > 10*time.Minute {
		info, raw, err := p.admin.Info(ctx)
		if err != nil {
			js.Error = err.Error()
			return js
		}
		p.mu.Lock()
		p.info, p.infoAt, p.rawInfo = info, time.Now(), raw
		p.mu.Unlock()
		logx.Debugf("janus info: %s %s", info.Name, info.VersionString)
	}
	js.Name = p.info.Name
	js.Version = p.info.VersionString

	rooms, rawRooms, err := p.admin.ListVideoRooms(ctx)
	if err != nil {
		logx.Debugf("janus videoroom list failed: %v", err)
	}
	p.mu.Lock()
	p.rawRooms = rawRooms
	p.mu.Unlock()
	js.VideoRooms = len(rooms)
	roomDesc := map[uint64]string{}
	for _, r := range rooms {
		roomDesc[r.Room] = r.Description
	}

	sessions, err := p.admin.ListSessions(ctx)
	if err != nil {
		js.Error = err.Error()
		p.info = nil // re-read server info after Janus comes back (it may have been upgraded)
		return js
	}
	js.Sessions = len(sessions)

	var pairs [][2]uint64
	for _, s := range sessions {
		handles, err := p.admin.ListHandles(ctx, s)
		if err != nil {
			logx.Debugf("janus list_handles %d: %v", s, err)
			continue
		}
		for _, h := range handles {
			pairs = append(pairs, [2]uint64{s, h})
		}
	}
	js.Handles = len(pairs)

	results := make([]handleResult, len(pairs))
	sem := make(chan struct{}, p.concurrency)
	var wg sync.WaitGroup
	for i, pr := range pairs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, s, h uint64) {
			defer wg.Done()
			defer func() { <-sem }()
			raw, err := p.admin.HandleInfo(ctx, s, h)
			if err != nil {
				// Handles disappear all the time when people leave; not an error.
				logx.Debugf("janus handle_info %d/%d: %v", s, h, err)
				return
			}
			info, vr, err := janus.ParseHandleInfo(raw)
			if err != nil {
				logx.Debugf("janus handle_info %d/%d decode: %v", s, h, err)
				return
			}
			results[i] = handleResult{session: s, handle: h, raw: raw, info: info, vr: vr}
		}(i, pr[0], pr[1])
	}
	wg.Wait()

	p.mu.Lock()
	defer p.mu.Unlock()
	next := map[counterKey]mediumCounters{}

	pubByRoom := map[uint64]*PublisherInfo{}
	var pubs []*PublisherInfo
	type sub struct {
		room uint64
		info SubscriberInfo
	}
	var subs []sub

	var lossW, lossN, rttSum, jitSum float64
	var rttN, jitN int

	for _, r := range results {
		if r.info == nil || r.vr == nil {
			continue
		}
		room, _ := strconv.ParseUint(string(r.vr.Room), 10, 64)
		conn := connInfo(r.info)
		switch conn.ICEState {
		case "connected", "ready", "completed":
			js.Totals.Connected++
		case "failed":
			js.Totals.Failed++
		}
		if conn.CandidateType == "relay" {
			js.Totals.Relay++
		}
		if conn.Transport == "tcp" {
			js.Totals.TCP++
		}
		if conn.IPVersion == "6" {
			js.Totals.IPv6++
		}

		switch r.vr.Type {
		case "publisher":
			media, inBps, _ := p.mediaStats(r.info, true, next)
			pi := &PublisherInfo{
				HandleID: r.handle,
				Room:     room,
				Conn:     conn,
				Media:    media,
				InBps:    inBps,
				Talking:  r.vr.Talking,
				Bitrate:  r.vr.Bitrate,
				Stream:   "video",
			}
			if desc, ok := roomDesc[room]; ok {
				if i := strings.LastIndexByte(desc, '|'); i > 0 {
					pi.Participant = redact.ShortHash(p.salt, desc[:i])
					pi.Stream = desc[i+1:]
				}
			}
			pi.LossPct, pi.RTTMs, _, pi.Quality = summarize(media)
			pubByRoom[room] = pi
			pubs = append(pubs, pi)
			js.Totals.InBps += inBps
			p.rawPub = r.raw
		case "subscriber":
			media, _, outBps := p.mediaStats(r.info, false, next)
			si := SubscriberInfo{HandleID: r.handle, Conn: conn, Media: media, OutBps: outBps}
			if r.vr.Paused != nil {
				si.Paused = *r.vr.Paused
			}
			si.LossPct, si.RTTMs, si.JitterMs, si.Quality = summarize(media)
			subs = append(subs, sub{room: room, info: si})
			js.Totals.OutBps += outBps
			p.rawSub = r.raw
		default:
			continue
		}
	}

	for _, s := range subs {
		if pub, ok := pubByRoom[s.room]; ok {
			pub.Subscribers = append(pub.Subscribers, s.info)
			pub.SubsOutBps += s.info.OutBps
		} else {
			js.Orphans++
		}
	}

	// Aggregates per connection.
	addConn := func(loss, rtt, jitter *float64, weight float64) {
		if loss != nil {
			if weight <= 0 {
				weight = 1
			}
			lossW += *loss * weight
			lossN += weight
		}
		if rtt != nil && *rtt > 0 {
			rttSum += *rtt
			rttN++
		}
		if jitter != nil {
			jitSum += *jitter
			jitN++
		}
	}

	clients := map[string]*ClientInfo{}
	getClient := func(ip string) *ClientInfo {
		if ip == "" {
			ip = "unknown"
		}
		c, ok := clients[ip]
		if !ok {
			c = &ClientInfo{IP: ip, Participants: []string{}, CandidateTypes: []string{}, Transports: []string{}}
			clients[ip] = c
		}
		return c
	}
	type rttAcc struct {
		sum float64
		n   int
	}
	clientRTT := map[string]*rttAcc{}
	trackClient := func(c *ClientInfo, conn ConnInfo, loss, rtt *float64) {
		if conn.CandidateType != "" && !contains(c.CandidateTypes, conn.CandidateType) {
			c.CandidateTypes = append(c.CandidateTypes, conn.CandidateType)
		}
		if conn.Transport != "" && !contains(c.Transports, conn.Transport) {
			c.Transports = append(c.Transports, conn.Transport)
		}
		if loss != nil && (c.WorstLossPct == nil || *loss > *c.WorstLossPct) {
			v := *loss
			c.WorstLossPct = &v
		}
		if rtt != nil && *rtt > 0 {
			a := clientRTT[c.IP]
			if a == nil {
				a = &rttAcc{}
				clientRTT[c.IP] = a
			}
			a.sum += *rtt
			a.n++
		}
	}

	participants := map[string]bool{}
	for _, pub := range pubs {
		js.Totals.Publishers++
		var jit *float64
		_, _, jit, _ = summarize(pub.Media)
		addConn(pub.LossPct, pub.RTTMs, jit, pub.InBps)
		if pub.LossPct != nil && *pub.LossPct >= badLossPct {
			js.Totals.BadLinks++
		}
		c := getClient(pub.Conn.ClientIP)
		c.Publishing++
		c.UpBps += pub.InBps
		if pub.Participant != "" {
			participants[pub.Participant] = true
			if !contains(c.Participants, pub.Participant) {
				c.Participants = append(c.Participants, pub.Participant)
			}
		}
		trackClient(c, pub.Conn, pub.LossPct, pub.RTTMs)
		sort.Slice(pub.Subscribers, func(i, j int) bool { return pub.Subscribers[i].HandleID < pub.Subscribers[j].HandleID })
		if pub.Subscribers == nil {
			pub.Subscribers = []SubscriberInfo{}
		}
		js.Publishers = append(js.Publishers, *pub)
	}
	for _, s := range subs {
		js.Totals.Subscribers++
		addConn(s.info.LossPct, s.info.RTTMs, s.info.JitterMs, s.info.OutBps)
		if s.info.LossPct != nil && *s.info.LossPct >= badLossPct {
			js.Totals.BadLinks++
		}
		c := getClient(s.info.Conn.ClientIP)
		c.Receiving++
		c.DownBps += s.info.OutBps
		trackClient(c, s.info.Conn, s.info.LossPct, s.info.RTTMs)
	}
	for ip, c := range clients {
		if a := clientRTT[ip]; a != nil && a.n > 0 {
			v := a.sum / float64(a.n)
			c.AvgRTTMs = &v
		}
		sort.Strings(c.Participants)
		js.Clients = append(js.Clients, *c)
	}
	sort.Slice(js.Clients, func(i, j int) bool {
		a, b := js.Clients[i], js.Clients[j]
		if a.UpBps+a.DownBps != b.UpBps+b.DownBps {
			return a.UpBps+a.DownBps > b.UpBps+b.DownBps
		}
		return a.IP < b.IP
	})
	sort.Slice(js.Publishers, func(i, j int) bool {
		a, b := js.Publishers[i], js.Publishers[j]
		if a.Participant != b.Participant {
			return a.Participant < b.Participant
		}
		return a.Stream < b.Stream
	})
	js.Totals.Participants = len(participants)
	if lossN > 0 {
		v := lossW / lossN
		js.Totals.LossPct = &v
	}
	if rttN > 0 {
		v := rttSum / float64(rttN)
		js.Totals.RTTMs = &v
	}
	if jitN > 0 {
		v := jitSum / float64(jitN)
		js.Totals.JitterMs = &v
	}

	p.prev = next
	js.OK = true
	js.PollMs = time.Since(start).Milliseconds()
	return js
}

const badLossPct = 5.0

// minLossPackets is the minimum number of packets (received + lost) in a
// measurement window for a loss percentage.
const minLossPackets = 50

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func connInfo(h *janus.HandleInfo) ConnInfo {
	var c ConnInfo
	if h.WebRTC == nil {
		return c
	}
	c.ICEState = h.WebRTC.ICE.State
	c.DTLSState = h.WebRTC.DTLS.State
	if h.WebRTC.ICE.Connected > 0 && h.CurrentTime > h.WebRTC.ICE.Connected {
		c.ConnectedSec = (h.CurrentTime - h.WebRTC.ICE.Connected) / 1_000_000
	}
	pair, ok := janus.ParseSelectedPair(h.WebRTC.ICE.SelectedPair)
	if ok {
		c.RemoteIP = pair.RemoteIP
		c.CandidateType = pair.RemoteType
		c.Transport = pair.RemoteTransport
	}
	c.ClientIP = janus.ClientAddress(h.WebRTC.ICE.RemoteCandidates, pair)
	if a, err := netip.ParseAddr(c.ClientIP); err == nil {
		if a.Unmap().Is4() {
			c.IPVersion = "4"
		} else {
			c.IPVersion = "6"
		}
	}
	return c
}

// mediaStats computes per-medium rates from cumulative counters. inbound is
// true for publishers (Janus receives media) and false for subscribers.
func (p *janusPoller) mediaStats(h *janus.HandleInfo, inbound bool, next map[counterKey]mediumCounters) ([]MediaInfo, float64, float64) {
	if h.WebRTC == nil {
		return []MediaInfo{}, 0, 0
	}
	out := []MediaInfo{}
	var inBps, outBps float64
	for _, mid := range janus.SortedMIDs(h.WebRTC.Media) {
		m := h.WebRTC.Media[mid]
		if m.Type != "audio" && m.Type != "video" {
			continue
		}
		in := m.Stats.In
		inBytes, inPackets, inLast := in.Bytes, in.Packets, in.BytesLastSec
		layers := 0
		for _, sim := range []*janus.StreamCounters{in.Sim1, in.Sim2} {
			if sim != nil {
				inBytes += sim.Bytes
				inPackets += sim.Packets
				inLast += sim.BytesLastSec
				layers++
			}
		}
		if layers > 0 {
			layers++
		}
		main := m.RTCP["main"]
		cur := mediumCounters{
			at:         h.CurrentTime,
			inBytes:    inBytes,
			outBytes:   m.Stats.Out.Bytes,
			inPackets:  inPackets,
			outPackets: m.Stats.Out.Packets,
			lost:       main.Lost,
			lostRemote: main.LostByRemote,
			nacksIn:    in.NACKs,
			nacksOut:   m.Stats.Out.NACKs,
		}
		key := counterKey{h.HandleID, mid}
		next[key] = cur

		mi := MediaInfo{Type: m.Type, MID: mid, Codec: m.Codecs.Codec, Layers: layers}
		prev, havePrev := p.prev[key]
		dt := 0.0
		if havePrev {
			dt = float64(cur.at-prev.at) / 1e6
		}
		valid := havePrev && dt > 0.2 && cur.inBytes >= prev.inBytes && cur.outBytes >= prev.outBytes

		var lossNum, lossDen float64
		if inbound {
			if valid {
				mi.Bps = float64(cur.inBytes-prev.inBytes) * 8 / dt
				mi.PPS = float64(cur.inPackets-prev.inPackets) / dt
				mi.NACKRate = nonNeg(float64(cur.nacksIn-prev.nacksIn)) / dt
				lossNum = nonNeg(float64(cur.lost - prev.lost))
				lossDen = lossNum + nonNeg(float64(cur.inPackets-prev.inPackets))
			} else {
				mi.Bps = float64(inLast) * 8
				lossNum = float64(cur.lost)
				lossDen = lossNum + float64(cur.inPackets)
			}
			inBps += mi.Bps
		} else {
			if valid {
				mi.Bps = float64(cur.outBytes-prev.outBytes) * 8 / dt
				mi.PPS = float64(cur.outPackets-prev.outPackets) / dt
				mi.NACKRate = nonNeg(float64(cur.nacksOut-prev.nacksOut)) / dt
				lossNum = nonNeg(float64(cur.lostRemote - prev.lostRemote))
				lossDen = lossNum + nonNeg(float64(cur.outPackets-prev.outPackets))
			} else {
				mi.Bps = float64(m.Stats.Out.BytesLastSec) * 8
				lossNum = float64(cur.lostRemote)
				lossDen = lossNum + float64(cur.outPackets)
			}
			outBps += mi.Bps
		}
		// A handful of packets (new connection, paused or audio-only stream)
		// gives meaningless percentages, e.g. 100 % for 2 lost of 2.
		if lossDen >= minLossPackets {
			v := lossNum / lossDen * 100
			mi.LossPct = &v
		}
		if _, ok := m.RTCP["main"]; ok {
			if main.RTT > 0 {
				v := float64(main.RTT)
				mi.RTTMs = &v
			}
			j := main.JitterLocal
			q := main.InLinkQuality
			if !inbound {
				j = main.JitterRemote
				q = main.OutLinkQuality
			}
			jv := float64(j)
			mi.JitterMs = &jv
			if q > 0 { // Janus reports 0 until it has enough RTCP data
				mi.Quality = &q
			}
		}
		out = append(out, mi)
	}
	return out, inBps, outBps
}

func nonNeg(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

// summarize combines the media of one connection: packet-weighted loss,
// maximum RTT and jitter, minimum link quality.
func summarize(media []MediaInfo) (loss, rtt, jitter *float64, quality *int64) {
	var lossSum, lossW float64
	for _, m := range media {
		if m.LossPct != nil {
			w := m.PPS
			if w <= 0 {
				w = 1
			}
			lossSum += *m.LossPct * w
			lossW += w
		}
		if m.RTTMs != nil && (rtt == nil || *m.RTTMs > *rtt) {
			v := *m.RTTMs
			rtt = &v
		}
		if m.JitterMs != nil && (jitter == nil || *m.JitterMs > *jitter) {
			v := *m.JitterMs
			jitter = &v
		}
		if m.Quality != nil && (quality == nil || *m.Quality < *quality) {
			v := *m.Quality
			quality = &v
		}
	}
	if lossW > 0 {
		v := lossSum / lossW
		loss = &v
	}
	return
}

// debugRaw returns the raw responses kept for debug bundles.
func (p *janusPoller) debugRaw() map[string]json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]json.RawMessage{}
	if p.rawInfo != nil {
		out["info"] = p.rawInfo
	}
	if p.rawRooms != nil {
		out["videoroom_list"] = p.rawRooms
	}
	if p.rawPub != nil {
		out["handle_info_publisher"] = p.rawPub
	}
	if p.rawSub != nil {
		out["handle_info_subscriber"] = p.rawSub
	}
	return out
}
