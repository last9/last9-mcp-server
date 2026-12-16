package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const traceWaterfallFixturePath = "contracts/fixtures/evidence-trace-waterfall.json"

func traceWaterfallFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(traceWaterfallFixturePath)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// connectWaterfallClient serves get_trace_waterfall against the golden fixture
// and connects a client advertising caps.
func connectWaterfallClient(t *testing.T, caps *mcp.ClientCapabilities) *mcp.ClientSession {
	t.Helper()
	fixture := traceWaterfallFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(upstream.Close)

	server := newRegisterTestServer(t)
	registerReferenceResources(server)
	gate := newToolGate(toolsets.Filter{})
	tool := &mcp.Tool{Name: "get_trace_waterfall", Annotations: readOnlyTool("Get Trace Waterfall"), InputSchema: traces.GetTraceWaterfallInputSchema()}
	if err := registerIfAllowed(server, gate, tool, withTraceWaterfallApp(traces.NewGetTraceWaterfallHandler(upstream.Client(), typedOutputConfig(upstream.URL)))); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "apps-test", Version: Version}, &mcp.ClientOptions{Capabilities: caps})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestTraceWaterfallStructuredContentMatchesClientCapability(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		apps bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: appsCapabilities, apps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connectWaterfallClient(t, tc.caps)
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "get_trace_waterfall",
				Arguments: map[string]any{"trace_id": "0af7651916cd43dd8448eb211c80319c"},
				Meta:      mcp.Meta{"last9/client-timezone": "Asia/Kolkata"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError || len(result.Content) != 1 {
				t.Fatalf("unexpected result: %+v", result)
			}
			if text := result.Content[0].(*mcp.TextContent).Text; text != string(traceWaterfallFixture(t)) {
				t.Fatalf("Content[0].Text differs from the evidence:\n%s", text)
			}
			if !tc.apps {
				if result.StructuredContent != nil {
					t.Fatalf("ordinary client got structured content %v", result.StructuredContent)
				}
				return
			}
			raw, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var view struct {
				TraceID      string `json:"trace_id"`
				Timezone     string `json:"timezone"`
				ReferenceURL string `json:"reference_url"`
				Partial      *bool  `json:"partial"`
				Truncated    *bool  `json:"truncated"`
				Warnings     []any  `json:"warnings"`
				Summary      struct {
					DurationMS float64 `json:"duration_ms"`
					ErrorCount int     `json:"error_count"`
				} `json:"summary"`
				Spans                       []map[string]any `json:"spans"`
				SlowestSpans                []map[string]any `json:"slowest_spans"`
				LargestSelfTimeContributors []map[string]any `json:"largest_self_time_contributors"`
			}
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatal(err)
			}
			if view.TraceID != "seed-trace-confirming-01" || view.Timezone != "Asia/Kolkata" || view.ReferenceURL == "" {
				t.Errorf("view header = %+v", view)
			}
			if view.Partial == nil || view.Truncated == nil || view.Warnings == nil {
				t.Errorf("view evidence flags missing: %s", raw)
			}
			if view.Summary.DurationMS != 1450 || view.Summary.ErrorCount != 1 {
				t.Errorf("view summary = %+v", view.Summary)
			}
			if len(view.Spans) != 3 || len(view.SlowestSpans) != 3 || len(view.LargestSelfTimeContributors) != 3 {
				t.Errorf("view spans = %d/%d/%d, want 3/3/3", len(view.Spans), len(view.SlowestSpans), len(view.LargestSelfTimeContributors))
			}
		})
	}
}
