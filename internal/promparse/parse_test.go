package promparse

import (
	"math"
	"testing"
)

const sample = `# HELP signaling_room_sessions The current number of sessions in a room
# TYPE signaling_room_sessions gauge
signaling_room_sessions{backend="backend-1",clienttype="client",room="abc\"d"} 3
signaling_room_sessions{backend="backend-1",clienttype="internal",room="xyz"} 1
signaling_mcu_publishers{type="video"} 5
signaling_client_rtt_bucket{le="1"} 2
signaling_client_rtt_bucket{le="10"} 6
signaling_client_rtt_bucket{le="+Inf"} 8
signaling_client_rtt_sum 40
signaling_client_rtt_count 8
broken line
`

func TestParse(t *testing.T) {
	f := Parse(sample)
	if got := f.Sum("signaling_room_sessions", nil); got != 4 {
		t.Fatalf("sum = %v", got)
	}
	if got := f.Sum("signaling_room_sessions", map[string]string{"clienttype": "client"}); got != 3 {
		t.Fatalf("filtered sum = %v", got)
	}
	if room := f["signaling_room_sessions"][0].Labels["room"]; room != `abc"d` {
		t.Fatalf("escaped label = %q", room)
	}
	if got := f.ByLabel("signaling_mcu_publishers", "type")["video"]; got != 5 {
		t.Fatalf("by label = %v", got)
	}
	b, sum, count := f.Histogram("signaling_client_rtt")
	if len(b) != 3 || sum != 40 || count != 8 || !math.IsInf(b[2].Le, 1) {
		t.Fatalf("histogram = %v %v %v", b, sum, count)
	}
	if q := Quantile(0.5, b); q < 1 || q > 10 {
		t.Fatalf("p50 = %v", q)
	}
}

func TestDeltaBuckets(t *testing.T) {
	prev := []Bucket{{1, 2}, {10, 4}, {math.Inf(1), 4}}
	cur := []Bucket{{1, 2}, {10, 6}, {math.Inf(1), 8}}
	d := DeltaBuckets(cur, prev)
	if d[0].Count != 0 || d[1].Count != 2 || d[2].Count != 4 {
		t.Fatalf("delta = %v", d)
	}
	if reset := DeltaBuckets(prev, cur); reset[1].Count != 4 {
		t.Fatalf("reset handling = %v", reset)
	}
}
