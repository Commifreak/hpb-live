package procfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProcessUIDGID(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "43")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := "43 (janus) S 1 43 43 0 -1 4194560 100 0 0 0 7 3 0 0 20 0 11 0 1234 0 0"
	status := "Name:\tjanus\nUid:\t1000\t1000\t1000\t1000\nGid:\t122\t122\t122\t122\nThreads:\t11\nVmRSS:\t   13780 kB\n"
	for name, body := range map[string]string{"stat": stat, "status": status} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := New(root).Process(43)
	if err != nil {
		t.Fatal(err)
	}
	if p.UID != 1000 || p.GID != 122 || p.Threads != 11 {
		t.Fatalf("got uid %d gid %d threads %d", p.UID, p.GID, p.Threads)
	}
}

func TestFirstInt(t *testing.T) {
	for in, want := range map[string]int{"\t1000\t1000\t1000\t1000": 1000, "": -1, " x": -1} {
		if got := firstInt(in); got != want {
			t.Errorf("firstInt(%q) = %d, want %d", in, got, want)
		}
	}
}
