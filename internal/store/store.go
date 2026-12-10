// Package store persists aggregated metrics in SQLite.
//
// Only numeric, aggregated values are stored (counts, rates, percentages).
// Client IP addresses, room tokens and session ids are never written.
//
// Tables:
//
//	raw     one row per poll (default every 5 s), kept RETENTION_RAW
//	minute  avg/max per minute, kept RETENTION_MINUTE
//	hour    avg/max per hour, kept RETENTION_HOUR
//	daily   peak per day and the minute it happened, kept forever
//
// A daily peak is the highest 5-second sample of the day, except for metrics
// opened with DailyFromAverage: for those it is the highest 1-minute average,
// so that a single short spike (e.g. packet loss while a client reconnects)
// does not stand for the whole day.
package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Store is the metrics database.
type Store struct {
	db   *sql.DB
	keys []string
	mu   sync.Mutex

	retRaw, retMinute, retHour time.Duration
	lastMinute, lastHour       int64

	dailyAvg map[string]bool
}

// Option configures a Store.
type Option func(*Store)

// DailyFromAverage makes the daily peak of keys the highest 1-minute average
// instead of the highest single sample.
func DailyFromAverage(keys ...string) Option {
	return func(s *Store) {
		for _, k := range keys {
			s.dailyAvg[k] = true
		}
	}
}

// Open opens (or creates) the database in dir.
func Open(dir string, keys []string, retRaw, retMinute, retHour time.Duration, opts ...Option) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	path := filepath.Join(dir, "hpb-live.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=temp_store(MEMORY)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, keys: keys, retRaw: retRaw, retMinute: retMinute, retHour: retHour, dailyAvg: map[string]bool{}}
	for _, o := range opts {
		o(s)
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS raw (ts INTEGER PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS minute (ts INTEGER PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS hour (ts INTEGER PRIMARY KEY)`,
		`CREATE TABLE IF NOT EXISTS daily (day TEXT PRIMARY KEY)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return err
		}
	}
	// Add a column for every metric that is not there yet (new versions may add metrics).
	want := map[string][]string{"raw": {}, "minute": {}, "hour": {}, "daily": {}}
	for _, k := range s.keys {
		want["raw"] = append(want["raw"], k)
		want["minute"] = append(want["minute"], k+"_avg", k+"_max")
		want["hour"] = append(want["hour"], k+"_avg", k+"_max")
		want["daily"] = append(want["daily"], k+"_max", k+"_at")
	}
	added := false
	for table, cols := range want {
		have, err := s.columns(table)
		if err != nil {
			return err
		}
		for _, c := range cols {
			if !have[c] {
				typ := "REAL"
				if strings.HasSuffix(c, "_at") {
					typ = "INTEGER"
				}
				if _, err := s.db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN "%s" %s`, table, c, typ)); err != nil {
					return err
				}
				if table == "daily" {
					added = true
				}
			}
		}
	}
	// The daily peak rules changed (1-minute averages for some metrics, the time
	// of the peak): recompute every day the minute table still covers. The
	// version is stored so that this runs once and not on every start.
	const dailyVersion = "2"
	var v string
	_ = s.db.QueryRow(`SELECT value FROM meta WHERE key = 'daily_version'`).Scan(&v)
	if added || v != dailyVersion {
		if err := s.recomputeDaily(); err != nil {
			return fmt.Errorf("recompute daily peaks: %w", err)
		}
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('daily_version', ?)`, dailyVersion); err != nil {
			return err
		}
	}
	return nil
}

// recomputeDaily rebuilds the daily peaks of every day in the minute table.
func (s *Store) recomputeDaily() error {
	var first, last sql.NullInt64
	if err := s.db.QueryRow(`SELECT MIN(ts), MAX(ts) FROM minute`).Scan(&first, &last); err != nil {
		return err
	}
	if !first.Valid {
		return nil
	}
	end := time.Unix(last.Int64, 0)
	for d := time.Unix(first.Int64, 0); ; d = d.AddDate(0, 0, 1) {
		day := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.Local)
		if day.After(end) {
			return nil
		}
		// Retention has already removed the first minutes of the oldest day:
		// recomputing it would replace its peak with that of the rest.
		if s.retMinute > 0 && day.Before(time.Now().Add(-s.retMinute)) {
			continue
		}
		if err := s.updateDay(day); err != nil {
			return err
		}
	}
}

func (s *Store) columns(table string) (map[string]bool, error) {
	rows, err := s.db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}

// Secret returns a persistent random value stored under name, creating it on
// first use. Used for the hash salt and the cookie signing key.
func (s *Store) Secret(name string, size int) ([]byte, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, name).Scan(&v)
	if err == nil {
		return hex.DecodeString(v)
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, name, hex.EncodeToString(b)); err != nil {
		return nil, err
	}
	return b, nil
}

func nullable(v float64) any {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return v
}

// Insert stores one sample and runs aggregation/retention when due.
func (s *Store) Insert(ts time.Time, values map[string]float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cols := make([]string, 0, len(s.keys)+1)
	ph := make([]string, 0, len(s.keys)+1)
	args := make([]any, 0, len(s.keys)+1)
	cols = append(cols, "ts")
	ph = append(ph, "?")
	args = append(args, ts.Unix())
	for _, k := range s.keys {
		v, ok := values[k]
		if !ok {
			v = math.NaN()
		}
		cols = append(cols, `"`+k+`"`)
		ph = append(ph, "?")
		args = append(args, nullable(v))
	}
	q := fmt.Sprintf(`INSERT OR REPLACE INTO raw (%s) VALUES (%s)`, strings.Join(cols, ","), strings.Join(ph, ","))
	if _, err := s.db.Exec(q, args...); err != nil {
		return err
	}
	return s.maintain(ts)
}

// maintain aggregates finished minutes/hours and applies retention.
func (s *Store) maintain(now time.Time) error {
	curMinute := now.Unix() / 60 * 60
	if curMinute != s.lastMinute {
		if err := s.aggregate("raw", "minute", 60, curMinute, false); err != nil {
			return fmt.Errorf("aggregate minute: %w", err)
		}
		if err := s.updateDaily(now); err != nil {
			return fmt.Errorf("daily: %w", err)
		}
		s.lastMinute = curMinute
	}
	curHour := now.Unix() / 3600 * 3600
	if curHour != s.lastHour {
		if err := s.aggregate("minute", "hour", 3600, curHour, true); err != nil {
			return fmt.Errorf("aggregate hour: %w", err)
		}
		cut := func(table string, d time.Duration) error {
			if d <= 0 {
				return nil
			}
			_, err := s.db.Exec(fmt.Sprintf(`DELETE FROM %s WHERE ts < ?`, table), now.Add(-d).Unix())
			return err
		}
		if err := cut("raw", s.retRaw); err != nil {
			return err
		}
		if err := cut("minute", s.retMinute); err != nil {
			return err
		}
		if err := cut("hour", s.retHour); err != nil {
			return err
		}
		s.lastHour = curHour
	}
	return nil
}

// aggregate fills `dst` buckets of `step` seconds from `src` for every bucket
// that ended before `until` and is not yet present.
func (s *Store) aggregate(src, dst string, step, until int64, fromAgg bool) error {
	var last sql.NullInt64
	if err := s.db.QueryRow(fmt.Sprintf(`SELECT MAX(ts) FROM %s`, dst)).Scan(&last); err != nil {
		return err
	}
	from := int64(0)
	if last.Valid {
		from = last.Int64 + step
	}
	sel := make([]string, 0, len(s.keys)*2)
	cols := make([]string, 0, len(s.keys)*2)
	for _, k := range s.keys {
		if fromAgg {
			sel = append(sel, fmt.Sprintf(`AVG("%s_avg")`, k), fmt.Sprintf(`MAX("%s_max")`, k))
		} else {
			sel = append(sel, fmt.Sprintf(`AVG("%s")`, k), fmt.Sprintf(`MAX("%s")`, k))
		}
		cols = append(cols, `"`+k+`_avg"`, `"`+k+`_max"`)
	}
	q := fmt.Sprintf(`INSERT OR REPLACE INTO %s (ts, %s)
		SELECT (ts / %d) * %d AS bucket, %s FROM %s
		WHERE ts >= ? AND ts < ? GROUP BY bucket`,
		dst, strings.Join(cols, ","), step, step, strings.Join(sel, ","), src)
	_, err := s.db.Exec(q, from, until)
	return err
}

// updateDaily recomputes today's (and yesterday's, around midnight) peaks
// from the minute table. Days are in the container's local time zone (TZ).
func (s *Store) updateDaily(now time.Time) error {
	for _, day := range []time.Time{now.AddDate(0, 0, -1), now} {
		if err := s.updateDay(time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, now.Location())); err != nil {
			return err
		}
	}
	return nil
}

// updateDay stores the peak of every metric on the day starting at start, and
// the minute it happened (the first one if the peak was reached repeatedly).
func (s *Store) updateDay(start time.Time) error {
	end := start.AddDate(0, 0, 1)
	sel := make([]string, 0, len(s.keys)*2)
	cols := make([]string, 0, len(s.keys)*2)
	for _, k := range s.keys {
		src := `"` + k + `_max"`
		if s.dailyAvg[k] {
			src = `"` + k + `_avg"`
		}
		sel = append(sel,
			fmt.Sprintf(`(SELECT MAX(%s) FROM minute WHERE ts >= ?1 AND ts < ?2)`, src),
			fmt.Sprintf(`(SELECT ts FROM minute WHERE ts >= ?1 AND ts < ?2 AND %[1]s IS NOT NULL ORDER BY %[1]s DESC, ts LIMIT 1)`, src))
		cols = append(cols, `"`+k+`_max"`, `"`+k+`_at"`)
	}
	q := fmt.Sprintf(`INSERT OR REPLACE INTO daily (day, %s)
		SELECT ?3, %s WHERE EXISTS (SELECT 1 FROM minute WHERE ts >= ?1 AND ts < ?2)`,
		strings.Join(cols, ","), strings.Join(sel, ","))
	_, err := s.db.Exec(q, start.Unix(), end.Unix(), start.Format("2006-01-02"))
	return err
}

// Series is a time series answer for the UI.
type Series struct {
	Step   int64                 `json:"step"`
	TS     []int64               `json:"ts"`
	Values map[string][]*float64 `json:"values"` // key -> avg values
	Max    map[string][]*float64 `json:"max"`    // key -> max values
}

// History returns up to ~maxPoints buckets covering [from, to) for keys.
// The source table is chosen by range length.
func (s *Store) History(keys []string, from, to time.Time, maxPoints int) (*Series, error) {
	valid := map[string]bool{}
	for _, k := range s.keys {
		valid[k] = true
	}
	var use []string
	for _, k := range keys {
		if valid[k] {
			use = append(use, k)
		}
	}
	if len(use) == 0 {
		return nil, fmt.Errorf("no valid keys")
	}
	span := to.Sub(from)
	table, base := "raw", int64(5)
	switch {
	case span > 32*24*time.Hour:
		table, base = "hour", 3600
	case span > 48*time.Hour:
		table, base = "minute", 60
	}
	step := int64(span.Seconds()) / int64(maxPoints)
	if step < base {
		step = base
	}
	step = (step + base - 1) / base * base

	sel := make([]string, 0, len(use)*2)
	for _, k := range use {
		if table == "raw" {
			sel = append(sel, fmt.Sprintf(`AVG("%s")`, k), fmt.Sprintf(`MAX("%s")`, k))
		} else {
			sel = append(sel, fmt.Sprintf(`AVG("%s_avg")`, k), fmt.Sprintf(`MAX("%s_max")`, k))
		}
	}
	q := fmt.Sprintf(`SELECT (ts / %d) * %d AS bucket, %s FROM %s WHERE ts >= ? AND ts < ? GROUP BY bucket ORDER BY bucket`,
		step, step, strings.Join(sel, ","), table)
	rows, err := s.db.Query(q, from.Unix(), to.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &Series{Step: step, TS: []int64{}, Values: map[string][]*float64{}, Max: map[string][]*float64{}}
	for _, k := range use {
		out.Values[k] = []*float64{}
		out.Max[k] = []*float64{}
	}
	dest := make([]any, 1+len(use)*2)
	var bucket int64
	dest[0] = &bucket
	vals := make([]sql.NullFloat64, len(use)*2)
	for i := range vals {
		dest[i+1] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out.TS = append(out.TS, bucket)
		for i, k := range use {
			out.Values[k] = append(out.Values[k], nf(vals[i*2]))
			out.Max[k] = append(out.Max[k], nf(vals[i*2+1]))
		}
	}
	return out, rows.Err()
}

func nf(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}

// DailyRow is one day of peak values.
type DailyRow struct {
	Day    string              `json:"day"`
	Values map[string]*float64 `json:"values"`
	At     map[string]string   `json:"at"`  // key -> time of the peak ("15:04", local time)
	Avg    []string            `json:"avg"` // keys whose peak is the highest 1-minute average
}

// Daily returns daily maxima for the most recent `days` days.
func (s *Store) Daily(keys []string, days int) ([]DailyRow, error) {
	valid := map[string]bool{}
	for _, k := range s.keys {
		valid[k] = true
	}
	var use []string
	for _, k := range keys {
		if valid[k] {
			use = append(use, k)
		}
	}
	if len(use) == 0 {
		return nil, fmt.Errorf("no valid keys")
	}
	sel := make([]string, 0, len(use)*2)
	var avg []string
	for _, k := range use {
		sel = append(sel, `"`+k+`_max"`, `"`+k+`_at"`)
		if s.dailyAvg[k] {
			avg = append(avg, k)
		}
	}
	if avg == nil {
		avg = []string{}
	}
	rows, err := s.db.Query(fmt.Sprintf(`SELECT day, %s FROM daily ORDER BY day DESC LIMIT ?`, strings.Join(sel, ",")), days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DailyRow{}
	vals := make([]sql.NullFloat64, len(use))
	ats := make([]sql.NullInt64, len(use))
	dest := make([]any, 1+2*len(use))
	var day string
	dest[0] = &day
	for i := range vals {
		dest[1+2*i] = &vals[i]
		dest[2+2*i] = &ats[i]
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		r := DailyRow{Day: day, Values: map[string]*float64{}, At: map[string]string{}, Avg: avg}
		for i, k := range use {
			r.Values[k] = nf(vals[i])
			if ats[i].Valid && vals[i].Valid {
				r.At[k] = time.Unix(ats[i].Int64, 0).Format("15:04")
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Stats returns row counts per table and the database file size.
func (s *Store) Stats() map[string]int64 {
	out := map[string]int64{}
	for _, t := range []string{"raw", "minute", "hour", "daily"} {
		var n int64
		_ = s.db.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM %s`, t)).Scan(&n)
		out[t] = n
	}
	var pages, size int64
	_ = s.db.QueryRow(`PRAGMA page_count`).Scan(&pages)
	_ = s.db.QueryRow(`PRAGMA page_size`).Scan(&size)
	out["bytes"] = pages * size
	return out
}
