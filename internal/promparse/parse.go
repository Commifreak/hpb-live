// Package promparse is a minimal parser for the Prometheus text exposition
// format. It supports everything the signaling server emits (gauges,
// counters, histograms, escaped label values) without pulling in the
// Prometheus client libraries.
package promparse

import (
	"bufio"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Sample is a single metric line.
type Sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// Families maps metric names to their samples.
type Families map[string][]Sample

// Parse parses Prometheus text format. Malformed lines are skipped.
func Parse(text string) Families {
	out := Families{}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		s, ok := parseLine(line)
		if !ok {
			continue
		}
		out[s.Name] = append(out[s.Name], s)
	}
	return out
}

func parseLine(line string) (Sample, bool) {
	s := Sample{Labels: map[string]string{}}
	i := strings.IndexAny(line, "{ \t")
	if i < 0 {
		return s, false
	}
	s.Name = line[:i]
	rest := line[i:]
	if rest[0] == '{' {
		end, ok := parseLabels(rest, s.Labels)
		if !ok {
			return s, false
		}
		rest = rest[end:]
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return s, false
	}
	v, err := parseFloat(fields[0])
	if err != nil {
		return s, false
	}
	s.Value = v
	return s, true
}

// parseLabels parses `{a="b",c="d"}` and returns the index after the closing brace.
func parseLabels(s string, into map[string]string) (int, bool) {
	i := 1
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == ',') {
			i++
		}
		if i < len(s) && s[i] == '}' {
			return i + 1, true
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq < 0 {
			return 0, false
		}
		name := strings.TrimSpace(s[i : i+eq])
		i += eq + 1
		if i >= len(s) || s[i] != '"' {
			return 0, false
		}
		i++
		var b strings.Builder
		for i < len(s) && s[i] != '"' {
			if s[i] == '\\' && i+1 < len(s) {
				i++
				switch s[i] {
				case 'n':
					b.WriteByte('\n')
				default:
					b.WriteByte(s[i])
				}
			} else {
				b.WriteByte(s[i])
			}
			i++
		}
		if i >= len(s) {
			return 0, false
		}
		i++ // closing quote
		into[name] = b.String()
	}
	return 0, false
}

func parseFloat(s string) (float64, error) {
	switch s {
	case "+Inf", "Inf":
		return math.Inf(1), nil
	case "-Inf":
		return math.Inf(-1), nil
	case "NaN":
		return math.NaN(), nil
	}
	return strconv.ParseFloat(s, 64)
}

// Sum returns the sum of all samples of a metric whose labels match filter
// (nil filter matches all).
func (f Families) Sum(name string, filter map[string]string) float64 {
	var total float64
	for _, s := range f[name] {
		if matches(s.Labels, filter) && !math.IsNaN(s.Value) {
			total += s.Value
		}
	}
	return total
}

// Has reports whether a metric is present at all.
func (f Families) Has(name string) bool { return len(f[name]) > 0 }

// ByLabel sums a metric grouped by the value of one label.
func (f Families) ByLabel(name, label string) map[string]float64 {
	out := map[string]float64{}
	for _, s := range f[name] {
		if math.IsNaN(s.Value) {
			continue
		}
		out[s.Labels[label]] += s.Value
	}
	return out
}

func matches(labels, filter map[string]string) bool {
	for k, v := range filter {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// Bucket is one cumulative histogram bucket.
type Bucket struct {
	Le    float64
	Count float64
}

// Histogram returns the summed cumulative buckets, sum and count of a
// histogram (all label sets combined).
func (f Families) Histogram(name string) (buckets []Bucket, sum, count float64) {
	byLe := map[float64]float64{}
	for _, s := range f[name+"_bucket"] {
		le, err := parseFloat(s.Labels["le"])
		if err != nil {
			continue
		}
		byLe[le] += s.Value
	}
	for le, c := range byLe {
		buckets = append(buckets, Bucket{Le: le, Count: c})
	}
	sort.Slice(buckets, func(i, j int) bool { return buckets[i].Le < buckets[j].Le })
	return buckets, f.Sum(name+"_sum", nil), f.Sum(name+"_count", nil)
}

// Quantile estimates a quantile from (delta) cumulative buckets with linear
// interpolation, like PromQL's histogram_quantile.
func Quantile(q float64, buckets []Bucket) float64 {
	if len(buckets) == 0 {
		return math.NaN()
	}
	total := buckets[len(buckets)-1].Count
	if total <= 0 {
		return math.NaN()
	}
	rank := q * total
	prevLe, prevCount := 0.0, 0.0
	for _, b := range buckets {
		if b.Count >= rank {
			if math.IsInf(b.Le, 1) {
				return prevLe
			}
			if b.Count == prevCount {
				return b.Le
			}
			return prevLe + (b.Le-prevLe)*(rank-prevCount)/(b.Count-prevCount)
		}
		prevLe, prevCount = b.Le, b.Count
	}
	return prevLe
}

// DeltaBuckets subtracts two cumulative bucket sets (cur - prev). Buckets
// are matched by upper bound; counter resets yield cur unchanged.
func DeltaBuckets(cur, prev []Bucket) []Bucket {
	pm := map[float64]float64{}
	for _, b := range prev {
		pm[b.Le] = b.Count
	}
	out := make([]Bucket, len(cur))
	reset := false
	for i, b := range cur {
		d := b.Count - pm[b.Le]
		if d < 0 {
			reset = true
		}
		out[i] = Bucket{Le: b.Le, Count: d}
	}
	if reset {
		return cur
	}
	return out
}
