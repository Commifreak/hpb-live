package collector

import (
	"strings"
	"testing"
)

func TestIDHint(t *testing.T) {
	// AIO talk runs as 1000:122; hpb-live started with user: "1000:1000".
	if h := idHint(1000, 122, 1000, 1000); !strings.Contains(h, `user: "1000:122"`) || !strings.Contains(h, "hpb-live as 1000:1000") {
		t.Errorf("mismatch hint: %s", h)
	}
	if h := idHint(1000, 122, 1000, 122); !strings.Contains(h, "already runs as 1000:122") {
		t.Errorf("match hint: %s", h)
	}
	if h := idHint(-1, -1, 1000, 1000); !strings.Contains(h, "docker exec") {
		t.Errorf("unknown hint: %s", h)
	}
}
