package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestCallerIdentityHeadersReachToolCallSpans(t *testing.T) {
	identity := map[string]string{
		"User-Agent":         "Last9 AI",
		"X-Last9-Source":     "Last9 AI",
		"X-Last9-User":       "user-123",
		"X-Last9-Token-Kind": "oauth",
		"X-Last9-User-Email": "person@example.com",
	}
	identityAttrs := []string{"mcp.source", "user.id", "token.kind", "user_agent.original"}
	invalidIdentity := map[string]string{
		"User-Agent":         "agent-\xff",
		"X-Last9-Source":     "source-\xff",
		"X-Last9-User":       "user-\xff",
		"X-Last9-Token-Kind": "kind-\xff",
	}

	for _, tc := range []struct {
		name     string
		headers  map[string]string
		toolsets string
		want     map[string]string
	}{
		{"startup toolsets", identity, "", map[string]string{
			"mcp.source": "Last9 AI", "user.id": "user-123", "token.kind": "oauth",
			"user_agent.original": "Last9 AI", "mcp.client.name": "Last9 AI",
		}},
		{"narrowed toolsets", identity, "logs", map[string]string{
			"mcp.source": "Last9 AI", "user.id": "user-123", "token.kind": "oauth",
			"user_agent.original": "Last9 AI", "mcp.client.name": "Last9 AI",
		}},
		{"invalid UTF-8", invalidIdentity, "", map[string]string{
			"mcp.source": "source-�", "user.id": "user-�", "token.kind": "kind-�",
			"user_agent.original": "agent-�", "mcp.client.name": "agent-�",
		}},
		{"no identity headers", map[string]string{"User-Agent": ""}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if tc.toolsets != "" {
				req.Header.Set("X-Last9-Toolsets", tc.toolsets)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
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

			var attrs map[string]string
			spans := 0
			for _, span := range exporter.GetSpans() {
				if span.Name != "mcp tools/call get_current_time" {
					continue
				}
				spans++
				attrs = map[string]string{}
				for _, a := range span.Attributes {
					key, val := string(a.Key), a.Value.Emit()
					attrs[key] = val
					if strings.Contains(strings.ToLower(key), "email") || val == "person@example.com" {
						t.Errorf("email leaked on span: %s=%s", key, val)
					}
				}
			}
			if spans != 1 {
				t.Fatalf("got %d tool-call spans, want 1", spans)
			}
			for k, want := range tc.want {
				if attrs[k] != want {
					t.Errorf("%s = %q, want %q", k, attrs[k], want)
				}
			}
			if tc.want == nil {
				for _, k := range identityAttrs {
					if v, ok := attrs[k]; ok {
						t.Errorf("%s = %q present without identity headers", k, v)
					}
				}
			}
		})
	}
}

func TestCallerIdentityHeadersDoNotBreakOTLPExport(t *testing.T) {
	var exports atomic.Int32
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exports.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)

	exporter, err := otlptracehttp.New(context.Background(),
		otlptracehttp.WithEndpointURL(collector.URL),
	)
	if err != nil {
		t.Fatal(err)
	}
	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter))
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
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header["X-Last9-User"] = []string{"user-\xff"}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	_, healthy := otel.Tracer("caller-identity-test").Start(context.Background(), "healthy")
	healthy.End()
	if err := provider.ForceFlush(context.Background()); err != nil {
		t.Fatalf("export spans: %v", err)
	}
	if exports.Load() == 0 {
		t.Fatal("collector received no trace batch")
	}
}
