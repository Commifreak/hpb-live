package store

import (
	"math"
	"testing"
	"time"
)

func TestInsertAggregateHistory(t *testing.T) {
	s, err := Open(t.TempDir(), []string{"a", "b"}, 48*time.Hour, 30*24*time.Hour, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Now().Add(-3 * time.Hour).Truncate(time.Hour)
	for i := 0; i < 3*720; i++ { // 3 hours of 5 s samples
		ts := base.Add(time.Duration(i*5) * time.Second)
		if err := s.Insert(ts, map[string]float64{"a": float64(i % 10), "b": math.NaN()}); err != nil {
			t.Fatal(err)
		}
	}
	st := s.Stats()
	if st["minute"] < 170 || st["hour"] < 2 || st["daily"] < 1 {
		t.Fatalf("aggregation incomplete: %v", st)
	}
	h, err := s.History([]string{"a", "b", "nope"}, base, base.Add(3*time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.TS) == 0 || len(h.Values["a"]) != len(h.TS) {
		t.Fatalf("history: %d ts", len(h.TS))
	}
	if h.Values["b"][0] != nil {
		t.Fatal("NaN should be stored as NULL")
	}
	if mx := h.Max["a"][len(h.TS)/2]; mx == nil || *mx != 9 { // full bucket in the middle
		t.Fatalf("max = %v", mx)
	}
	salt1, _ := s.Secret("salt", 16)
	salt2, _ := s.Secret("salt", 16)
	if string(salt1) != string(salt2) || len(salt1) != 16 {
		t.Fatal("secret not persistent")
	}
	if _, err := s.Daily([]string{"a"}, 10); err != nil {
		t.Fatal(err)
	}
}
