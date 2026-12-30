package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func benchPromDashboard(targets int) map[string]any {
	panels := make([]any, targets)
	for i := range targets {
		panels[i] = previewTestPanel(fmt.Sprintf("p%d", i), fmt.Sprintf(`up{job="svc-%d"}`, i))
		panel := panels[i].(map[string]any)
		panel["layout"] = map[string]any{"x": float64(0), "y": float64(i * 4), "w": float64(12), "h": float64(4)}
		panel["visualization"] = map[string]any{"type": "timeseries"}
	}
	return map[string]any{"name": "Bench", "panels": panels}
}

func benchLogUUIDDashboard(targets int, uuid string) map[string]any {
	pipeline := `[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"count"}],"window":"1m"}]`
	panels := make([]any, targets)
	for i := range targets {
		panels[i] = map[string]any{
			"id":            fmt.Sprintf("l%d", i),
			"name":          fmt.Sprintf("Log %d", i),
			"layout":        map[string]any{"x": float64(0), "y": float64(i * 4), "w": float64(12), "h": float64(4)},
			"visualization": map[string]any{"type": "timeseries"},
			"queries": []any{map[string]any{
				"name":       "A",
				"type":       "range",
				"query_type": "log_json",
				"telemetry":  "logs",
				"index_type": "physical",
				"index_name": uuid,
				"expr":       pipeline,
				"legend":     map[string]any{"type": "auto", "value": ""},
			}},
		}
	}
	return map[string]any{"name": "LogBench", "panels": panels}
}

func benchLargePromRangePayload(targetBytes int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"status":"success","data":{"resultType":"matrix","result":[`)
	series := `{"metric":{"__name__":"http_requests_total","service":"api","env":"prod"},"values":[[1700000000,"123.45"],[1700000060,"234.56"],[1700000120,"345.67"],[1700000180,"456.78"],[1700000240,"567.89"]]}`
	first := true
	for buf.Len()+len(series)+4 < targetBytes {
		if !first {
			buf.WriteByte(',')
		}
		first = false
		buf.WriteString(series)
	}
	buf.WriteString(`]}}`)
	return buf.Bytes()
}

func benchParsedArgs(def map[string]any) *validatedDashboardArgs {
	parsed, errs := validateDashboardInput(ValidateDashboardArgs{
		DashboardDefinition: def,
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if len(errs) > 0 {
		panic(strings.Join(errs, "; "))
	}
	return parsed
}

func BenchmarkValidateDashboard_SlowNetwork(b *testing.B) {
	for _, n := range []int{20, 50} {
		b.Run(fmt.Sprintf("targets=%d", n), func(b *testing.B) {
			var reqs atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				time.Sleep(50 * time.Millisecond)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"job":"svc"},"values":[[1700000000,"1"]]}]}}`))
			}))
			defer srv.Close()

			cfg := testDashboardConfig(srv.URL)
			cfg.PrometheusReadURL = "http://prom.example"
			def := benchPromDashboard(n)
			handler := NewValidateDashboardHandler(srv.Client(), cfg)
			args := ValidateDashboardArgs{
				DashboardDefinition: def,
				StartTimeISO:        "2026-09-10T08:00:00Z",
				EndTimeISO:          "2026-09-10T09:00:00Z",
			}

			b.ResetTimer()
			for b.Loop() {
				res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
				if err != nil {
					b.Fatal(err)
				}
				if res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"overall":"pass"`) {
					b.Fatalf("unexpected tool result: %s", res.Content[0].(*mcp.TextContent).Text)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(reqs.Load())/float64(b.N), "http_reqs/op")
		})
	}
}

func BenchmarkValidateDashboard_LogIndexResolve(b *testing.B) {
	const indexUUID = "11111111-2222-3333-4444-555555555555"
	var indexReqs, queryReqs atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/logs_settings/physical_indexes":
			indexReqs.Add(1)
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + indexUUID + `","name":"app_logs"}]}`))
		case r.Method == http.MethodPost:
			queryReqs.Add(1)
			time.Sleep(15 * time.Millisecond)
			_, _ = w.Write([]byte(`{"data":{"result":[{"metric":{},"values":[[1,"2"]]}]}}`))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	handler := NewValidateDashboardHandler(srv.Client(), cfg)
	args := ValidateDashboardArgs{
		DashboardDefinition: benchLogUUIDDashboard(20, indexUUID),
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	}

	b.ResetTimer()
	for b.Loop() {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil {
			b.Fatal(err)
		}
		if res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"overall":"pass"`) {
			b.Fatalf("unexpected tool result: %s", res.Content[0].(*mcp.TextContent).Text)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(indexReqs.Load())/float64(b.N), "index_reqs/op")
	b.ReportMetric(float64(queryReqs.Load())/float64(b.N), "query_reqs/op")
}

func BenchmarkValidatePreviewSchema(b *testing.B) {
	for _, p := range []int{1, 10, 50} {
		b.Run(fmt.Sprintf("panels=%d", p), func(b *testing.B) {
			def := benchPromDashboard(p)
			panels := asAnySlice(def["panels"])
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				for _, panel := range panels {
					if err := validatePreviewPanel(panel); err != nil {
						b.Fatal(err)
					}
				}
				if err := validatePreviewDashboard(def); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkPreviewPanels_NoLatency(b *testing.B) {
	for _, p := range []int{1, 10, 50} {
		b.Run(fmt.Sprintf("panels=%d", p), func(b *testing.B) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{},"value":[1,"1"]}]}}`))
			}))
			defer srv.Close()

			cfg := testDashboardConfig(srv.URL)
			cfg.PrometheusReadURL = "http://prom.example"
			parsed := benchParsedArgs(benchPromDashboard(p))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				report, err := previewPanels(context.Background(), &validateExecutor{client: srv.Client(), cfg: cfg}, parsed)
				if err != nil {
					b.Fatal(err)
				}
				if report["validation"].(map[string]any)["overall"] != "pass" {
					b.Fatalf("overall=%v", report["validation"])
				}
			}
		})
	}
}

func BenchmarkOutcomeFromResult_LargePromRange(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"1MiB", 1 << 20},
		{"5MiB", 5 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			raw := benchLargePromRangePayload(tc.size)
			b.SetBytes(int64(len(raw)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out := outcomeFromResult("prometheus_range_query", raw, "", 10)
				if out.status != "executed" {
					b.Fatalf("status=%q err=%q", out.status, out.errorText)
				}
			}
		})
	}
}

func TestValidateDashboard_PartialFailureAndOrderPreserved(t *testing.T) {
	const indexUUID = "11111111-2222-3333-4444-555555555555"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/logs_settings/physical_indexes":
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + indexUUID + `","name":"app_logs"}]}`))
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/logs/"):
			_, _ = w.Write([]byte(`{"data":{"result":[{"metric":{},"values":[[1,"2"]]}]}}`))
		case r.Method == http.MethodPost:
			var body struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.Query {
			case "drop_conn":
				hj, ok := w.(http.Hijacker)
				if !ok {
					http.Error(w, "hijack unsupported", http.StatusInternalServerError)
					return
				}
				conn, _, err := hj.Hijack()
				if err == nil {
					_ = conn.Close()
				}
			case "http_500":
				http.Error(w, "internal boom", http.StatusInternalServerError)
			case "empty_metric":
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"status": "success",
					"data": map[string]any{
						"result": []any{map[string]any{
							"metric": map[string]any{"q": body.Query},
							"values": []any{[]any{1, "1"}},
						}},
					},
				})
			}
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	cfg.PrometheusReadURL = "http://prom.example"
	def := map[string]any{
		"name": "Mixed",
		"panels": []any{
			previewTestPanel("p0", "ok_0"),
			previewTestPanel("p1", "http_500"),
			previewTestPanel("p2", "drop_conn"),
			previewTestPanel("p3", "empty_metric"),
			map[string]any{"id": "p4", "name": "Notes", "layout": map[string]any{"x": 0, "y": 0, "w": 12, "h": 2}, "visualization": map[string]any{"type": "markdown"}},
			previewTestPanel("p5", "up +"),
			previewTestPanel("p6", `up{job="$missing"}`),
			map[string]any{"id": "p7", "name": "LogQL", "layout": map[string]any{"x": 0, "y": 0, "w": 12, "h": 4}, "visualization": map[string]any{"type": "timeseries"}, "queries": []any{map[string]any{"name": "A", "type": "range", "query_type": "log_ql", "telemetry": "logs", "expr": `{app="x"}[5m]`, "legend": map[string]any{"type": "auto", "value": ""}}}},
			"not-a-panel",
			benchLogUUIDDashboard(1, indexUUID)["panels"].([]any)[0],
			previewTestPanel("p10", "ok_10"),
		},
	}

	handler := NewValidateDashboardHandler(srv.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ValidateDashboardArgs{
		DashboardDefinition: def,
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	if report["success"] != true {
		t.Fatalf("report failed self-validation: %v", report)
	}
	if got := report["summary"].(map[string]any)["overall"]; got != "fail" {
		t.Fatalf("overall=%v want fail", got)
	}
	wantIDs := []any{"p0", "p1", "p2", "p3", "p4", "p5", "p6", "p7", nil, "l0", "p10"}
	wantStatuses := []string{
		"valid_with_data",
		"execution_error",
		"source_unavailable",
		"valid_no_data",
		"no_query",
		"invalid_query",
		"unresolved_variable",
		"unsupported_execution",
		"invalid_query",
		"valid_with_data",
		"valid_with_data",
	}
	panels := report["panels"].([]any)
	if len(panels) != len(wantIDs) {
		t.Fatalf("panels=%d want %d", len(panels), len(wantIDs))
	}
	for i, raw := range panels {
		panel := raw.(map[string]any)
		if panel["panel_id"] != wantIDs[i] {
			t.Errorf("panel[%d] id=%v want %v", i, panel["panel_id"], wantIDs[i])
		}
		if wantStatuses[i] == "no_query" {
			if panel["classification"] != "no_query" {
				t.Errorf("panel[%d] classification=%v want no_query", i, panel["classification"])
			}
			continue
		}
		status := panel["targets"].([]any)[0].(map[string]any)["status"]
		if status != wantStatuses[i] {
			t.Errorf("panel[%d] status=%v want %s", i, status, wantStatuses[i])
		}
	}
}

func TestValidateDashboard_ExecutesTargetsConcurrentlyUpToLimit(t *testing.T) {
	const targets = validateMaxConcurrency + 1
	var (
		mu       sync.Mutex
		inFlight int
		peak     int
		served   int
	)
	started := make(chan struct{}, targets)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		inFlight++
		peak = max(peak, inFlight)
		mu.Unlock()
		started <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		served++
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{"result": []any{map[string]any{
				"metric": map[string]any{"q": body.Query},
				"values": []any{[]any{1, "1"}},
			}}},
		})
	}))
	defer srv.Close()
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()

	cfg := testDashboardConfig(srv.URL)
	cfg.PrometheusReadURL = "http://prom.example"
	handler := NewValidateDashboardHandler(srv.Client(), cfg)
	type handlerResult struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan handlerResult, 1)
	go func() {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ValidateDashboardArgs{
			DashboardDefinition: benchPromDashboard(targets),
			StartTimeISO:        "2026-09-10T08:00:00Z",
			EndTimeISO:          "2026-09-10T09:00:00Z",
		})
		done <- handlerResult{res, err}
	}()

	deadline := time.After(5 * time.Second)
	for i := range validateMaxConcurrency {
		select {
		case <-started:
		case <-deadline:
			t.Fatalf("only %d of %d requests started before any was released; targets are not executing concurrently", i, validateMaxConcurrency)
		}
	}
	select {
	case <-started:
		t.Fatalf("request %d started while %d were in flight; want at most %d concurrent", validateMaxConcurrency+1, validateMaxConcurrency, validateMaxConcurrency)
	case <-time.After(200 * time.Millisecond):
	}

	releaseAll()
	var got handlerResult
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not finish after requests were released")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	mu.Lock()
	gotPeak, gotServed := peak, served
	mu.Unlock()
	if gotPeak != validateMaxConcurrency || gotServed != targets {
		t.Fatalf("peak in-flight=%d served=%d; want %d and %d", gotPeak, gotServed, validateMaxConcurrency, targets)
	}

	var report map[string]any
	if err := json.Unmarshal([]byte(got.res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	panels := report["panels"].([]any)
	if len(panels) != targets {
		t.Fatalf("panels=%d want %d", len(panels), targets)
	}
	for i, raw := range panels {
		panel := raw.(map[string]any)
		if want := fmt.Sprintf("p%d", i); panel["panel_id"] != want {
			t.Errorf("panel[%d] id=%v want %s", i, panel["panel_id"], want)
		}
		target := panel["targets"].([]any)[0].(map[string]any)
		if target["status"] != "valid_with_data" {
			t.Errorf("panel[%d] status=%v want valid_with_data", i, target["status"])
		}
		wantLabel := fmt.Sprintf(`svc-%d\"`, i)
		if evidence, _ := json.Marshal(target["evidence"]); !strings.Contains(string(evidence), wantLabel) {
			t.Errorf("panel[%d] evidence=%s does not echo its own query", i, evidence)
		}
	}
}

// panicOnQueryTransport panics inside RoundTrip for one query, the way a bug in the HTTP
// path would surface on a worker goroutine, where an unrecovered panic kills the server.
type panicOnQueryTransport struct {
	next  http.RoundTripper
	query string
}

func (t panicOnQueryTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.Contains(string(body), t.query) {
		panic("transport exploded")
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return t.next.RoundTrip(r)
}

func TestValidateDashboard_ExecutionPanicIsolatedToTarget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{},"values":[[1,"1"]]}]}}`))
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	cfg.PrometheusReadURL = "http://prom.example"
	client := &http.Client{Transport: panicOnQueryTransport{next: srv.Client().Transport, query: "panic_now"}}
	def := map[string]any{
		"name": "Panics",
		"panels": []any{
			previewTestPanel("p0", "ok_0"),
			previewTestPanel("p1", "panic_now"),
			previewTestPanel("p2", "ok_2"),
		},
	}

	handler := NewValidateDashboardHandler(client, cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ValidateDashboardArgs{
		DashboardDefinition: def,
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	if report["success"] != true {
		t.Fatalf("report failed self-validation: %v", report)
	}
	wantStatuses := []string{"valid_with_data", "execution_error", "valid_with_data"}
	for i, raw := range report["panels"].([]any) {
		target := raw.(map[string]any)["targets"].([]any)[0].(map[string]any)
		if target["status"] != wantStatuses[i] {
			t.Errorf("panel[%d] status=%v want %s", i, target["status"], wantStatuses[i])
		}
	}
	panicked := report["panels"].([]any)[1].(map[string]any)["targets"].([]any)[0].(map[string]any)
	if note, _ := panicked["note"].(string); !strings.Contains(note, "transport exploded") {
		t.Errorf("panicked target note=%q, want the panic value", note)
	}
}

func TestValidateDashboard_CancelledContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	cfg.PrometheusReadURL = "http://prom.example"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	handler := NewValidateDashboardHandler(srv.Client(), cfg)
	res, _, err := handler(ctx, &mcp.CallToolRequest{}, ValidateDashboardArgs{
		DashboardDefinition: benchPromDashboard(20),
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	if report["success"] != true {
		t.Fatalf("report=%v", report)
	}
	for i, raw := range report["panels"].([]any) {
		status := raw.(map[string]any)["targets"].([]any)[0].(map[string]any)["status"]
		if status != "source_unavailable" {
			t.Errorf("panel[%d] status=%v want source_unavailable", i, status)
		}
	}
}

func TestValidateDashboard_LogIndexCacheIsolation(t *testing.T) {
	const indexUUID = "11111111-2222-3333-4444-555555555555"
	const missingUUID = "22222222-3333-4444-5555-666666666666"
	var indexReqs, queryReqs atomic.Int32
	var failIndexOnce atomic.Bool
	var failDelay atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/logs_settings/physical_indexes":
			indexReqs.Add(1)
			if failIndexOnce.CompareAndSwap(true, false) {
				// Holding the failing call open lets concurrent targets join it as waiters.
				time.Sleep(time.Duration(failDelay.Load()))
				http.Error(w, "temporary failure", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + indexUUID + `","name":"app_logs"}]}`))
		case r.Method == http.MethodPost:
			queryReqs.Add(1)
			if got := r.URL.Query().Get("index"); got != "physical_index:app_logs" {
				t.Errorf("index=%q want physical_index:app_logs", got)
			}
			_, _ = w.Write([]byte(`{"data":{"result":[{"metric":{},"values":[[1,"2"]]}]}}`))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	// Use distinct regions per phase so each phase starts cold against the shared logindex TTL cache.
	repeatCfg := cfg
	repeatCfg.Region = "cache-repeat"
	repeatHandler := NewValidateDashboardHandler(srv.Client(), repeatCfg)
	args := ValidateDashboardArgs{
		DashboardDefinition: benchLogUUIDDashboard(20, indexUUID),
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	}
	for run := 1; run <= 2; run++ {
		res, _, err := repeatHandler(context.Background(), &mcp.CallToolRequest{}, args)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"overall":"pass"`) {
			t.Fatalf("run %d failed: %s", run, res.Content[0].(*mcp.TextContent).Text)
		}
		if got := indexReqs.Load(); got != 1 {
			t.Fatalf("run %d indexReqs=%d want 1", run, got)
		}
		if got := queryReqs.Load(); got != int32(run*20) {
			t.Fatalf("run %d queryReqs=%d want %d", run, got, run*20)
		}
	}

	// Deterministic not-found is cached within a run.
	indexReqs.Store(0)
	missingCfg := cfg
	missingCfg.Region = "cache-missing"
	missingHandler := NewValidateDashboardHandler(srv.Client(), missingCfg)
	missingArgs := args
	missingArgs.DashboardDefinition = benchLogUUIDDashboard(10, missingUUID)
	_, _, err := missingHandler(context.Background(), &mcp.CallToolRequest{}, missingArgs)
	if err != nil {
		t.Fatal(err)
	}
	if got := indexReqs.Load(); got != 1 {
		t.Fatalf("missing UUID indexReqs=%d want 1", got)
	}

	// Transient 500 is not cached on the same cache instance.
	indexReqs.Store(0)
	failIndexOnce.Store(true)
	transientCfg := cfg
	transientCfg.Region = "cache-transient"
	cache := newLogIndexCache()
	exec := &validateExecutor{client: srv.Client(), cfg: transientCfg}
	if _, err := cache.resolve(context.Background(), exec, "physical_index:"+indexUUID); err == nil {
		t.Fatal("expected transient error on first attempt")
	}
	resolved, err := cache.resolve(context.Background(), exec, "physical_index:"+indexUUID)
	if err != nil || resolved.QueryParam != "physical_index:app_logs" {
		t.Fatalf("retry resolved=%+v err=%v", resolved, err)
	}
	if got := indexReqs.Load(); got != 2 {
		t.Fatalf("transient retry indexReqs=%d want 2", got)
	}

	// Concurrent targets waiting on a transient failure retry instead of sharing it.
	indexReqs.Store(0)
	queryReqs.Store(0)
	failIndexOnce.Store(true)
	failDelay.Store(int64(200 * time.Millisecond))
	waiterCfg := cfg
	waiterCfg.Region = "cache-waiter"
	waiterHandler := NewValidateDashboardHandler(srv.Client(), waiterCfg)
	waiterArgs := args
	waiterArgs.DashboardDefinition = benchLogUUIDDashboard(10, indexUUID)
	res, _, err := waiterHandler(context.Background(), &mcp.CallToolRequest{}, waiterArgs)
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	withData := 0
	for _, raw := range report["panels"].([]any) {
		if raw.(map[string]any)["targets"].([]any)[0].(map[string]any)["status"] == "valid_with_data" {
			withData++
		}
	}
	if withData != 9 {
		t.Fatalf("valid_with_data=%d want 9 after one transient index failure: %s", withData, res.Content[0].(*mcp.TextContent).Text)
	}
	if got := indexReqs.Load(); got < 2 {
		t.Fatalf("concurrent waiter indexReqs=%d want >= 2", got)
	}
}

func TestOutcomeFromResult_EquivalenceAndEdgeCases(t *testing.T) {
	cases := []struct {
		name       string
		tool       string
		raw        string
		wantStatus string
		wantErr    string
		wantTotal  int
		wantTrunc  bool
	}{
		{"empty body", "prometheus_range_query", "   ", "execution_error", "empty response body", 0, false},
		{"null payload", "prometheus_range_query", "null", "execution_error", "null payload", 0, false},
		{"malformed json", "prometheus_range_query", `{"status":"success","data":{`, "execution_error", "malformed JSON", 0, false},
		{"prom missing status", "prometheus_range_query", `{"data":{"result":[]}}`, "execution_error", `missing "status":"success"`, 0, false},
		{"prom non-array result", "prometheus_range_query", `{"status":"success","data":{"result":"bad"}}`, "execution_error", `missing "data.result" array`, 0, false},
		{"prom status error invalid", "prometheus_range_query", `{"status":"error","errorType":"bad_data","message":"parse error"}`, "invalid_query", "bad_data", 0, false},
		{"prom error field", "prometheus_instant_query", `{"status":"success","error":"boom"}`, "execution_error", "boom", 0, false},
		{"isError with message", "get_logs", `{"isError":true,"error":null,"message":"failed"}`, "execution_error", "failed", 0, false},
		{"ok false with detail", "get_logs", `{"ok":false,"detail":"denied"}`, "execution_error", "denied", 0, false},
		{"logs null streams", "get_logs", `{"status":"success","data":{"resultType":"streams","result":null}}`, "executed", "", 0, false},
		{"logs key fallback", "get_logs", `{"logs":[{"Body":"a"},{"Body":"b"}],"truncated":true,"total_entries":{"a":42}}`, "executed", "", 42, true},
		{"logs non-array result", "get_logs", `{"logs":123}`, "execution_error", "missing a result array", 0, false},
		{"prom array", "prometheus_instant_query", `[{"metric":{"k":"v"},"value":[1,"2"]}]`, "executed", "", 1, false},
		{"prom large truncated", "prometheus_range_query", `{"status":"success","data":{"result":[{"metric":{},"values":[[1,"1"]]},{"metric":{},"values":[[2,"2"]]},{"metric":{},"values":[[3,"3"]]},{"metric":{},"values":[[4,"4"]]}]}}`, "executed", "", 4, true},
		{"unknown tool fallback", "custom_tool", `{"ok":true}`, "executed", "", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := outcomeFromResult(tc.tool, []byte(tc.raw), "", 5)
			if out.status != tc.wantStatus {
				t.Fatalf("status=%q err=%q want %q", out.status, out.errorText, tc.wantStatus)
			}
			if tc.wantErr != "" && !strings.Contains(out.errorText, tc.wantErr) {
				t.Fatalf("errorText=%q want substring %q", out.errorText, tc.wantErr)
			}
			if tc.wantStatus == "executed" && tc.tool != "custom_tool" {
				ev := boundedEvidence(out.payload)
				if ev["total_count"] != tc.wantTotal || ev["truncated"] != tc.wantTrunc {
					t.Fatalf("evidence=%v want total=%d truncated=%v", ev, tc.wantTotal, tc.wantTrunc)
				}
				if hasData(out.payload) != (tc.wantTotal > 0) {
					t.Fatalf("hasData=%v want %v", hasData(out.payload), tc.wantTotal > 0)
				}
			}
		})
	}
	hugeErr := bytes.Repeat([]byte("a"), 5<<20)
	httpOut := outcomeFromHTTPError("prometheus_range_query", hugeErr, 500, 12)
	if httpOut.status != "execution_error" || !strings.HasPrefix(httpOut.errorText, "HTTP 500: ") || !strings.HasSuffix(httpOut.errorText, "…") {
		t.Fatalf("unexpected httpOut: %+v", httpOut)
	}
	if got := errorTextFromPayload(nil, []byte("  ErRoR: boom")); !strings.HasPrefix(got, "ErRoR:") {
		t.Fatalf("errorTextFromPayload=%q", got)
	}
}

// legacyOutcome is the generic map[string]any decode path that main ran for every
// tool before the raw-row fast path; keys there matched case-sensitively too.
func legacyOutcome(tool string, raw []byte) (string, string) {
	payload, err := parseJSONPayload(raw)
	if err != nil {
		return "execution_error", err.Error()
	}
	if errText := errorTextFromPayload(payload, raw); errText != "" {
		out := classifyErrorOutcome(tool, errText, 0)
		return out.status, out.errorText
	}
	if shapeErr := responseShapeError(tool, payload); shapeErr != "" {
		return "execution_error", shapeErr
	}
	return "executed", ""
}

func TestOutcomeFromResult_EnvelopeKeyCaseMatchesLegacyDecode(t *testing.T) {
	cases := []struct {
		tool string
		raw  string
	}{
		{"prometheus_range_query", `{"Status":"success","data":{"result":[]}}`},
		{"prometheus_range_query", `{"status":"success","Data":{"result":[]}}`},
		{"prometheus_instant_query", `{"status":"success","data":{"Result":[{"metric":{}}]}}`},
		{"prometheus_instant_query", `{"STATUS":"error","errorType":"bad_data"}`},
		{"prometheus_range_query", `{"status":"error","ErrorType":"bad_data","message":"parse error"}`},
		{"prometheus_range_query", `{"status":"success","Error":"boom","data":{"result":[]}}`},
		{"get_logs", `{"Data":{"resultType":"streams","result":null}}`},
		{"get_logs", `{"data":{"ResultType":"streams","result":null}}`},
		{"get_logs", `{"Logs":[{"Body":"a"}]}`},
		{"get_logs", `{"IsError":true,"message":"failed","logs":[]}`},
		{"get_logs", `{"OK":false,"detail":"denied","logs":[]}`},
	}
	for _, tc := range cases {
		t.Run(tc.tool+" "+tc.raw, func(t *testing.T) {
			wantStatus, wantErr := legacyOutcome(tc.tool, []byte(tc.raw))
			out := outcomeFromResult(tc.tool, []byte(tc.raw), "", 0)
			if out.status != wantStatus || out.errorText != wantErr {
				t.Fatalf("got (%q, %q), legacy decode gave (%q, %q)", out.status, out.errorText, wantStatus, wantErr)
			}
		})
	}
}

func TestValidatePreviewSchema_DoesNotMutateCallerMap(t *testing.T) {
	logsPanel := map[string]any{
		"name":   "Logs",
		"layout": map[string]any{"x": float64(0), "y": float64(0), "w": float64(12), "h": float64(4)},
		"visualization": map[string]any{
			"type": "logs",
			"logs_config": map[string]any{
				"columns":    []any{"body"},
				"sort_order": "",
			},
		},
		"queries": []any{map[string]any{
			"name":       "A",
			"type":       "range",
			"query_type": "log_json",
			"telemetry":  "logs",
			"expr":       "[]",
			"legend":     map[string]any{"type": "", "value": ""},
		}},
	}
	sectionPanel := map[string]any{
		"name":          "Section",
		"layout":        nil,
		"queries":       nil,
		"visualization": map[string]any{"type": "section"},
	}
	def := map[string]any{"name": "D", "panels": []any{logsPanel, sectionPanel}}
	before, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if err := validatePreviewPanel(logsPanel); err != nil {
		t.Fatalf("validatePreviewPanel(logs): %v", err)
	}
	if err := validatePreviewPanel(sectionPanel); err != nil {
		t.Fatalf("validatePreviewPanel(section): %v", err)
	}
	if err := validatePreviewDashboard(def); err != nil {
		t.Fatalf("validatePreviewDashboard: %v", err)
	}
	after, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("caller map mutated:\nbefore=%s\nafter=%s", before, after)
	}
	if _, exists := sectionPanel["layout"]; !exists || sectionPanel["layout"] != nil {
		t.Fatalf("layout key was removed from caller panel: %v", sectionPanel)
	}
}
