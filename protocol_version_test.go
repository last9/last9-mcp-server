package main

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const protocolTestHelperEnv = "LAST9_PROTOCOL_TEST_HELPER"

func TestProtocolVersionsThroughProductionServers(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		for _, transport := range []string{"stdio", "http"} {
			t.Run(transport+"/"+version, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()

				var clientTransport mcp.Transport
				if transport == "stdio" {
					cmd := exec.Command(os.Args[0], "-test.run=^TestProtocolVersionServerHelper$")
					cmd.Env = append(os.Environ(), protocolTestHelperEnv+"=1")
					clientTransport = &mcp.CommandTransport{Command: cmd}
				} else {
					ts, _ := newToolsetHTTPServer(t, "logs")
					clientTransport = &mcp.StreamableClientTransport{Endpoint: ts.URL}
				}

				session, err := mcp.NewClient(&mcp.Implementation{Name: "protocol-test", Version: "1"}, nil).
					Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: version})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = session.Close() })
				got := session.InitializeResult()
				if got.ProtocolVersion != version {
					t.Errorf("negotiated protocol = %q, want %q", got.ProtocolVersion, version)
				}
				if !strings.Contains(got.Instructions, "`get_logs`") || strings.Contains(got.Instructions, "`get_traces`") {
					t.Errorf("discover/initialize instructions do not match logs toolset:\n%s", got.Instructions)
				}
			})
		}
	}
}

func TestProtocolVersionServerHelper(t *testing.T) {
	if os.Getenv(protocolTestHelperEnv) != "1" {
		return
	}
	allowed, err := toolsets.Parse("logs")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testToolRegistrationConfig()
	cfg.ToolFilter.Tools = allowed
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := serveStdio(context.Background(), server, &mcp.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}
