package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestTareStdioServer(t *testing.T) {
	if os.Getenv("LAST9_TARE_STDIO") != "1" {
		t.Skip("set LAST9_TARE_STDIO=1 to serve the tool catalog over stdio for tare-mcp")
	}
	cfg := testToolRegistrationConfig()
	switch profile := os.Getenv("LAST9_TARE_PROFILE"); profile {
	case "":
	case "read-only":
		cfg.ToolFilter.ReadOnly = true
	case "code-mode", "code-mode-read-only":
		cfg.CodeMode = true
		cfg.ToolFilter.ReadOnly = profile == "code-mode-read-only"
	default:
		t.Fatalf("unknown tare profile %q", profile)
	}
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := serveStdio(t.Context(), server, &mcp.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}

// The README budget table is what contributors plan against, so it must state
// the limits CI enforces from tare.config.json.
func TestReadmeBudgetTableMatchesTareConfig(t *testing.T) {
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
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	rows := []struct{ catalog, writes, readOnly string }{
		{"Standard", "standard", "readOnly"},
		{"Code Mode", "codeMode", "codeModeReadOnly"},
	}
	for _, r := range rows {
		writes, ok := cfg.Profiles[r.writes]
		if !ok {
			t.Fatalf("tare.config.json has no %q profile", r.writes)
		}
		readOnly, ok := cfg.Profiles[r.readOnly]
		if !ok {
			t.Fatalf("tare.config.json has no %q profile", r.readOnly)
		}
		want := fmt.Sprintf("| %s | %s | %s |", r.catalog, thousands(writes.Budget), thousands(readOnly.Budget))
		if !strings.Contains(string(readme), want) {
			t.Errorf("README.md budget table lacks row %q", want)
		}
	}
}

func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
