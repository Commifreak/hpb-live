package redact

import (
	"strings"
	"testing"
)

func TestString(t *testing.T) {
	r := New("nextcloud.example.org")
	in := "connect https://nextcloud.example.org/ocs from 203.0.113.9:443 and 10.0.0.2, v6 2001:db8::1 local 127.0.0.1 plugin janus.plugin.videoroom"
	out := r.String(in)
	for _, leak := range []string{"nextcloud.example.org", "203.0.113.9", "10.0.0.2", "2001:db8::1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %q", leak, out)
		}
	}
	for _, keep := range []string{"127.0.0.1", "janus.plugin.videoroom", ":443"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("lost %q in %q", keep, out)
		}
	}
	// stable placeholders
	if r.IP("203.0.113.9") != r.IP("203.0.113.9") || r.IP("203.0.113.9") == r.IP("203.0.113.10") {
		t.Fatal("placeholders not stable/distinct")
	}
}

func TestJSON(t *testing.T) {
	r := New()
	v := r.JSON([]byte(`{"sdps":{"local":"v=0"},"webrtc":{"dtls":{"fingerprint":"AA:BB"},"ice":{"selected-pair":"172.18.0.5:1 [host,udp] <-> 198.51.100.1:2 [srflx,udp]"}},"admin_secret":"x"}`))
	m := v.(map[string]any)
	if m["sdps"] != "<redacted>" || m["admin_secret"] != "<redacted>" {
		t.Fatalf("not dropped: %v", m)
	}
	pair := m["webrtc"].(map[string]any)["ice"].(map[string]any)["selected-pair"].(string)
	if strings.Contains(pair, "198.51.100.1") || strings.Contains(pair, "172.18.0.5") {
		t.Fatalf("pair leaked: %s", pair)
	}
}

func TestPrometheusText(t *testing.T) {
	r := New()
	out := r.PrometheusText(`signaling_room_sessions{backend="https://cloud.example.org",room="abcd1234"} 3`)
	if strings.Contains(out, "abcd1234") || strings.Contains(out, "cloud.example.org") {
		t.Fatalf("leak: %s", out)
	}
}

func TestPrometheusTextHostLabel(t *testing.T) {
	r := New()
	out := r.PrometheusText(`signaling_http_client_pool_connections{host="cloud.example.com"} 0
x{address="192.0.2.10:3478"} 1
y{host="127.0.0.1:8081"} 1`)
	for _, leak := range []string{"cloud.example.com", "192.0.2.10"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leak %s: %s", leak, out)
		}
	}
	if !strings.Contains(out, `host="127.0.0.1:8081"`) {
		t.Fatalf("loopback should stay readable: %s", out)
	}
}
