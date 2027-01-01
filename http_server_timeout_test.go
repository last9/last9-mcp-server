package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestHTTPServerWriteTimeoutOutlivesToolCallTimeout(t *testing.T) {
	srv := newHTTPServer(":0", http.NewServeMux())
	if srv.WriteTimeout != constants.HTTPWriteTimeout {
		t.Fatalf("WriteTimeout = %s, want %s", srv.WriteTimeout, constants.HTTPWriteTimeout)
	}
	if srv.WriteTimeout <= constants.ToolCallTimeout {
		t.Fatalf("WriteTimeout = %s must exceed ToolCallTimeout = %s", srv.WriteTimeout, constants.ToolCallTimeout)
	}
}

func TestHTTPServerDeliversCallDeadlineResultBeforeWriteTimeout(t *testing.T) {
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	gate.callTimeout = 150 * time.Millisecond
	if err := registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "stalling_test_tool",
		Annotations: readOnlyTool("Stalling Test Tool"),
		Description: "Synthetic test tool that blocks until context cancellation.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}); err != nil {
		t.Fatalf("register tool: %v", err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatalf("register admitted: %v", err)
	}

	httpSrv := NewHTTPServer(server, models.Config{}, nil)
	ts := httptest.NewUnstartedServer(httpSrv.Handler())
	ts.Config.ReadTimeout = constants.DefaultHTTPTimeout
	ts.Config.WriteTimeout = 600 * time.Millisecond
	ts.Start()
	t.Cleanup(ts.Close)

	reqBody := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"stalling_test_tool","arguments":{}}}`
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(reqBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")

	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP POST failed (WriteTimeout likely cut off response): %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read response body: %v", err)
	}
	got := buf.String()
	for _, want := range []string{"Stopped at the", "tool-call deadline"} {
		if !strings.Contains(got, want) {
			t.Fatalf("response %q missing %q", got, want)
		}
	}
}
