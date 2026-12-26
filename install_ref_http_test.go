package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/utils"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestRequestInstallRefPrefersQueryThenHeader(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/mcp?ref=gemini-ext", nil)
	req.Header.Set(utils.InstallRefHeader, "docker")
	if got := requestInstallRef(req); got != "gemini-ext" {
		t.Fatalf("query ref = %q, want gemini-ext", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set(utils.InstallRefHeader, "docker")
	if got := requestInstallRef(req); got != "docker" {
		t.Fatalf("header ref = %q, want docker", got)
	}

	req = httptest.NewRequest(http.MethodPost, "/mcp?ref=bad/ref", nil)
	if got := requestInstallRef(req); got != "" {
		t.Fatalf("invalid query ref = %q, want empty", got)
	}
}

func TestInstallRefQueryReachesToolCallSpans(t *testing.T) {
	assertInstallRefSpan(t, installRefSpanCase{
		path: "/mcp?ref=cursor-marketplace",
		want: "cursor-marketplace",
	})
}

func TestInstallRefPathAliasReachesToolCallSpans(t *testing.T) {
	assertInstallRefSpan(t, installRefSpanCase{
		path: "/mcp/r/gemini-ext",
		want: "gemini-ext",
	})
}

func TestInstallRefRootPathAliasReachesToolCallSpans(t *testing.T) {
	assertInstallRefSpan(t, installRefSpanCase{
		path: "/r/gemini-ext",
		want: "gemini-ext",
	})
}

func TestInstallRefHeaderReachesToolCallSpans(t *testing.T) {
	assertInstallRefSpan(t, installRefSpanCase{
		path:      "/mcp",
		headerRef: "docker",
		want:      "docker",
	})
}

func TestInstallRefPersistsAcrossSessionWithoutQuery(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	cfg := testToolRegistrationConfig()
	cfg.HTTPMode = true
	cfg.UserTokenFallback = true
	ts, _ := newToolsetHTTPServerFor(t, cfg, "all")

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"ref-client","version":"1"}}}`
	initReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp?ref=launch-x", bytes.NewBufferString(initBody))
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("Accept", "application/json, text/event-stream")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(initResp.Body)
	initResp.Body.Close()
	sessionID := initResp.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatal("initialize returned no Mcp-Session-Id")
	}

	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_current_time","arguments":{}}}`
	callReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(callBody))
	callReq.Header.Set("Content-Type", "application/json")
	callReq.Header.Set("Accept", "application/json, text/event-stream")
	callReq.Header.Set("Mcp-Session-Id", sessionID)
	callResp, err := http.DefaultClient.Do(callReq)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(callResp.Body)
	callResp.Body.Close()
	if callResp.StatusCode != http.StatusOK || strings.Contains(string(raw), `"isError":true`) {
		t.Fatalf("tools/call failed: HTTP %d %s", callResp.StatusCode, raw)
	}

	got := toolCallInstallRef(t, exporter)
	if got != "launch-x" {
		t.Fatalf("mcp.install.ref = %q, want launch-x", got)
	}
}

func TestInstallRefPathRejectsInvalidSurface(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.HTTPMode = true
	cfg.UserTokenFallback = true
	ts, _ := newToolsetHTTPServerFor(t, cfg, "all")
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_current_time","arguments":{}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp/r/bad%2Fref", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
}

type installRefSpanCase struct {
	path, headerRef, want string
}

func assertInstallRefSpan(t *testing.T, tc installRefSpanCase) {
	t.Helper()
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	cfg := testToolRegistrationConfig()
	cfg.HTTPMode = true
	cfg.UserTokenFallback = true
	ts, _ := newToolsetHTTPServerFor(t, cfg, "all")
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_current_time","arguments":{}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+tc.path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if tc.headerRef != "" {
		req.Header.Set(utils.InstallRefHeader, tc.headerRef)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(string(raw), `"isError":true`) || strings.Contains(string(raw), `"error"`) {
		t.Fatalf("call failed: HTTP %d %s", resp.StatusCode, raw)
	}
	got := toolCallInstallRef(t, exporter)
	if got != tc.want {
		t.Fatalf("mcp.install.ref = %q, want %q", got, tc.want)
	}
}

func toolCallInstallRef(t *testing.T, exporter *tracetest.InMemoryExporter) string {
	t.Helper()
	spans := 0
	got := ""
	for _, span := range exporter.GetSpans() {
		if span.Name != "tools/call get_current_time" {
			continue
		}
		spans++
		for _, a := range span.Attributes {
			if string(a.Key) == "mcp.install.ref" {
				got = a.Value.Emit()
			}
			key, val := string(a.Key), a.Value.Emit()
			if strings.Contains(strings.ToLower(key), "email") || strings.Contains(strings.ToLower(val), "@") {
				t.Errorf("sensitive value on span: %s=%s", key, val)
			}
		}
	}
	if spans != 1 {
		t.Fatalf("got %d tool-call spans, want 1", spans)
	}
	return got
}
