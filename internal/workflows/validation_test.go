package workflows

import (
	"context"
	"errors"
	"strings"
	"testing"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRequiredArgumentsRejectedBeforeWorkflowHandler(t *testing.T) {
	server, err := last9mcp.NewServerWithOptions("test", "1", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	Register(server)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	for _, tc := range []struct{ prompt, argument string }{
		{"diagnose-error-rate", "service"},
		{"analyze-slow-queries", "time"},
		{"on-call-runbook", "symptom"},
		{"author-alert", "goal"},
		{"frontend-performance-investigation", "app"},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			_, err := session.GetPrompt(context.Background(), &mcp.GetPromptParams{Name: tc.prompt})
			var wireErr *jsonrpc.Error
			if !errors.As(err, &wireErr) || wireErr.Code != jsonrpc.CodeInvalidParams || !strings.Contains(wireErr.Message, tc.argument) {
				t.Fatalf("missing %s error = %v, want JSON-RPC %d naming argument", tc.argument, err, jsonrpc.CodeInvalidParams)
			}
		})
	}
}
