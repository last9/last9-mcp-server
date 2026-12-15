package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/sessionsignals"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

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

func TestSessionSignalsIgnoreToolsOutsideRegisteredSurface(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := sessionsignals.NewTracker("test", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	logs, err := toolsets.Parse("logs")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testToolRegistrationConfig()
	cfg.ToolFilter.Tools = logs
	server, err := buildServerWithSignalTracker(cfg, tracker, testSignalCallerMiddleware)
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

	call := func(name, arguments, traceID string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + name + `","arguments":` + arguments + `}}`
		req, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/mcp", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Session-Id", sessionID)
		req.Header.Set("traceparent", "00-"+traceID+"-0123456789abcdef-01")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s returned HTTP %d", name, resp.StatusCode)
		}
	}

	ctx := auth.WithCallerIdentity(utils.WithClientSession(context.Background(), sessionID), "test-caller")
	for _, name := range []string{"get_traces", "get_not_a_tool"} {
		for range 3 {
			call(name, `{}`, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
		}
		if receipt := tracker.Receipt(ctx, name); receipt != nil {
			t.Fatalf("Receipt(%q) = %+v, want nil", name, receipt)
		}
	}
	select {
	case report := <-reports:
		t.Fatalf("unregistered tool produced report: %+v", report.Signals)
	case <-time.After(100 * time.Millisecond):
	}

	call("get_current_time", `{"unexpected":true}`, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	call("get_current_time", `{"timezone":"UTC"}`, "cccccccccccccccccccccccccccccccc")
	select {
	case report := <-reports:
		if len(report.Signals) != 1 || report.Signals[0].Signal != sessionsignals.SignalRetryAfterValidation {
			t.Fatalf("signals = %+v, want validation retry", report.Signals)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for enabled tool signal")
	}
	if receipt := tracker.Receipt(ctx, "get_current_time"); receipt == nil || receipt.TraceID != "cccccccccccccccccccccccccccccccc" {
		t.Fatalf("Receipt(get_current_time) = %+v, want enabled tool receipt", receipt)
	}
}

func TestSessionSignalsReportChangedEmptyTypedToolResults(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(upstream.Close)
	reports := make(chan apisignals.Input, 1)
	tracker := sessionsignals.NewTracker("test", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	cfg := writeToolTestConfig(upstream.URL)
	server, err := buildServerWithSignalTracker(cfg, tracker, testSignalCallerMiddleware)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(NewHTTPServer(server, cfg, nil).Handler())
	t.Cleanup(httpServer.Close)

	initialize := func() string {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"signal-test","version":"1"}}}`
		status, sessionID, raw := postMCP(t, httpServer.URL+"/mcp", "", body)
		if status != http.StatusOK || sessionID == "" {
			t.Fatalf("initialize returned HTTP %d, session %q: %s", status, sessionID, raw)
		}
		return sessionID
	}
	call := func(sessionID, service string) {
		t.Helper()
		arguments, err := json.Marshal(map[string]any{
			"end_time_iso":     "2026-01-01T00:30:00Z",
			"lookback_minutes": 15,
			"service_name":     service,
		})
		if err != nil {
			t.Fatal(err)
		}
		body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_exceptions","arguments":` + string(arguments) + `}}`
		status, _, raw := postMCP(t, httpServer.URL+"/mcp", sessionID, body)
		if status != http.StatusOK {
			t.Fatalf("get_exceptions returned HTTP %d: %s", status, raw)
		}
	}

	identicalSession := initialize()
	for range 3 {
		call(identicalSession, "checkout")
	}
	select {
	case report := <-reports:
		t.Fatalf("identical empty calls produced report: %+v", report.Signals)
	case <-time.After(100 * time.Millisecond):
	}

	changedSession := initialize()
	for _, service := range []string{"checkout", "payments", "catalog"} {
		call(changedSession, service)
	}
	select {
	case report := <-reports:
		if len(report.Signals) != 1 {
			t.Fatalf("signals = %+v, want one repeated empty result", report.Signals)
		}
		signal := report.Signals[0]
		if signal.Signal != sessionsignals.SignalRepeatedEmptyResult || signal.ToolName != "get_exceptions" || signal.Count != 3 {
			t.Fatalf("signal = %+v, want get_exceptions repeated_empty_result at count 3", signal)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for repeated empty result signal")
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
	server.Server.AddReceivingMiddleware(testSignalCallerMiddleware, tracker.Middleware)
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

// The flag is the HTTP opt-out: when it is off the served stack must never
// post session signals, even for calls that would signal when it is on.
func TestSessionSignalsReportOnlyWhenFlagEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "off", true: "on"}[enabled], func(t *testing.T) {
			signalPosts := make(chan struct{}, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/mcp_session_signals") {
					signalPosts <- struct{}{}
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"accepted":1}`))
					return
				}
				_, _ = w.Write([]byte("[]"))
			}))
			t.Cleanup(upstream.Close)
			cfg := writeToolTestConfig(upstream.URL)
			cfg.HTTPMode = true
			cfg.ReportToolSignals = enabled
			server, err := toolsetServerBuilder(cfg)(nil)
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
			token := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL})
			for _, arguments := range []string{`{"unexpected":true}`, `{"timezone":"UTC"}`} {
				body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_current_time","arguments":` + arguments + `}}`
				req, _ := http.NewRequest(http.MethodPost, httpServer.URL+"/mcp", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				req.Header.Set("Mcp-Session-Id", sessionID)
				req.Header.Set("Authorization", "Bearer "+token)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), "user_token") {
					t.Fatalf("call returned HTTP %d: %s", resp.StatusCode, raw)
				}
			}
			wait := 100 * time.Millisecond
			if enabled {
				wait = 5 * time.Second
			}
			select {
			case <-signalPosts:
				if !enabled {
					t.Fatal("signals posted with ReportToolSignals off")
				}
			case <-time.After(wait):
				if enabled {
					t.Fatal("timed out waiting for signals with ReportToolSignals on")
				}
			}
		})
	}
}
