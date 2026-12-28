package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"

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
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout"}]}`))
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
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout"}]}`))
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

	_, err := discoverLogAttributes(context.Background(), client, testLogsConfig("http://example.com"), nil, 1700000000, 1700000600, "", url.Values{})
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
