package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Merging main can bring back main's badge while tare.config.json keeps this
// branch's budget; CI then regenerates a different badge and fails. Catch the
// budget half offline, since only tare-mcp can recount the token total.
func TestTareBadgeMatchesConfigBudget(t *testing.T) {
	raw, err := os.ReadFile(".github/tare/tare.config.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Profiles map[string]struct {
			Budget int `json:"budget"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	want := cfg.Profiles["standard"].Budget

	svg, err := os.ReadFile(".github/tare/budget.svg")
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(`([\d,]+) / ([\d,]+) tokens`).FindAllStringSubmatch(string(svg), -1)
	if len(matches) == 0 {
		t.Fatal("budget.svg has no \"<total> / <budget> tokens\" text")
	}
	for _, m := range matches {
		total, budget := badgeNumber(t, m[1]), badgeNumber(t, m[2])
		if budget != want || total > budget {
			t.Fatalf("budget.svg says %q, but the standard budget is %d; run make tare-badge and commit .github/tare/budget.svg", m[0], want)
		}
	}
}

func badgeNumber(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.ReplaceAll(s, ",", ""))
	if err != nil {
		t.Fatalf("badge number %q: %v", s, err)
	}
	return n
}
