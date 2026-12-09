package janus

import (
	"strings"
	"testing"
	"time"
)

// Shortened nat block as in janus.jcfg.sample (Janus 1.x).
const natSample = `general: {
	admin_secret = "janusoverlord"
}

nat: {
	#stun_server = "stun.voip.eutelia.it"
	#stun_port = 3478
	nice_debug = false

	# You can configure a TURN server ...
	#turn_server = "myturnserver.com"
	#turn_port = 3478
	#turn_type = "udp"
	#turn_user = "myuser"
	#turn_pwd = "mypassword"

	#turn_rest_api = "http://yourbackend.com/path/to/api"
	ice_ignore_list = "vmnet"
	#ignore_unreachable_ice_server = true
}

media: {
	#ipv6 = true
}
`

func TestPatchTURN(t *testing.T) {
	if st := InspectTURN(natSample); st.Configured || st.REST {
		t.Fatalf("sample should have no TURN: %+v", st)
	}
	user, pwd := TURNCredentials("s3cret", "hpb-live-janus", time.Unix(1900000000, 0))
	want := TURNSettings{Server: "turn.example.com", Port: 443, Type: "tls", User: user, Pwd: pwd}
	out, err := PatchTURN(natSample, want)
	if err != nil {
		t.Fatal(err)
	}
	st := InspectTURN(out)
	if !st.Managed || st.Settings != want {
		t.Fatalf("unexpected state %+v", st)
	}
	if !strings.Contains(out, "\tignore_unreachable_ice_server = true\t# hpb-live") {
		t.Fatal("ignore_unreachable_ice_server not enabled")
	}
	if strings.Count(out, "\n") != strings.Count(natSample, "\n") {
		t.Fatal("lines should be replaced in place")
	}
	if !strings.Contains(out, "media: {\n\t#ipv6 = true\n}") || !strings.Contains(out, `admin_secret = "janusoverlord"`) {
		t.Fatal("other blocks changed")
	}

	// Re-patching with new credentials replaces the managed values.
	user2, pwd2 := TURNCredentials("s3cret", "hpb-live-janus", time.Unix(1910000000, 0))
	want.User, want.Pwd = user2, pwd2
	out2, err := PatchTURN(out, want)
	if err != nil {
		t.Fatal(err)
	}
	if InspectTURN(out2).Settings != want || strings.Count(out2, "turn_user") != 1 {
		t.Fatal("re-patch failed")
	}
}

func TestPatchTURNAddsMissingKeys(t *testing.T) {
	in := "nat: {\n\tnice_debug = false\n}\n"
	out, err := PatchTURN(in, TURNSettings{Server: "192.0.2.10", Port: 3478, Type: "udp", User: "1:x", Pwd: "p"})
	if err != nil {
		t.Fatal(err)
	}
	if !InspectTURN(out).Managed || !strings.HasSuffix(out, "# hpb-live\n}\n") {
		t.Fatalf("unexpected output:\n%s", out)
	}
}

func TestPatchTURNRefusesForeignConfig(t *testing.T) {
	foreign := strings.Replace(natSample, `#turn_server = "myturnserver.com"`, `turn_server = "other.example.com"`, 1)
	if _, err := PatchTURN(foreign, TURNSettings{Server: "turn.example.com", Port: 3478, Type: "udp"}); err == nil {
		t.Fatal("must not overwrite a foreign TURN server")
	}
	rest := strings.Replace(natSample, `#turn_rest_api =`, `turn_rest_api =`, 1)
	if _, err := PatchTURN(rest, TURNSettings{Server: "turn.example.com", Port: 3478, Type: "udp"}); err == nil {
		t.Fatal("must not touch a TURN REST API setup")
	}
}

func TestTURNSettingsValidate(t *testing.T) {
	bad := []TURNSettings{
		{Server: "", Port: 3478, Type: "udp"},
		{Server: "turn.example.com", Port: 0, Type: "udp"},
		{Server: "turn.example.com", Port: 3478, Type: "dtls"},
		{Server: "turns:turn.example.com", Port: 3478, Type: "udp"},
		{Server: "turn.example.com", Port: 3478, Type: "udp", User: `a"b`},
	}
	for _, b := range bad {
		if b.Validate() == nil {
			t.Errorf("expected error for %+v", b)
		}
	}
}

func TestTURNCredentials(t *testing.T) {
	// Reference: printf '%s' "1700000000:janus" | openssl dgst -sha1 -hmac secret -binary | base64
	user, pwd := TURNCredentials("secret", "janus", time.Unix(1700000000, 0))
	if user != "1700000000:janus" {
		t.Fatal(user)
	}
	if pwd != "LhrNkyv3L+qD1ntiJnDio+4H+Ro=" {
		t.Fatalf("unexpected password %s", pwd)
	}
	if !TURNCredentialsMatch("secret", user, pwd) || TURNCredentialsMatch("other", user, pwd) {
		t.Fatal("credential match broken")
	}
	if exp, ok := TURNExpiry(user); !ok || exp.Unix() != 1700000000 {
		t.Fatal("expiry parse failed")
	}
}
