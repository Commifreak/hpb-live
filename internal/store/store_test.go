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

func TestDailyPeaks(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, []string{"loss", "count"}, 48*time.Hour, 30*24*time.Hour, 365*24*time.Hour, DailyFromAverage("loss"))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().Add(-24 * time.Hour)
	base := time.Date(day.Year(), day.Month(), day.Day(), 10, 0, 0, 0, time.Local)
	for i := 0; i < 60*12; i++ { // one hour of 5 s samples from 10:00
		ts := base.Add(time.Duration(i*5) * time.Second)
		loss, count := 0.0, 1.0
		switch {
		case i == 12*20: // 10:20:00, one 5 s spike
			loss = 60
		case i >= 12*40 && i < 12*41: // 10:40, a whole minute at 3 %
			loss = 3
		}
		if i == 12*30+3 { // 10:30:15
			count = 7
		}
		if err := s.Insert(ts, map[string]float64{"loss": loss, "count": count}); err != nil {
			t.Fatal(err)
		}
	}
	// One sample after the hour so that the last minutes are aggregated.
	if err := s.Insert(base.Add(2*time.Hour), map[string]float64{"loss": 0, "count": 1}); err != nil {
		t.Fatal(err)
	}
	check := func(s *Store) {
		t.Helper()
		rows, err := s.Daily([]string{"loss", "count"}, 5)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("rows = %d", len(rows))
		}
		r := rows[0]
		if r.Day != base.Format("2006-01-02") {
			t.Fatalf("day = %s", r.Day)
		}
		// The 60 % spike is 5 s of the 10:20 minute: 5 %. The 10:40 minute is 3 % throughout.
		if v := r.Values["loss"]; v == nil || *v != 5 || r.At["loss"] != "10:20" {
			t.Fatalf("loss = %v at %q", v, r.At["loss"])
		}
		if v := r.Values["count"]; v == nil || *v != 7 || r.At["count"] != "10:30" {
			t.Fatalf("count = %v at %q", v, r.At["count"])
		}
		if len(r.Avg) != 1 || r.Avg[0] != "loss" {
			t.Fatalf("avg = %v", r.Avg)
		}
	}
	check(s)

	// An older database stored the highest sample and no time: reopening
	// recomputes the days the minute table still covers.
	if _, err := s.db.Exec(`UPDATE daily SET loss_max = 60, loss_at = NULL, count_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM meta WHERE key = 'daily_version'`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, []string{"loss", "count"}, 48*time.Hour, 30*24*time.Hour, 365*24*time.Hour, DailyFromAverage("loss"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check(s)
}
