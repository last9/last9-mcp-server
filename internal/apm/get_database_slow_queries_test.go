package apm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetDatabaseSlowQueriesHandler_OrdersTracesByDuration(t *testing.T) {
	var (
		mu                sync.Mutex
		capturedOrder     string
		capturedDirection string
		capturedLimit     string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if strings.Contains(r.URL.Path, "/cat/api/traces/v2/query_range/json") {
			q := r.URL.Query()
			mu.Lock()
			capturedOrder = q.Get("order")
			capturedDirection = q.Get("direction")
			capturedLimit = q.Get("limit")
			mu.Unlock()
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"result": []any{}},
			})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"resultType": "streams", "result": []any{}},
		})
	}))
	defer server.Close()

	handler := NewGetDatabaseSlowQueriesHandler(server.Client(), testDBConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		DBSystem:        "postgresql",
		LookbackMinutes: 60,
		Limit:           15,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if capturedOrder != "Duration" {
		t.Fatalf("expected order=Duration, got %q", capturedOrder)
	}
	if capturedDirection != "backward" {
		t.Fatalf("expected direction=backward, got %q", capturedDirection)
	}
	if capturedLimit != "15" {
		t.Fatalf("expected limit=15, got %q", capturedLimit)
	}
}

func TestGetDatabaseSlowQueriesHandler(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)

		if strings.Contains(r.URL.Path, "/cat/api/traces/v2/query_range/json") {
			// Traces API — return trace spans
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"result": []any{
						map[string]any{
							"TraceId":     "abc123",
							"SpanId":      "span-1",
							"ServiceName": "order-service",
							"SpanName":    "SELECT * FROM orders WHERE id = ?",
							"Duration":    float64(500_000_000), // 500ms
							"StatusCode":  "STATUS_CODE_OK",
							"Timestamp":   "2025-01-01T10:00:00Z",
							"SpanAttributes": map[string]any{
								"db.system":    "postgresql",
								"db.statement": "SELECT * FROM orders WHERE id = $1",
							},
						},
					},
				},
			})
		} else if strings.Contains(r.URL.Path, "/logs/api/v2/query_range/json") {
			// Logs API — return slow query logs with enrichment fields
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"resultType": "streams",
					"result": []any{
						map[string]any{
							"stream": map[string]any{
								"service_name": "order-service",
								"severity":     "warn",
							},
							"values": []any{
								[]any{
									"1700000000000000000",
									`{"db.system":"postgresql","db.operation.duration_ms":750,"db.statement":"SELECT * FROM orders WHERE status = 'pending'","db.namespace":"public.orders","db.plan_summary":"IXSCAN status_idx","db.query_hash":"abc123hash","db.docs_examined":1500,"db.keys_examined":1500,"db.rows_affected":42}`,
								},
							},
						},
					},
				},
			})
		}
	}))
	defer server.Close()

	handler := NewGetDatabaseSlowQueriesHandler(server.Client(), testDBConfig(server.URL))
	now := time.Now().UTC()
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		DBSystem:     "postgresql",
		StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
		EndTimeISO:   now.Format(time.RFC3339),
		Limit:        10,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var response map[string]any
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	count := int(response["count"].(float64))
	if count != 2 {
		t.Fatalf("expected 2 slow queries (1 trace + 1 log), got %d", count)
	}

	// Verify source counts
	if response["from_traces"].(float64) != 1 {
		t.Errorf("expected from_traces=1, got %v", response["from_traces"])
	}
	if response["from_logs"].(float64) != 1 {
		t.Errorf("expected from_logs=1, got %v", response["from_logs"])
	}

	queries := response["slow_queries"].([]any)

	// Sorted by duration desc — 750ms log entry should be first
	first := queries[0].(map[string]any)
	if first["source"] != "log" {
		t.Errorf("expected first query source=log (750ms), got %v", first["source"])
	}
	if first["duration_ms"].(float64) != 750 {
		t.Errorf("expected first query duration=750ms, got %v", first["duration_ms"])
	}
	// Verify log-specific enrichment fields
	if first["plan_summary"] != "IXSCAN status_idx" {
		t.Errorf("expected plan_summary, got %v", first["plan_summary"])
	}
	if first["query_hash"] != "abc123hash" {
		t.Errorf("expected query_hash, got %v", first["query_hash"])
	}
	if first["docs_examined"].(float64) != 1500 {
		t.Errorf("expected docs_examined=1500, got %v", first["docs_examined"])
	}

	// Second should be the trace entry (500ms)
	second := queries[1].(map[string]any)
	if second["source"] != "trace" {
		t.Errorf("expected second query source=trace (500ms), got %v", second["source"])
	}
	if second["trace_id"] != "abc123" {
		t.Errorf("expected trace_id=abc123, got %v", second["trace_id"])
	}
}

func TestBuildDatabaseSlowQueryTracePipeline_UsesBracketNotation(t *testing.T) {
	t.Run("with db_system host env service and min duration", func(t *testing.T) {
		pipeline, err := buildDatabaseSlowQueryTracePipeline(GetDatabaseSlowQueriesArgs{
			DBSystem:      "postgresql",
			Host:          "db.example.com",
			ServiceName:   "checkout",
			Env:           "prod",
			MinDurationMs: 100,
		})
		if err != nil {
			t.Fatalf("buildDatabaseSlowQueryTracePipeline() error = %v", err)
		}

		rawQuery, err := json.Marshal(pipeline[0]["query"])
		if err != nil {
			t.Fatalf("failed to marshal pipeline query: %v", err)
		}
		query := string(rawQuery)

		for _, want := range []string{
			`attributes['db.system']`,
			`attributes['net.peer.name']`,
			`resources['deployment.environment']`,
			"postgresql",
			"db.example.com",
			"checkout",
			"prod",
			"100000000",
		} {
			if !strings.Contains(query, want) {
				t.Fatalf("expected pipeline to include %q, got %s", want, query)
			}
		}

		for _, bad := range []string{
			"attributes.db.system",
			"attributes.net.peer.name",
			"resource.attributes.deployment.environment",
		} {
			if strings.Contains(query, bad) {
				t.Fatalf("pipeline should not include legacy dot notation %q, got %s", bad, query)
			}
		}
	})

	t.Run("without db_system matches any span with db.system set", func(t *testing.T) {
		pipeline, err := buildDatabaseSlowQueryTracePipeline(GetDatabaseSlowQueriesArgs{
			LookbackMinutes: 30,
		})
		if err != nil {
			t.Fatalf("buildDatabaseSlowQueryTracePipeline() error = %v", err)
		}

		rawQuery, err := json.Marshal(pipeline[0]["query"])
		if err != nil {
			t.Fatalf("failed to marshal pipeline query: %v", err)
		}
		query := string(rawQuery)

		if !strings.Contains(query, `{"$neq":["attributes['db.system']",""]}`) &&
			!strings.Contains(query, `"$neq":["attributes['db.system']",""]`) {
			t.Fatalf("expected $neq on attributes['db.system'], got %s", query)
		}
		if strings.Contains(query, "attributes.db.system") {
			t.Fatalf("pipeline should not include legacy dot notation, got %s", query)
		}
	})
}

func TestGetDatabaseSlowQueriesHandler_TracePipelineUsesBracketNotation(t *testing.T) {
	// Assertions run on the server goroutine: Fatalf would Goexit there, and a
	// request that never arrives would pass the test vacuously.
	var mu sync.Mutex
	reached := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/cat/api/traces/v2/query_range/json") {
			mu.Lock()
			reached = true
			mu.Unlock()

			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("failed to read request body: %v", err)
				return
			}

			var req struct {
				Pipeline []struct {
					Query map[string]any `json:"query"`
				} `json:"pipeline"`
			}
			if err := json.Unmarshal(body, &req); err != nil {
				t.Errorf("failed to unmarshal request body: %v", err)
				return
			}
			if len(req.Pipeline) != 1 {
				t.Errorf("expected exactly one pipeline stage, got %d", len(req.Pipeline))
				return
			}

			rawQuery, err := json.Marshal(req.Pipeline[0].Query)
			if err != nil {
				t.Errorf("failed to marshal stage query: %v", err)
				return
			}
			query := string(rawQuery)

			if !strings.Contains(query, `attributes['db.system']`) {
				t.Errorf("expected attributes['db.system'] in pipeline, got %s", query)
			}
			if !strings.Contains(query, `attributes['net.peer.name']`) {
				t.Errorf("expected attributes['net.peer.name'] in pipeline, got %s", query)
			}
			if !strings.Contains(query, `resources['deployment.environment']`) {
				t.Errorf("expected resources['deployment.environment'] in pipeline, got %s", query)
			}
			for _, bad := range []string{
				"attributes.db.system",
				"attributes.net.peer.name",
				"resource.attributes.deployment.environment",
			} {
				if strings.Contains(query, bad) {
					t.Errorf("pipeline should not include legacy dot notation %q, got %s", bad, query)
				}
			}

			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"result": []any{}},
			})
			return
		}

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"result": []any{}},
		})
	}))
	defer server.Close()

	handler := NewGetDatabaseSlowQueriesHandler(server.Client(), testDBConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		DBSystem:        "postgresql",
		Host:            "db.example.com",
		Env:             "prod",
		LookbackMinutes: 30,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !reached {
		t.Fatal("traces query_range endpoint was never called — pipeline assertions never ran")
	}
}

func TestGetDatabaseSlowQueriesHandler_NoResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"result": []any{}},
		})
	}))
	defer server.Close()

	handler := NewGetDatabaseSlowQueriesHandler(server.Client(), testDBConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		LookbackMinutes: 30,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "No slow database queries found") {
		t.Errorf("expected empty message, got: %s", text)
	}
}

// TestGetDatabaseSlowQueriesHandler_MinDurationMs_FiltersLogs is a regression
// test for the logs path ignoring the user-supplied min_duration_ms filter.
// The traces source applies MinDurationMs server-side ($gte on Duration), but
// fetchSlowQueryLogs previously never threaded MinDurationMs into
// extractSlowQueryLogs, so a sub-threshold log entry could fill a result slot
// whenever traces returned fewer than `limit` entries. This test wires one
// valid 500ms trace and one sub-threshold 50ms log (MinDurationMs=200) and
// asserts the log entry is filtered out (from_logs=0, count=1). A reached
// flag guards against a vacuous pass if the logs endpoint is never hit.
func TestGetDatabaseSlowQueriesHandler_MinDurationMs_FiltersLogs(t *testing.T) {
	var mu sync.Mutex
	logEndpointReached := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/cat/api/traces/v2/query_range/json") {
			// One valid 500ms trace (>= MinDurationMs=200).
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"result": []any{
						map[string]any{
							"TraceId":     "trace-valid",
							"SpanId":      "span-1",
							"ServiceName": "order-service",
							"SpanName":    "SELECT * FROM orders WHERE id = ?",
							"Duration":    float64(500_000_000), // 500ms
							"StatusCode":  "STATUS_CODE_OK",
							"Timestamp":   "2025-01-01T10:00:00Z",
							"SpanAttributes": map[string]any{
								"db.system":    "postgresql",
								"db.statement": "SELECT * FROM orders WHERE id = $1",
							},
						},
					},
				},
			})
			return
		}
		if strings.Contains(r.URL.Path, "/logs/api/v2/query_range/json") {
			mu.Lock()
			logEndpointReached = true
			mu.Unlock()

			// One sub-threshold 50ms log (< MinDurationMs=200).
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"resultType": "streams",
					"result": []any{
						map[string]any{
							"stream": map[string]any{
								"service_name": "order-service",
								"severity":     "warn",
							},
							"values": []any{
								[]any{
									"1700000000000000000",
									`{"db.system":"postgresql","db.operation.duration_ms":50,"db.statement":"SELECT 1"}`,
								},
							},
						},
					},
				},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"result": []any{}},
		})
	}))
	defer server.Close()

	handler := NewGetDatabaseSlowQueriesHandler(server.Client(), testDBConfig(server.URL))
	now := time.Now().UTC()
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		DBSystem:      "postgresql",
		MinDurationMs: 200,
		StartTimeISO:  now.Add(-60 * time.Minute).Format(time.RFC3339),
		EndTimeISO:    now.Format(time.RFC3339),
		Limit:         10,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !logEndpointReached {
		t.Fatal("logs query_range endpoint was never called — log filtering not exercised")
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var response map[string]any
	if err := json.Unmarshal([]byte(text), &response); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}

	fromLogs, ok := response["from_logs"].(float64)
	if !ok {
		t.Fatalf("response missing numeric from_logs field: %v", response["from_logs"])
	}
	if fromLogs != 0 {
		t.Errorf("expected from_logs=0 (50ms entry below min_duration_ms=200 should be filtered), got %v", fromLogs)
	}
	count, ok := response["count"].(float64)
	if !ok {
		t.Fatalf("response missing numeric count field: %v", response["count"])
	}
	if count != 1 {
		t.Errorf("expected 1 slow query (only the valid 500ms trace), got %v", count)
	}
}

// TestFilterSlowQueriesByMinDuration exercises the client-side threshold
// filter applied to parsed log entries, covering below/at/above threshold,
// zero duration, and unset (<=0) threshold behavior.
func TestFilterSlowQueriesByMinDuration(t *testing.T) {
	mkMsg := func(d float64) string {
		b, _ := json.Marshal(map[string]any{
			"db.system":                "postgresql",
			"db.operation.duration_ms": d,
			"db.statement":             "SELECT 1",
		})
		return string(b)
	}
	buildRaw := func(durations ...float64) map[string]any {
		values := make([]any, 0, len(durations))
		for _, d := range durations {
			values = append(values, []any{"1700000000000000000", mkMsg(d)})
		}
		return map[string]any{
			"data": map[string]any{
				"resultType": "streams",
				"result": []any{
					map[string]any{
						"stream": map[string]any{"service_name": "svc"},
						"values": values,
					},
				},
			},
		}
	}

	tests := []struct {
		name          string
		durations     []float64
		minDurationMs float64
		wantCount     int
	}{
		{name: "threshold filters below", durations: []float64{50, 500}, minDurationMs: 200, wantCount: 1},
		{name: "boundary at threshold kept", durations: []float64{200}, minDurationMs: 200, wantCount: 1},
		{name: "zero duration always dropped", durations: []float64{0, 1000}, minDurationMs: 200, wantCount: 1},
		{name: "unset threshold keeps all positive", durations: []float64{50, 200, 500}, minDurationMs: 0, wantCount: 3},
		{name: "negative threshold treated as unset", durations: []float64{1}, minDurationMs: -1, wantCount: 1},
		{name: "all below threshold filtered", durations: []float64{50, 100}, minDurationMs: 200, wantCount: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			queries := filterSlowQueriesByMinDuration(extractSlowQueryLogs(buildRaw(tt.durations...)), tt.minDurationMs)
			if len(queries) != tt.wantCount {
				t.Fatalf("expected %d queries, got %d", tt.wantCount, len(queries))
			}
			for _, q := range queries {
				if q.DurationMs <= 0 {
					t.Errorf("zero-duration entry should not be returned")
				}
				if tt.minDurationMs > 0 && q.DurationMs < tt.minDurationMs {
					t.Errorf("entry duration_ms=%v below threshold %v was not filtered", q.DurationMs, tt.minDurationMs)
				}
			}
		})
	}
}

func TestExtractSlowQueries_TruncatesLongStatements(t *testing.T) {
	longSQL := strings.Repeat("SELECT * FROM very_long_table WHERE ", 20) // >500 chars
	rawResult := map[string]any{
		"data": map[string]any{
			"result": []any{
				map[string]any{
					"TraceId":     "t1",
					"SpanId":      "s1",
					"ServiceName": "svc",
					"SpanName":    "query",
					"Duration":    float64(100_000_000),
					"Timestamp":   "2025-01-01T10:00:00Z",
					"SpanAttributes": map[string]any{
						"db.system":    "mysql",
						"db.statement": longSQL,
					},
				},
			},
		},
	}

	queries := extractSlowQueries(rawResult)
	if len(queries) != 1 {
		t.Fatalf("expected 1 query, got %d", len(queries))
	}

	if len(queries[0].DBStatement) > 510 { // 500 + "..."
		t.Errorf("expected db_statement to be truncated, got length %d", len(queries[0].DBStatement))
	}
	if !strings.HasSuffix(queries[0].DBStatement, "...") {
		t.Error("expected truncated statement to end with '...'")
	}
}

// --- Integration tests (require TEST_REFRESH_TOKEN) ---

func TestGetDatabaseSlowQueriesHandler_Integration(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)

	handler := NewGetDatabaseSlowQueriesHandler(http.DefaultClient, *cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseSlowQueriesArgs{
		LookbackMinutes: 60,
		Limit:           5,
	})
	if utils.CheckAPIError(t, err) {
		return
	}

	text := utils.GetTextContent(t, result)
	t.Logf("get_database_slow_queries response (%d bytes): %.500s", len(text), text)
}

