package janus

import "testing"

func TestParseSelectedPair(t *testing.T) {
	p, ok := ParseSelectedPair("172.18.0.5:10032 [host,udp] <-> 203.0.113.7:51234 [srflx,udp]")
	if !ok || p.RemoteIP != "203.0.113.7" || p.RemotePort != 51234 || p.RemoteType != "srflx" || p.RemoteTransport != "udp" || p.LocalType != "host" {
		t.Fatalf("pair = %+v ok=%v", p, ok)
	}
	p, ok = ParseSelectedPair("[2001:db8::1]:10032 [host,udp] <-> [2001:db8::2]:5000 [relay,tcp]")
	if !ok || p.RemoteIP != "2001:db8::2" || p.RemoteType != "relay" || p.RemoteTransport != "tcp" {
		t.Fatalf("v6 pair = %+v ok=%v", p, ok)
	}
	if _, ok := ParseSelectedPair("garbage"); ok {
		t.Fatal("garbage parsed")
	}
}

func TestClientAddress(t *testing.T) {
	relayed := SelectedPair{RemoteIP: "172.18.0.5", RemoteType: "relay", RemoteTransport: "udp"}
	cands := []string{
		"candidate:1 1 udp 2122260223 4a5b6c7d-1111-2222-3333-444455556666.local 54321 typ host",
		"candidate:2 1 udp 1686052607 198.51.100.20 61000 typ srflx raddr 0.0.0.0 rport 0",
		"candidate:3 1 udp 41885439 172.18.0.5 50000 typ relay raddr 198.51.100.20 rport 61000",
	}
	if got := ClientAddress(cands, relayed); got != "198.51.100.20" {
		t.Fatalf("relayed client = %q", got)
	}
	onlyRelay := []string{"1 1 udp 41885439 172.18.0.5 50000 typ relay raddr 198.51.100.30 rport 61000"}
	if got := ClientAddress(onlyRelay, relayed); got != "198.51.100.30" {
		t.Fatalf("relay raddr client = %q", got)
	}
	direct := SelectedPair{RemoteIP: "198.51.100.40", RemoteType: "srflx"}
	if got := ClientAddress(nil, direct); got != "198.51.100.40" {
		t.Fatalf("direct client = %q", got)
	}
}
