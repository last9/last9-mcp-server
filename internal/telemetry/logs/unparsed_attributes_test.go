package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func unparsedAttributePipeline(withParse bool, field string) []map[string]interface{} {
	groupField := "attributes['route']"
	if field == "attributes['host']" {
		groupField = field
	}
	pipeline := []map[string]interface{}{}
	if withParse {
		pipeline = append(pipeline, map[string]interface{}{"type": "parse", "parser": "json", "field": "Body"})
	}
	pipeline = append(pipeline, map[string]interface{}{
		"type": "filter",
		"query": map[string]interface{}{"$and": []interface{}{
			map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}},
			map[string]interface{}{"$regex": []interface{}{field, "^[0-9]+(?:\\.[0-9]+)?$"}},
		}},
	})
	return append(pipeline, map[string]interface{}{
		"type":     "window_aggregate",
		"function": map[string]interface{}{"$quantile": []interface{}{0.99, field}},
		"groupby":  map[string]interface{}{groupField: "group"},
		"as":       "p99",
		"window":   []interface{}{"1", "minutes"},
	})
}

func newUnparsedAttributeServer(t *testing.T, discoveryStatus int) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var discoveries, queries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsSeries:
			discoveries.Add(1)
			var request struct {
				Pipeline []map[string]interface{} `json:"pipeline"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode discovery request: %v", err)
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			encoded, _ := json.Marshal(request.Pipeline)
			if !strings.Contains(string(encoded), `ServiceName`) || strings.Contains(string(encoded), `latency_ms`) {
				t.Errorf("discovery pipeline = %s, want only the service scope", encoded)
			}
			if discoveryStatus != http.StatusOK {
				http.Error(w, "unavailable", discoveryStatus)
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout","host":"api-1"}]}`))
		case constants.EndpointLogsQueryRange:
			var request struct {
				Limit    int                      `json:"limit"`
				Pipeline []map[string]interface{} `json:"pipeline"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode logs request: %v", err)
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			isAggregate := false
			for _, stage := range request.Pipeline {
				if stage["type"] == "aggregate" || stage["type"] == "window_aggregate" {
					isAggregate = true
				}
			}
			if !isAggregate {
				_, _ = w.Write([]byte(`{"data":{"resultType":"streams","result":[{"stream":{},"values":[["1","{\"route\":\"/pay\",\"latency_ms\":123}"]] }]}}`))
				return
			}
			queries.Add(1)
			_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, &discoveries, &queries
}

func callUnparsedAttributePipeline(t *testing.T, handler func(context.Context, *mcp.CallToolRequest, GetLogsArgs) (*mcp.CallToolResult, any, error), pipeline []map[string]interface{}) *mcp.CallToolResult {
	t.Helper()
	return callUnparsedAttributePipelineWithContext(t, context.Background(), handler, pipeline)
}

func callUnparsedAttributePipelineWithContext(t *testing.T, ctx context.Context, handler func(context.Context, *mcp.CallToolRequest, GetLogsArgs) (*mcp.CallToolResult, any, error), pipeline []map[string]interface{}) *mcp.CallToolResult {
	t.Helper()
	result, _, err := handler(ctx, &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: pipeline,
		StartTimeISO: "2026-12-02T05:00:00Z",
		EndTimeISO:   "2026-12-02T05:05:00Z",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestGetLogsScopesAttributeDiscoveryCacheByRequestToken(t *testing.T) {
	var discoveries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsSeries:
			discoveries.Add(1)
			if r.Header.Get(constants.HeaderXLast9APIToken) == constants.BearerPrefix+"token-b" {
				_, _ = w.Write([]byte(`{"status":"success","data":[{"latency_ms":"123","route":"/pay"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout","route":"/pay"}]}`))
		case constants.EndpointLogsQueryRange:
			_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cfg := testLogsConfig(server.URL)
	cfg.Datasources = []models.DatasourceInfo{
		{Name: "ds-a", Region: "region-a", ClusterID: "cluster-a"},
		{Name: "ds-b", Region: "region-b", ClusterID: "cluster-b"},
	}
	handler := NewGetLogsHandler(server.Client(), cfg)
	pipeline := unparsedAttributePipeline(false, "attributes['latency_ms']")

	first := callUnparsedAttributePipelineWithContext(t, auth.WithRequestToken(context.Background(), "token-a"), handler, pipeline)
	if !first.IsError {
		t.Fatalf("first token result IsError = false, want rejection: %#v", first)
	}
	second := callUnparsedAttributePipelineWithContext(t, auth.WithRequestToken(context.Background(), "token-b"), handler, pipeline)
	if second.IsError {
		t.Fatalf("second token reused first token's discovery after %d discovery requests: %#v", discoveries.Load(), second)
	}
	if got := discoveries.Load(); got != 2 {
		t.Errorf("discovery requests = %d, want 2 for distinct request tokens", got)
	}
}

func TestGetLogsScopesAttributeDiscoveryCacheByRegion(t *testing.T) {
	var discoveries atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsSeries:
			discoveries.Add(1)
			if r.URL.Query().Get("region") == "region-b" {
				_, _ = w.Write([]byte(`{"status":"success","data":[{"latency_ms":"123","route":"/pay"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout","route":"/pay"}]}`))
		case constants.EndpointLogsQueryRange:
			_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	cfg := testLogsConfig(server.URL)
	cfg.Datasources = []models.DatasourceInfo{
		{Name: "ds-a", Region: "region-a", ClusterID: "cluster-a"},
		{Name: "ds-b", Region: "region-b", ClusterID: "cluster-b"},
	}
	handler := NewGetLogsHandler(server.Client(), cfg)
	pipeline := unparsedAttributePipeline(false, "attributes['latency_ms']")

	first, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: pipeline,
		StartTimeISO: "2026-12-02T05:00:00Z",
		EndTimeISO:   "2026-12-02T05:05:00Z",
		Region:       "region-a",
	})
	if err != nil {
		t.Fatalf("first handler call returned error: %v", err)
	}
	if !first.IsError {
		t.Fatalf("region A result IsError = false, want rejection: %#v", first)
	}
	second, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: pipeline,
		StartTimeISO: "2026-12-02T05:00:00Z",
		EndTimeISO:   "2026-12-02T05:05:00Z",
		Region:       "region-b",
	})
	if err != nil {
		t.Fatalf("second handler call returned error: %v", err)
	}
	if second.IsError {
		t.Fatalf("region B reused region A discovery after %d discovery requests: %#v", discoveries.Load(), second)
	}
	if got := discoveries.Load(); got != 2 {
		t.Errorf("discovery requests = %d, want 2 for distinct regions", got)
	}
}

func TestGetLogsDoesNotNarrowAttributeDiscoveryForOptionalServiceFilters(t *testing.T) {
	tests := map[string]map[string]interface{}{
		"negated": {"$not": map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}},
		"multiple": {"$or": []interface{}{
			map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}},
			map[string]interface{}{"$eq": []interface{}{"ServiceName", "payments"}},
		}},
	}
	for name, serviceFilter := range tests {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case constants.EndpointLogsSeries:
					var request struct {
						Pipeline []map[string]interface{} `json:"pipeline"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Errorf("decode discovery request: %v", err)
						http.Error(w, "bad request", http.StatusBadRequest)
						return
					}
					if len(request.Pipeline) != 0 {
						t.Errorf("discovery pipeline = %#v, want no service scope", request.Pipeline)
					}
					_, _ = w.Write([]byte(`{"status":"success","data":[{"host":"api-1"}]}`))
				case constants.EndpointLogsQueryRange:
					_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[]}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			pipeline := unparsedAttributePipeline(false, "attributes['host']")
			pipeline[0]["query"] = map[string]interface{}{"$and": []interface{}{
				serviceFilter,
				map[string]interface{}{"$regex": []interface{}{"attributes['host']", "^[0-9]+(?:\\.[0-9]+)?$"}},
			}}

			result := callUnparsedAttributePipeline(t, NewGetLogsHandler(server.Client(), testLogsConfig(server.URL)), pipeline)
			if result.IsError {
				t.Fatalf("unexpected tool error: %#v", result)
			}
		})
	}
}

func TestGetLogsRejectsUnparsedBodyAttributes(t *testing.T) {
	server, discoveries, queries := newUnparsedAttributeServer(t, http.StatusOK)
	cfg := testLogsConfig(server.URL)
	cfg.Datasources = []models.DatasourceInfo{
		{Name: "ds-a", Region: "region-a", ClusterID: "cluster-a"},
		{Name: "ds-b", Region: "region-b", ClusterID: "cluster-b"},
	}
	handler := NewGetLogsHandler(server.Client(), cfg)

	result := callUnparsedAttributePipeline(t, handler, unparsedAttributePipeline(false, "attributes['latency_ms']"))
	if !result.IsError {
		t.Fatalf("result IsError = false, want recoverable tool error: %#v", result)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"attributes['latency_ms']", "body-derived", `{"type":"parse","parser":"json","field":"Body"}`, "get_log_attributes_for_pipeline"} {
		if !strings.Contains(text, want) {
			t.Errorf("error missing %q: %s", want, text)
		}
	}
	if got := queries.Load(); got != 0 {
		t.Errorf("real query requests = %d, want 0", got)
	}

	callUnparsedAttributePipeline(t, handler, unparsedAttributePipeline(false, "attributes['route']"))
	if got := discoveries.Load(); got != 1 {
		t.Errorf("discovery requests = %d, want 1 for the cached scope", got)
	}
}

func TestGetLogsAllowsAttributesProducedByEarlierParse(t *testing.T) {
	server, discoveries, queries := newUnparsedAttributeServer(t, http.StatusOK)
	result := callUnparsedAttributePipeline(t, NewGetLogsHandler(server.Client(), testLogsConfig(server.URL)), unparsedAttributePipeline(true, "attributes['latency_ms']"))
	if result.IsError {
		t.Fatalf("unexpected tool error: %#v", result)
	}
	if got := discoveries.Load(); got != 0 {
		t.Errorf("discovery requests = %d, want 0", got)
	}
	if got := queries.Load(); got != 1 {
		t.Errorf("real query requests = %d, want 1", got)
	}
}

func TestGetLogsAllowsIndexedAttributeWithoutParse(t *testing.T) {
	server, _, queries := newUnparsedAttributeServer(t, http.StatusOK)
	result := callUnparsedAttributePipeline(t, NewGetLogsHandler(server.Client(), testLogsConfig(server.URL)), unparsedAttributePipeline(false, "attributes['host']"))
	if result.IsError {
		t.Fatalf("unexpected tool error: %#v", result)
	}
	if got := queries.Load(); got != 1 {
		t.Errorf("real query requests = %d, want 1", got)
	}
}

func TestGetLogsAllowsQueryWhenAttributeDiscoveryFails(t *testing.T) {
	server, _, queries := newUnparsedAttributeServer(t, http.StatusServiceUnavailable)
	result := callUnparsedAttributePipeline(t, NewGetLogsHandler(server.Client(), testLogsConfig(server.URL)), unparsedAttributePipeline(false, "attributes['latency_ms']"))
	if result.IsError {
		t.Fatalf("unexpected tool error: %#v", result)
	}
	if got := queries.Load(); got != 1 {
		t.Errorf("real query requests = %d, want 1", got)
	}
}

func TestDiscoverLogAttributesCancelsBodySamplingWhenSeriesFails(t *testing.T) {
	var inFlight atomic.Int32
	started := make(chan struct{})
	canceled := make(chan struct{})
	client := &http.Client{Transport: logsRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == constants.EndpointLogsSeries {
			<-started
			return jsonResponse(http.StatusServiceUnavailable, `{}`), nil
		}
		inFlight.Add(1)
		defer inFlight.Add(-1)
		close(started)
		<-r.Context().Done()
		close(canceled)
		return nil, r.Context().Err()
	})}

	_, _, err := discoverLogAttributes(context.Background(), client, testLogsConfig("http://example.com"), nil, 1700000000, 1700000600, "", url.Values{}, nil)
	if err == nil {
		t.Fatal("expected the series failure to surface")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("body sampling context was not canceled before return")
	}
	if got := inFlight.Load(); got != 0 {
		t.Fatalf("body sampling requests still in flight after return = %d, want 0", got)
	}
}

type discoveryRecorder struct {
	mu           sync.Mutex
	seriesCalls  atomic.Int32
	sampleCalls  atomic.Int32
	queryCalls   atomic.Int32
	windows      []int64
	sampleRanges []int64
}

func newDiscoveryRoundTripper(delay time.Duration, rec *discoveryRecorder, bodyFn func(*http.Request) (int, string)) *http.Client {
	return &http.Client{Transport: logsRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case constants.EndpointLogsSeries:
			rec.seriesCalls.Add(1)
			startSec, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
			endSec, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
			rec.mu.Lock()
			rec.windows = append(rec.windows, endSec-startSec)
			rec.mu.Unlock()
			if delay > 0 {
				time.Sleep(delay)
			}
			if bodyFn != nil {
				code, payload := bodyFn(r)
				return jsonResponse(code, payload), nil
			}
			return jsonResponse(http.StatusOK, `{"status":"success","data":[{"service":"checkout","host":"api-1"}]}`), nil
		case constants.EndpointLogsQueryRange:
			var req struct {
				Pipeline []map[string]interface{} `json:"pipeline"`
				Start    int64                    `json:"start"`
				End      int64                    `json:"end"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			isAggregate := false
			for _, stage := range req.Pipeline {
				if stage["type"] == "aggregate" || stage["type"] == "window_aggregate" {
					isAggregate = true
				}
			}
			if !isAggregate {
				rec.sampleCalls.Add(1)
				startSec, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
				endSec, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
				if startSec == 0 && endSec == 0 && req.End > req.Start {
					startSec, endSec = req.Start/1000, req.End/1000
				}
				rec.mu.Lock()
				rec.sampleRanges = append(rec.sampleRanges, endSec-startSec)
				rec.mu.Unlock()
				if delay > 0 {
					time.Sleep(delay)
				}
				return jsonResponse(http.StatusOK, `{"data":{"resultType":"streams","result":[{"stream":{},"values":[["1","{\"route\":\"/pay\",\"latency_ms\":123}"]]}]}}`), nil
			}
			rec.queryCalls.Add(1)
			return jsonResponse(http.StatusOK, `{"data":{"resultType":"matrix","result":[]}}`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{}`), nil
		}
	})}
}

func TestGetLogsAttributeDiscoveryCacheLookback60m(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	const calls = 10
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(100*time.Millisecond, rec, nil)
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['host']")
	base := time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC)

	start := time.Now()
	for i := 0; i < calls; i++ {
		t.Setenv(utils.FakeNowEnv, base.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
		if _, err := utils.InitClock(); err != nil {
			t.Fatalf("InitClock: %v", err)
		}
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
			LogjsonQuery:    pipeline,
			LookbackMinutes: 60,
		})
		if err != nil {
			t.Fatalf("call %d error: %v", i, err)
		}
		if res.IsError {
			t.Fatalf("call %d unexpected IsError: %#v", i, res)
		}
	}
	elapsed := time.Since(start)
	series := rec.seriesCalls.Load()
	samples := rec.sampleCalls.Load()
	hits := calls - int(series)
	t.Logf("lookback_60m_10x_1s: series=%d sample=%d discovery_http=%d hits=%d/%d elapsed=%s", series, samples, series+samples, hits, calls, elapsed.Round(time.Millisecond))
	if series != 1 {
		t.Errorf("series discovery calls = %d, want 1", series)
	}
	if samples != 1 {
		t.Errorf("body sample discovery calls = %d, want 1", samples)
	}
}

func TestGetLogsAttributeDiscoveryCacheCrossesMinuteBoundary(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	const calls = 10
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, nil)
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['host']")
	base := time.Date(2026, 12, 2, 5, 0, 55, 0, time.UTC)

	for i := 0; i < calls; i++ {
		t.Setenv(utils.FakeNowEnv, base.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
		if _, err := utils.InitClock(); err != nil {
			t.Fatalf("InitClock: %v", err)
		}
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
			LogjsonQuery:    pipeline,
			LookbackMinutes: 60,
		})
		if err != nil || res.IsError {
			t.Fatalf("call %d failed: err=%v res=%#v", i, err, res)
		}
	}
	series := rec.seriesCalls.Load()
	t.Logf("lookback_60m_cross_minute: series=%d hits=%d/%d", series, calls-int(series), calls)
	if series != 2 {
		t.Errorf("series discovery calls across one minute boundary = %d, want 2", series)
	}
}

func TestGetLogsAttributeDiscoveryCapsWideWindow(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	t.Setenv(utils.FakeNowEnv, "2026-12-02T05:00:00Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatalf("InitClock: %v", err)
	}
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, nil)
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['host']")

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery:    pipeline,
		LookbackMinutes: 1440,
	})
	if err != nil || res.IsError {
		t.Fatalf("24h call failed: err=%v res=%#v", err, res)
	}
	wantWindow := int64(utils.MaxLogAttributeLookbackMinutes * 60)
	rec.mu.Lock()
	seriesWin := append([]int64(nil), rec.windows...)
	sampleWin := append([]int64(nil), rec.sampleRanges...)
	rec.mu.Unlock()
	t.Logf("wide_24h_window: series_window_sec=%v sample_window_sec=%v want=%d", seriesWin, sampleWin, wantWindow)
	if len(seriesWin) != 1 || seriesWin[0] != wantWindow {
		t.Errorf("series discovery window = %v, want [%d]", seriesWin, wantWindow)
	}
	if len(sampleWin) != 1 || sampleWin[0] != wantWindow {
		t.Errorf("body sample window = %v, want [%d]", sampleWin, wantWindow)
	}
}

func TestGetLogsAttributeDiscoveryConfirmsMissAcrossFullWideWindow(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	t.Setenv(utils.FakeNowEnv, "2026-12-02T05:00:00Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatalf("InitClock: %v", err)
	}
	maxWindowSec := int64(utils.MaxLogAttributeLookbackMinutes * 60)
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, func(r *http.Request) (int, string) {
		startSec, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		endSec, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		if endSec-startSec > maxWindowSec {
			return http.StatusOK, `{"status":"success","data":[{"service":"checkout","route":"/pay","error_code":"E42"}]}`
		}
		return http.StatusOK, `{"status":"success","data":[{"service":"checkout","route":"/pay"}]}`
	})
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['error_code']")

	for i := 0; i < 2; i++ {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
			LogjsonQuery:    pipeline,
			LookbackMinutes: 1440,
		})
		if err != nil {
			t.Fatalf("call %d error: %v", i, err)
		}
		if res.IsError {
			t.Fatalf("call %d rejected a field present earlier in the 24h window: %#v", i, res)
		}
	}
	rec.mu.Lock()
	windows := append([]int64(nil), rec.windows...)
	rec.mu.Unlock()
	if want := []int64{maxWindowSec, 1440 * 60}; len(windows) != len(want) || windows[0] != want[0] || windows[1] != want[1] {
		t.Errorf("series discovery windows = %v, want %v (capped, then full window once, then cached)", windows, want)
	}
	if got := rec.queryCalls.Load(); got != 2 {
		t.Errorf("real query requests = %d, want 2", got)
	}
}

func TestGetLogsAttributeDiscoveryRejectsFieldMissingFromFullWideWindow(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	t.Setenv(utils.FakeNowEnv, "2026-12-02T05:00:00Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatalf("InitClock: %v", err)
	}
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, nil)
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery:    unparsedAttributePipeline(false, "attributes['latency_ms']"),
		LookbackMinutes: 1440,
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("result IsError = false, want rejection for a field absent from the full window: %#v", res)
	}
	if got := rec.seriesCalls.Load(); got != 2 {
		t.Errorf("series discovery calls = %d, want 2 (capped, then full window)", got)
	}
	if got := rec.queryCalls.Load(); got != 0 {
		t.Errorf("real query requests = %d, want 0", got)
	}
}

func TestGetLogsAttributeDiscoveryRechecksMissFromNearbyBucketedWindow(t *testing.T) {
	fieldSeenAtSec := time.Date(2026, 12, 2, 10, 30, 10, 0, time.UTC).Unix()
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, func(r *http.Request) (int, string) {
		endSec, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)

		if endSec >= fieldSeenAtSec {
			return http.StatusOK, `{"status":"success","data":[{"service":"checkout","route":"/pay","error_code":"E42"}]}`
		}
		return http.StatusOK, `{"status":"success","data":[{"service":"checkout","route":"/pay"}]}`
	})
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['error_code']")

	windows := []struct {
		start, end string
		wantError  bool
	}{
		{"2026-12-02T10:00:00Z", "2026-12-02T10:30:00Z", true},
		{"2026-12-02T10:00:30Z", "2026-12-02T10:30:59Z", false},
		{"2026-12-02T10:00:30Z", "2026-12-02T10:30:59Z", false},
	}
	for i, w := range windows {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
			LogjsonQuery: pipeline,
			StartTimeISO: w.start,
			EndTimeISO:   w.end,
		})
		if err != nil {
			t.Fatalf("call %d error: %v", i, err)
		}
		if res.IsError != w.wantError {
			t.Fatalf("call %d (%s-%s) IsError = %v, want %v: %#v", i, w.start, w.end, res.IsError, w.wantError, res)
		}
	}
	if got := rec.seriesCalls.Load(); got != 2 {
		t.Errorf("series discovery calls = %d, want 2 (first window, exact recheck of the second, then cached)", got)
	}
}

func TestGetLogsAttributeDiscoveryClampsFutureEndToNow(t *testing.T) {
	t.Cleanup(func() { t.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	t.Setenv(utils.FakeNowEnv, "2026-12-02T05:00:00Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatalf("InitClock: %v", err)
	}
	nowSec := utils.Now().Unix()
	var futureEnds atomic.Int32
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, func(r *http.Request) (int, string) {
		endSec, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		if endSec > nowSec {
			futureEnds.Add(1)
		}
		return http.StatusOK, `{"status":"success","data":[{"service":"checkout","host":"api-1"}]}`
	})
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))

	tests := []struct {
		name, field, start, end string
		wantError               bool
		wantWindows             []int64
	}{
		{"known field", "attributes['host']", "2026-12-02T04:30:00Z", "2026-12-02T06:00:00Z", false, []int64{1800}},
		{"unknown field rejected from the clamped window", "attributes['missing']", "2026-12-02T04:30:00Z", "2026-12-02T06:00:00Z", true, nil},
		{"window wholly in the future skips discovery", "attributes['missing']", "2026-12-02T05:30:00Z", "2026-12-02T06:00:00Z", false, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec.mu.Lock()
			rec.windows = nil
			rec.mu.Unlock()
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery: unparsedAttributePipeline(false, tc.field),
				StartTimeISO: tc.start,
				EndTimeISO:   tc.end,
			})
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if res.IsError != tc.wantError {
				t.Fatalf("IsError = %v, want %v: %#v", res.IsError, tc.wantError, res)
			}
			rec.mu.Lock()
			windows := append([]int64(nil), rec.windows...)
			rec.mu.Unlock()
			if !slices.Equal(windows, tc.wantWindows) {
				t.Errorf("series discovery windows = %v, want %v", windows, tc.wantWindows)
			}
		})
	}
	if got := futureEnds.Load(); got != 0 {
		t.Errorf("discovery requests with an end after now = %d, want 0", got)
	}
}

func TestGetLogsAttributeDiscoveryPreservesShortExplicitWindows(t *testing.T) {
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, nil)
	handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
	pipeline := unparsedAttributePipeline(false, "attributes['host']")

	windows := [][2]string{
		{"2026-12-02T05:00:10Z", "2026-12-02T05:00:40Z"},
		{"2026-12-02T05:00:40Z", "2026-12-02T05:01:10Z"},
	}
	for i, w := range windows {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
			LogjsonQuery: pipeline,
			StartTimeISO: w[0],
			EndTimeISO:   w[1],
		})
		if err != nil || res.IsError {
			t.Fatalf("short window %d failed: err=%v res=%#v", i, err, res)
		}
	}
	if got := rec.seriesCalls.Load(); got != 2 {
		t.Errorf("series discovery calls for distinct 30s windows = %d, want 2", got)
	}
}

func TestAttributeDiscoveryWindowBoundaries(t *testing.T) {
	tests := []struct {
		name                     string
		startSec, endSec         int64
		wantCappedStart          int64
		wantKeyStart, wantKeyEnd int64
		wantCappedKeyStart       int64
	}{
		{
			name: "119s window stays exact", startSec: 1796187610, endSec: 1796187729,
			wantCappedStart: 1796187610, wantKeyStart: 1796187610, wantKeyEnd: 1796187729, wantCappedKeyStart: 1796187610,
		},
		{
			name: "120s window buckets to 1m", startSec: 1796187610, endSec: 1796187730,
			wantCappedStart: 1796187610, wantKeyStart: 1796187600, wantKeyEnd: 1796187720, wantCappedKeyStart: 1796187600,
		},
		{
			name: "24h window caps to 60m, both windows bucket to 1m", startSec: 1796101215, endSec: 1796187615,
			wantCappedStart: 1796184015, wantKeyStart: 1796101200, wantKeyEnd: 1796187600, wantCappedKeyStart: 1796184000,
		},
		{
			name: "inverted window stays untouched", startSec: 1796187700, endSec: 1796187600,
			wantCappedStart: 1796187700, wantKeyStart: 1796187700, wantKeyEnd: 1796187600, wantCappedKeyStart: 1796187700,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cappedStart := cappedAttributeDiscoveryStart(tc.startSec, tc.endSec)
			keyStart, keyEnd := attributeDiscoveryKeyWindow(tc.startSec, tc.endSec)
			cappedKeyStart, cappedKeyEnd := attributeDiscoveryKeyWindow(cappedStart, tc.endSec)
			if cappedStart != tc.wantCappedStart || keyStart != tc.wantKeyStart || keyEnd != tc.wantKeyEnd || cappedKeyStart != tc.wantCappedKeyStart || cappedKeyEnd != tc.wantKeyEnd {
				t.Errorf("got capped=%d key=(%d, %d) cappedKey=(%d, %d), want capped=%d key=(%d, %d) cappedKey=(%d, %d)",
					cappedStart, keyStart, keyEnd, cappedKeyStart, cappedKeyEnd,
					tc.wantCappedStart, tc.wantKeyStart, tc.wantKeyEnd, tc.wantCappedKeyStart, tc.wantKeyEnd)
			}
		})
	}
}

func TestGetLogsAttributeDiscoveryIsolationAndAccuracyInMemory(t *testing.T) {
	rec := &discoveryRecorder{}
	client := newDiscoveryRoundTripper(0, rec, func(r *http.Request) (int, string) {
		if r.Header.Get(constants.HeaderXLast9APIToken) == constants.BearerPrefix+"token-b" || r.URL.Query().Get("region") == "region-b" || r.URL.Query().Get("index") == "physical_index:alt" {
			return http.StatusOK, `{"status":"success","data":[{"latency_ms":"123","route":"/pay"}]}`
		}
		return http.StatusOK, `{"status":"success","data":[{"service":"checkout","host":"api-1"}]}`
	})
	cfg := testLogsConfig("http://example.com")
	cfg.Datasources = []models.DatasourceInfo{
		{Name: "ds-a", Region: "region-a", ClusterID: "cluster-a"},
		{Name: "ds-b", Region: "region-b", ClusterID: "cluster-b"},
	}
	handler := NewGetLogsHandler(client, cfg)
	bodyPipeline := unparsedAttributePipeline(false, "attributes['latency_ms']")

	// Token isolation + body-derived warning accuracy.
	first := callUnparsedAttributePipelineWithContext(t, auth.WithRequestToken(context.Background(), "token-a"), handler, bodyPipeline)
	if !first.IsError {
		t.Fatalf("token-a want IsError for unparsed body field, got %#v", first)
	}
	if text := first.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "body-derived") {
		t.Fatalf("expected body-derived warning, got %s", text)
	}
	second := callUnparsedAttributePipelineWithContext(t, auth.WithRequestToken(context.Background(), "token-b"), handler, bodyPipeline)
	if second.IsError {
		t.Fatalf("token-b reused token-a cache: %#v", second)
	}

	// Region isolation.
	regA, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: bodyPipeline, StartTimeISO: "2026-12-02T05:00:00Z", EndTimeISO: "2026-12-02T05:05:00Z", Region: "region-a",
	})
	if err != nil || !regA.IsError {
		t.Fatalf("region-a want IsError, err=%v res=%#v", err, regA)
	}
	regB, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: bodyPipeline, StartTimeISO: "2026-12-02T05:00:00Z", EndTimeISO: "2026-12-02T05:05:00Z", Region: "region-b",
	})
	if err != nil || regB.IsError {
		t.Fatalf("region-b reused region-a cache: err=%v res=%#v", err, regB)
	}

	// Index isolation (unit check directly on cache to avoid index settings lookup).
	cache := newAttributeDiscoveryCache()
	checkDefault := unparsedAttributeCheck{client: client, cfg: cfg, stages: bodyPipeline, startMs: 1796187600000, endMs: 1796187900000}
	if res := cache.check(context.Background(), checkDefault); res == nil || !res.IsError {
		t.Fatalf("default index want IsError, got %#v", res)
	}
	checkAlt := checkDefault
	checkAlt.index = "physical_index:alt"
	if res := cache.check(context.Background(), checkAlt); res != nil {
		t.Fatalf("alt index reused default index cache: %#v", res)
	}
}

func BenchmarkGetLogsUnparsedAttributeCacheLookback60m(b *testing.B) {
	b.Cleanup(func() { b.Setenv(utils.FakeNowEnv, ""); _, _ = utils.InitClock() })
	const calls = 10
	base := time.Date(2026, 12, 2, 5, 0, 0, 0, time.UTC)
	pipeline := unparsedAttributePipeline(false, "attributes['host']")

	var totalSeries, totalSamples int64
	b.ResetTimer()
	for iter := 0; iter < b.N; iter++ {
		rec := &discoveryRecorder{}
		client := newDiscoveryRoundTripper(100*time.Millisecond, rec, nil)
		handler := NewGetLogsHandler(client, testLogsConfig("http://example.com"))
		for i := 0; i < calls; i++ {
			b.Setenv(utils.FakeNowEnv, base.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
			if _, err := utils.InitClock(); err != nil {
				b.Fatalf("InitClock: %v", err)
			}
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery:    pipeline,
				LookbackMinutes: 60,
			})
			if err != nil || res.IsError {
				b.Fatalf("call %d failed: err=%v res=%#v", i, err, res)
			}
		}
		totalSeries += int64(rec.seriesCalls.Load())
		totalSamples += int64(rec.sampleCalls.Load())
	}
	b.StopTimer()
	b.ReportMetric(float64(totalSeries)/float64(b.N), "series_calls/op")
	b.ReportMetric(float64(totalSeries+totalSamples)/float64(b.N), "discovery_http/op")
	b.ReportMetric(float64(calls*int64(b.N)-totalSeries)/float64(b.N), "cache_hits/op")
}
