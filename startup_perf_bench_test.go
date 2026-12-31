package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/workflows"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func silenceBenchLogs(b *testing.B) {
	b.Helper()
	prevLog := log.Writer()
	prevSlog := slog.Default()
	log.SetOutput(io.Discard)
	slog.SetDefault(slog.New(slog.DiscardHandler))
	b.Cleanup(func() {
		log.SetOutput(prevLog)
		slog.SetDefault(prevSlog)
	})
}

func BenchmarkBuildServer(b *testing.B) {
	silenceBenchLogs(b)
	cfg := testToolRegistrationConfig()
	b.ReportAllocs()
	for b.Loop() {
		srv, err := buildServer(cfg)
		if err != nil {
			b.Fatal(err)
		}
		_ = srv.Shutdown(context.Background())
	}
}

func BenchmarkTransportInstructions(b *testing.B) {
	silenceBenchLogs(b)
	srv, err := newMCPServer("bench", Version)
	if err != nil {
		b.Fatal(err)
	}
	surface, err := registerToolsWithAvailable(srv, testToolRegistrationConfig(), http.DefaultClient)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := transportInstructions(surface.available, surface.direct); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadSkillCatalog(b *testing.B) {
	silenceBenchLogs(b)
	srv, err := newMCPServer("bench", Version)
	if err != nil {
		b.Fatal(err)
	}
	surface, err := registerToolsWithAvailable(srv, testToolRegistrationConfig(), http.DefaultClient)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := loadSkillCatalog(toolsets.Filter{}, surface.available, surface.known); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadSkillResource(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := readSkillResource("skill://diagnose-error-rate/SKILL.md"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadMetricChartResource(b *testing.B) {
	silenceBenchLogs(b)
	srv, err := last9mcp.NewServerWithOptions("bench", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		b.Fatal(err)
	}
	registerMCPApps(srv, nil)
	srv.Server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			return next(ctx, method, req)
		}
	})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Server.Connect(context.Background(), st, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			Extensions: map[string]any{
				mcpAppsExtension: map[string]any{"mimeTypes": []any{mcpAppsMIMEType}},
			},
		},
	})
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer cs.Close()
	params := &mcp.ReadResourceParams{URI: resourceURIMetricChart}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := cs.ReadResource(context.Background(), params); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderWorkflow(b *testing.B) {
	req := &mcp.GetPromptRequest{
		Params: &mcp.GetPromptParams{
			Arguments: map[string]string{
				"service": "checkout",
				"time":    "1h",
				"env":     "prod",
			},
		},
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := workflows.DiagnoseErrorRate.Handler(context.Background(), req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTrimRoutes(b *testing.B) {
	silenceBenchLogs(b)
	srv, err := newMCPServer("bench", Version)
	if err != nil {
		b.Fatal(err)
	}
	surface, err := registerToolsWithAvailable(srv, testToolRegistrationConfig(), http.DefaultClient)
	if err != nil {
		b.Fatal(err)
	}
	descs := []string{
		prompts.GetLogsDescription,
		prompts.GetTracesDescription,
		prompts.GetServiceLogsDescription,
		prompts.GetServiceSummaryDescription,
		prompts.GetServiceProfileDescription,
		prompts.GetServicePerformanceDetails,
		prompts.GetAlertsDescription,
		prompts.CreateDashboardDescription,
		prompts.UpdateDashboardDescription,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, d := range descs {
			_ = prompts.TrimRoutes(d, surface.available.Allows)
		}
	}
}

func newBenchHTTPHandler(b *testing.B) http.Handler {
	b.Helper()
	silenceBenchLogs(b)
	srv, err := last9mcp.NewServerWithOptions("bench", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	mcp.AddTool(srv.Server, &mcp.Tool{Name: "echo_len"}, func(_ context.Context, _ *mcp.CallToolRequest, in struct {
		Payload string `json:"payload"`
	}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	})
	cfg := models.Config{TokenManager: &auth.TokenManager{}}
	return NewHTTPServer(srv, cfg, nil).Handler()
}

func makeToolCallPayload(b *testing.B, size int, escaped bool) []byte {
	b.Helper()
	if escaped {
		filler := `a\/b\u001b`
		repeat := max(1, size/len(filler))
		var buf bytes.Buffer
		buf.WriteString(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo_len","arguments":{"payload":"`)
		for range repeat {
			buf.WriteString(filler)
		}
		buf.WriteString(`"}}}`)
		return buf.Bytes()
	}
	repeat := max(1, size)
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "echo_len",
			"arguments": map[string]any{"payload": strings.Repeat("a", repeat)},
		},
	})
	if err != nil {
		b.Fatal(err)
	}
	return body
}

func BenchmarkHTTPPost_LargePayload(b *testing.B) {
	handler := newBenchHTTPHandler(b)
	sizes := []struct {
		name string
		size int
	}{
		{"1KiB", 1024},
		{"64KiB", 64 * 1024},
		{"1MiB", 1024 * 1024},
	}
	cases := []struct {
		name      string
		sessionID string
		mcpMethod string
		escaped   bool
	}{
		{"stateless", "", "", false},
		{"session", "sess-123", "", false},
		{"session_mcp_method", "sess-123", "tools/call", false},
		{"stateless_escaped", "", "", true},
		{"session_escaped", "sess-123", "", true},
	}
	for _, s := range sizes {
		for _, tc := range cases {
			payload := makeToolCallPayload(b, s.size, tc.escaped)
			b.Run(s.name+"/"+tc.name, func(b *testing.B) {
				b.SetBytes(int64(len(payload)))
				b.ReportAllocs()
				b.ResetTimer()
				for b.Loop() {
					req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("Accept", "application/json, text/event-stream")
					if tc.sessionID != "" {
						req.Header.Set(sessionIDHeader, tc.sessionID)
					}
					if tc.mcpMethod != "" {
						req.Header.Set("Mcp-Method", tc.mcpMethod)
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						b.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
					}
				}
			})
		}
	}
}
