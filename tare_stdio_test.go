package main

import (
	"os"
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
