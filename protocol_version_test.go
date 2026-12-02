package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

const protocolTestHelperEnv = "LAST9_PROTOCOL_TEST_HELPER"
const protocolTestSpansEnv = "LAST9_PROTOCOL_TEST_SPANS"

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

func TestStdioDiscoveryAndConcurrentRequestMetadata(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	spanFile := t.TempDir() + "/spans.json"
	cmd := exec.Command(os.Args[0], "-test.run=^TestProtocolVersionServerHelper$")
	cmd.Env = append(os.Environ(), protocolTestHelperEnv+"=1", protocolTestSpansEnv+"="+spanFile)
	var rpcLog bytes.Buffer
	transport := &mcp.LoggingTransport{Transport: &mcp.CommandTransport{Command: cmd}, Writer: &rpcLog}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "stdio-contract-test", Version: "1"}, nil).
		Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}

	got := session.InitializeResult()
	if got == nil || got.Instructions == "" || !strings.Contains(got.Instructions, "`get_logs`") || strings.Contains(got.Instructions, "`get_traces`") {
		t.Fatalf("server/discover returned wrong logs-toolset instructions: %#v", got)
	}
	if log := rpcLog.String(); !strings.Contains(log, `"method":"server/discover"`) || strings.Contains(log, `"method":"initialize"`) {
		t.Fatalf("expected non-empty server/discover without initialize fallback:\n%s", log)
	}

	type call struct {
		zone, turn, traceID, parentID string
	}
	calls := []call{
		{"Asia/Kolkata", "turn-india", "11111111111111111111111111111111", "1111111111111111"},
		{"America/Los_Angeles", "turn-pacific", "22222222222222222222222222222222", "2222222222222222"},
		{"Europe/London", "turn-london", "33333333333333333333333333333333", "3333333333333333"},
	}
	errs := make(chan error, len(calls))
	var wg sync.WaitGroup
	for _, tc := range calls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			meta := mcp.Meta{
				"last9/client-timezone": tc.zone,
				"last9/turn-id":         tc.turn,
				"traceparent":           "00-" + tc.traceID + "-" + tc.parentID + "-01",
			}
			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_current_time", Arguments: map[string]any{}, Meta: meta})
			if err != nil {
				errs <- err
				return
			}
			if result.Meta["test/timezone"] != tc.zone || result.Meta["test/turn-id"] != tc.turn || result.Meta["test/traceparent"] != meta["traceparent"] {
				errs <- &metadataMismatchError{got: result.Meta, want: meta}
				return
			}
			if len(result.Content) == 0 {
				errs <- &metadataMismatchError{got: result.Meta, want: meta}
				return
			}
			text, ok := result.Content[0].(*mcp.TextContent)
			if !ok || !strings.Contains(text.Text, `"timezone":"`+tc.zone+`"`) {
				errs <- &metadataMismatchError{got: result.Meta, want: meta}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(spanFile)
	if err != nil {
		t.Fatal(err)
	}
	var spans []protocolTestSpan
	if err := json.Unmarshal(raw, &spans); err != nil {
		t.Fatal(err)
	}
	for _, tc := range calls {
		found := false
		for _, span := range spans {
			if span.Name == "mcp tools/call get_current_time" && span.TraceID == tc.traceID {
				found = span.ParentID == tc.parentID && span.Attributes["mcp.turn.id"] == tc.traceID
			}
		}
		if !found {
			t.Errorf("no tool span retained traceparent for %s: %+v", tc.turn, spans)
		}
	}
}

type metadataMismatchError struct {
	got  mcp.Meta
	want mcp.Meta
}

func (e *metadataMismatchError) Error() string {
	return "request metadata leaked between concurrent stdio calls: got " + formatJSON(e.got) + ", want " + formatJSON(e.want)
}

func formatJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type protocolTestSpan struct {
	Name       string            `json:"name"`
	TraceID    string            `json:"trace_id"`
	ParentID   string            `json:"parent_id"`
	Attributes map[string]string `json:"attributes"`
}

func echoProtocolTestMetadata(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if err != nil || method != "tools/call" {
			return result, err
		}
		call, ok := req.(*mcp.CallToolRequest)
		toolResult, okResult := result.(*mcp.CallToolResult)
		if !ok || !okResult || call.Params == nil {
			return result, err
		}
		if toolResult.Meta == nil {
			toolResult.Meta = mcp.Meta{}
		}
		toolResult.Meta["test/timezone"] = call.Params.Meta["last9/client-timezone"]
		toolResult.Meta["test/turn-id"] = call.Params.Meta["last9/turn-id"]
		toolResult.Meta["test/traceparent"] = call.Params.Meta["traceparent"]
		return result, nil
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
	var exporter *tracetest.InMemoryExporter
	if path := os.Getenv(protocolTestSpansEnv); path != "" {
		exporter = tracetest.NewInMemoryExporter()
		provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		previous := otel.GetTracerProvider()
		otel.SetTracerProvider(provider)
		defer func() {
			spans := make([]protocolTestSpan, 0, len(exporter.GetSpans()))
			for _, span := range exporter.GetSpans() {
				attrs := make(map[string]string, len(span.Attributes))
				for _, attr := range span.Attributes {
					attrs[string(attr.Key)] = attr.Value.Emit()
				}
				spans = append(spans, protocolTestSpan{Name: span.Name, TraceID: span.SpanContext.TraceID().String(), ParentID: span.Parent.SpanID().String(), Attributes: attrs})
			}
			raw, _ := json.Marshal(spans)
			_ = os.WriteFile(path, raw, 0o600)
			_ = provider.Shutdown(context.Background())
			otel.SetTracerProvider(previous)
		}()
	}
	server, err := buildServer(cfg, echoProtocolTestMetadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := serveStdio(context.Background(), server, &mcp.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}
