package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/sessionsignals"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type deadlineSignalArgs struct{}

func testSignalCallerMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return next(auth.WithCallerIdentity(ctx, "test-caller"), method, req)
	}
}

func TestSessionSignalUsesRegisteredToolTrace(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := sessionsignals.NewTracker("test", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	cfg := testToolRegistrationConfig()
	server, err := buildServer(cfg, testSignalCallerMiddleware, tracker.Middleware)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(NewHTTPServer(server, cfg, nil).Handler())
	t.Cleanup(httpServer.Close)
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"signal-test","version":"1"}}}`
	status, sessionID, raw := postMCP(t, httpServer.URL+"/mcp", "", initialize)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize returned HTTP %d, session %q: %s", status, sessionID, raw)
	}

	call := func(arguments string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_current_time","arguments":` + arguments + `}}`
		req, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/mcp", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Session-Id", sessionID)
		req.Header.Set("traceparent", "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("call returned HTTP %d: %s", resp.StatusCode, raw)
		}
	}

	call(`{"unexpected":true}`)
	call(`{"timezone":"UTC"}`)

	select {
	case report := <-reports:
		if len(report.Signals) != 1 || report.Signals[0].Signal != sessionsignals.SignalRetryAfterValidation {
			t.Fatalf("signals = %+v, want validation retry", report.Signals)
		}
		if got := report.Signals[0].TraceIDs; len(got) != 1 || got[0] != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("trace_ids = %v, want registered tool trace ID", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for session signal")
	}
}

func TestSessionDeadlineSignalUsesRegisteredToolTrace(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := sessionsignals.NewTracker("test", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	server, err := newMCPServer("test", "test")
	if err != nil {
		t.Fatal(err)
	}
	handler := func(ctx context.Context, _ *mcp.CallToolRequest, _ deadlineSignalArgs) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
	tool := &mcp.Tool{Name: "get_deadline_signal_test", Annotations: readOnlyTool("Get Deadline Signal Test")}
	if err := registerTool(server, tool, withCallDeadline(10*time.Millisecond, true, handler), func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	server.Server.AddReceivingMiddleware(testSignalCallerMiddleware)
	server.Server.AddReceivingMiddleware(tracker.Middleware)
	cfg := testToolRegistrationConfig()
	httpServer := httptest.NewServer(NewHTTPServer(server, cfg, nil).Handler())
	t.Cleanup(httpServer.Close)

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"signal-test","version":"1"}}}`
	status, sessionID, raw := postMCP(t, httpServer.URL+"/mcp", "", initialize)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize returned HTTP %d, session %q: %s", status, sessionID, raw)
	}
	body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_deadline_signal_test","arguments":{}}}`
	req, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", sessionID)
	req.Header.Set("traceparent", "00-fedcba9876543210fedcba9876543210-0123456789abcdef-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("call returned HTTP %d", resp.StatusCode)
	}

	select {
	case report := <-reports:
		if len(report.Signals) != 1 || report.Signals[0].Signal != sessionsignals.SignalDeadlineExceeded {
			t.Fatalf("signals = %+v, want deadline", report.Signals)
		}
		if got := report.Signals[0].TraceIDs; len(got) != 1 || got[0] != "fedcba9876543210fedcba9876543210" {
			t.Fatalf("trace_ids = %v, want registered tool trace ID", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for session signal")
	}
}
