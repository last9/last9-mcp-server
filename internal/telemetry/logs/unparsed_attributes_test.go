package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"last9-mcp/internal/constants"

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
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: pipeline,
		StartTimeISO: "2026-12-02T05:00:00Z",
		EndTimeISO:   "2026-12-02T05:05:00Z",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestGetLogsRejectsUnparsedBodyAttributes(t *testing.T) {
	server, discoveries, queries := newUnparsedAttributeServer(t, http.StatusOK)
	handler := NewGetLogsHandler(server.Client(), testLogsConfig(server.URL))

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
