package janus

import (
	"os"
	"strings"
	"testing"
)

func TestPatchShippedConfig(t *testing.T) {
	// The repository's deploy file is already patched; un-patch it to get the
	// stock sample as shipped in the AIO image (ws_ip already set).
	b, err := os.ReadFile("../../deploy/janus.transport.websockets.jcfg")
	if err != nil {
		t.Fatal(err)
	}
	stock := string(b)
	stock = strings.Replace(stock, "\tadmin_ws = true", "\tadmin_ws = false", 1)
	stock = reAdminWSIP.ReplaceAllString(stock, "\t#admin_ws_ip = \"192.168.0.1\"\t\t# Whether we should bind this server to a specific IP address only")
	stock = reAdminWSACL.ReplaceAllString(stock, "\t#admin_ws_acl = \"127.,192.168.0.\"\t# Only allow requests coming from this comma separated list of addresses")
	if InspectConfig(stock) != ConfigAdminDisabled {
		t.Fatal("stock config should have the admin api disabled")
	}

	patched, err := PatchConfig(stock)
	if err != nil {
		t.Fatal(err)
	}
	if InspectConfig(patched) != ConfigAdminLocal {
		t.Fatal("patched config not detected")
	}
	if !strings.Contains(patched, `ws_ip = "127.0.0.1"`) {
		t.Fatal("ws_ip lost")
	}
	if !strings.Contains(patched, "admin_wss = false") {
		t.Fatal("secure admin websockets must stay disabled")
	}
	// Only the marker line is added; line count otherwise unchanged.
	if strings.Count(patched, "\n") != strings.Count(stock, "\n")+1 {
		t.Fatalf("unexpected line count change: %d vs %d", strings.Count(patched, "\n"), strings.Count(stock, "\n"))
	}
	// Idempotent
	again, err := PatchConfig(patched)
	if err != nil || again != patched {
		t.Fatal("patch is not idempotent")
	}
}

func TestPatchRefusesForeignBinding(t *testing.T) {
	cfg := "admin: {\n\tadmin_ws = true\n\tadmin_ws_ip = \"0.0.0.0\"\n}\n"
	if InspectConfig(cfg) != ConfigAdminOther {
		t.Fatal("foreign binding not detected")
	}
	if _, err := PatchConfig(cfg); err == nil {
		t.Fatal("must not touch a foreign admin binding")
	}
}

func TestPatchMinimalConfig(t *testing.T) {
	cfg := "admin: {\n\tadmin_ws = false\n}\n"
	out, err := PatchConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if InspectConfig(out) != ConfigAdminLocal || !strings.Contains(out, `admin_ws_acl = "127."`) {
		t.Fatalf("minimal patch failed:\n%s", out)
	}
}
