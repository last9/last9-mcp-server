package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/telemetry/traces"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesRegisteredWaiterReportsBusy(t *testing.T) {
	var arrived atomic.Int32
	arrivals := make(chan struct{}, 4)
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived.Add(1)
		arrivals <- struct{}{}
		<-release
		_, _ = fmt.Fprint(w, `{"data":{"result":[]}}`)
	}))
	defer upstream.Close()
	defer releaseAll()
	cfg := writeToolTestConfig(upstream.URL)
	args := func() traces.GetTracesArgs {
		return traces.GetTracesArgs{
			TracejsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"ServiceName", ""}}}},
			StartTimeISO:   "1970-01-01T00:00:00Z",
			EndTimeISO:     "1970-01-01T00:30:00Z",
			Limit:          1,
		}
	}
	fixture := registeredToolFixture{
		tool:    &mcp.Tool{Name: "get_traces", Annotations: readOnlyTool("Get Traces"), InputSchema: traces.GetTracesInputSchema()},
		timeout: 10 * time.Second,
	}
	heldSession := connectToolFixture(t, fixture, traces.NewGetTracesHandler(upstream.Client(), cfg))
	heldCtx, cancelHeld := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelHeld()
	done := make(chan error, 3)
	for range 3 {
		go func() {
			res, err := heldSession.CallTool(heldCtx, &mcp.CallToolParams{Name: "get_traces", Arguments: args()})
			if err == nil && res.IsError {
				err = fmt.Errorf("held call: %v", res)
			}
			done <- err
		}()
	}
	defer func() {
		releaseAll()
		for range 3 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	for range 3 {
		select {
		case <-arrivals:
		case <-time.After(3 * time.Second):
			t.Fatal("held calls did not arrive")
		}
	}
	for _, scenario := range []string{"deadline", "cancellation", "invalid start", "invalid end", "unsupported response mode"} {
		t.Run(scenario, func(t *testing.T) {
			fixture.timeout = 100 * time.Millisecond
			fixture.middleware = nil
			in := args()
			want := toolErrorExpectation{
				contains: []string{"get_traces is busy", "3 concurrent get_traces calls", "Retry shortly", "context deadline exceeded", "tool-call deadline", "Narrow the time range"},
				system:   true,
			}
			switch scenario {
			case "cancellation":
				fixture.middleware = cancelToolCall
				want = toolErrorExpectation{
					contains: []string{"get_traces is busy", "Retry shortly", "context canceled"},
					absent:   []string{"tool-call deadline", "Narrow the time range"},
				}
			case "invalid start", "invalid end":
				if scenario == "invalid start" {
					in.StartTimeISO = "not-a-time"
				} else {
					in.EndTimeISO = "not-a-time"
				}
				want = toolErrorExpectation{
					contains: []string{"failed to parse time range", "not-a-time"},
					absent:   []string{"get_traces is busy", "tool-call deadline", "Retry shortly"},
				}
			case "unsupported response mode":
				session := connectToolFixture(t, fixture, traces.NewGetTracesHandler(upstream.Client(), cfg))
				result := callRegisteredTool(t, session, &mcp.CallToolParams{
					Name:      "get_traces",
					Arguments: json.RawMessage(`{"response_mode":"raw"}`),
				})
				assertToolError(t, result, toolErrorExpectation{
					contains: []string{
						"omit response_mode",
						"preserve the existing tracejson_query stages and time bounds",
						"matching span rows",
						"append an aggregate stage",
						"count or percentile",
					},
					absent: []string{"get_traces is busy", "tool-call deadline", "Retry shortly"},
				})
				if got := arrived.Load(); got != 3 {
					t.Fatalf("upstream requests=%d, want only the 3 held calls", got)
				}
				return
			}
			session := connectToolFixture(t, fixture, traces.NewGetTracesHandler(upstream.Client(), cfg))
			result := callRegisteredTool(t, session, &mcp.CallToolParams{Name: "get_traces", Arguments: in})
			assertToolError(t, result, want)
			if got := arrived.Load(); got != 3 {
				t.Fatalf("upstream requests=%d, want only the 3 held calls", got)
			}
		})
	}
}

func TestGetTracesRegisteredPreservesEventPresence(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Pipeline []map[string]any `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode query: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		want := []map[string]any{
			{"type": "filter", "query": map[string]any{"$and": []any{map[string]any{"$notnull": []any{"events['exception.type']"}}}}},
		}
		if !reflect.DeepEqual(body.Pipeline, want) {
			t.Errorf("query = %#v, want %#v", body.Pipeline, want)
			http.Error(w, "invalid pipeline", http.StatusBadRequest)
			return
		}
		spans := [][]map[string]string{
			nil,
			{{"name": "exception"}},
			{{"exception.type": ""}},
			{{"exception.type": "Error"}},
			{{"name": "exception"}, {"exception.type": "Timeout"}, {"exception.type": "Timeout"}},
		}
		rows := make([]map[string]any, 0, len(spans))
		for i, events := range spans {
			for _, event := range events {
				if event["exception.type"] != "" {
					rows = append(rows, map[string]any{"span_id": i, "events": events})
					break
				}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"result": rows}})
	}))
	defer upstream.Close()

	fixture := registeredToolFixture{
		tool:    &mcp.Tool{Name: "get_traces", Annotations: readOnlyTool("Get Traces"), InputSchema: traces.GetTracesInputSchema()},
		timeout: 10 * time.Second,
	}
	session := connectToolFixture(t, fixture, traces.NewGetTracesHandler(upstream.Client(), writeToolTestConfig(upstream.URL)))
	result := callRegisteredTool(t, session, &mcp.CallToolParams{
		Name: "get_traces",
		Arguments: traces.GetTracesArgs{
			TracejsonQuery: []map[string]any{
				{"type": "filter", "query": map[string]any{"$notnull": []any{"events['exception.type']"}}},
			},
			StartTimeISO: "2026-12-11T09:00:00Z",
			EndTimeISO:   "2026-12-11T09:01:00Z",
		},
	})
	if result.IsError {
		t.Fatalf("get_traces returned error: %s", toolResultText(result))
	}
	if got := toolResultText(result); !strings.Contains(got, `"exception.type": "Error"`) || !strings.Contains(got, `"exception.type": "Timeout"`) {
		t.Fatalf("populated event results missing from %s", got)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want 1", got)
	}

	result = callRegisteredTool(t, session, &mcp.CallToolParams{
		Name: "get_traces",
		Arguments: traces.GetTracesArgs{
			TracejsonQuery: []map[string]any{
				{"type": "filter", "query": map[string]any{"$notnull": []any{"events['exception.type']", "extra"}}},
			},
			StartTimeISO: "2026-12-11T09:00:00Z",
			EndTimeISO:   "2026-12-11T09:01:00Z",
		},
	})
	if !result.IsError || !strings.Contains(toolResultText(result), "$notnull requires exactly one string field") {
		t.Fatalf("malformed event presence result = %#v, want arity error", result)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests after invalid input = %d, want 1", got)
	}
}

// Cancel inside receiving middleware: the SDK detaches handlers from the serve context.
func cancelToolCall(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "tools/call" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			cancel()
		}
		return next(ctx, method, req)
	}
}
