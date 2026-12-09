package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// Behind a proxy that maps /live/ to /, every redirect must stay below /live/.
func TestRedirectStaysRelative(t *testing.T) {
	for _, target := range []string{"login", "./"} {
		rec := httptest.NewRecorder()
		redirect(rec, target)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		loc := rec.Header().Get("Location")
		if loc != target {
			t.Fatalf("Location = %q, want %q", loc, target)
		}
		base, _ := url.Parse("https://cloud.example.com/live/")
		ref, _ := url.Parse(loc)
		if got := base.ResolveReference(ref).Path; got[:6] != "/live/" {
			t.Fatalf("%s resolves to %s, outside /live/", target, got)
		}
	}
}
