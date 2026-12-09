package config

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestOptionsDocumented keeps docker-compose.example.yml and the README
// configuration table in step with the environment variables read here.
func TestOptionsDocumented(t *testing.T) {
	src, err := os.ReadFile("config.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:env[A-Za-z]*|os\.Getenv)\("([A-Z][A-Z0-9_]*)"`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		seen[m[1]] = true
	}
	if len(seen) < 10 {
		t.Fatalf("found only %d options in config.go; did the helper names change?", len(seen))
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	compose, err := os.ReadFile("../../docker-compose.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if !regexp.MustCompile(`(?m)^\s*#?\s*- ` + n + `=`).Match(compose) {
			t.Errorf("%s is missing in docker-compose.example.yml (add it, commented out with its default)", n)
		}
		if !strings.Contains(string(readme), "| `"+n+"` |") {
			t.Errorf("%s is missing in the README configuration table", n)
		}
	}
}
