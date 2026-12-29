package apm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func assertQuantileSubqueries(t *testing.T, name string, queries []string) {
	t.Helper()
	found := 0
	for _, q := range queries {
		if !strings.Contains(q, "quantile_over_time(") {
			continue
		}
		found++
		if !strings.Contains(q, ":1m])") {
			t.Errorf("%s: quantile_over_time query must use a subquery [...:1m] outside sum by (...): %s", name, q)
		}
		if strings.Contains(q, "} [") || strings.Contains(q, "}[") {
			t.Errorf("%s: quantile_over_time query must not place a range selector directly inside sum by (...): %s", name, q)
		}
	}
	if found == 0 {
		t.Fatalf("%s: expected at least one quantile_over_time query", name)
	}
}

func capturePromQueries(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Query != "" {
			mu.Lock()
			queries = append(queries, body.Query)
			mu.Unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	}))
	t.Cleanup(server.Close)
	return server, &queries
}

func TestQuantileOverTimeUsesSubqueryAcrossAPMHandlers(t *testing.T) {
	t.Run("get_service_operations_summary", func(t *testing.T) {
		server, queries := capturePromQueries(t)
		h := NewServiceOperationsSummaryHandler(server.Client(), testDBConfig(server.URL))
		_, _, err := h(context.Background(), &mcp.CallToolRequest{}, ServiceOperationsSummaryArgs{
			ServiceName:     "checkout-api",
			Env:             ".*",
			LookbackMinutes: 60,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertQuantileSubqueries(t, "get_service_operations_summary", *queries)
	})

	t.Run("get_service_dependency_graph", func(t *testing.T) {
		server, queries := capturePromQueries(t)
		h := NewServiceDependencyGraphHandler(server.Client(), testDBConfig(server.URL))
		_, _, err := h(context.Background(), &mcp.CallToolRequest{}, ServiceDependencyGraphArgs{
			ServiceName:     "checkout-api",
			Env:             ".*",
			LookbackMinutes: 60,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertQuantileSubqueries(t, "get_service_dependency_graph", *queries)
	})

	t.Run("get_service_performance_details", func(t *testing.T) {
		server, queries := capturePromQueries(t)
		h := NewServicePerformanceDetailsHandler(server.Client(), testDBConfig(server.URL))
		_, _, err := h(context.Background(), &mcp.CallToolRequest{}, ServicePerformanceDetailsArgs{
			ServiceName:     "checkout-api",
			Env:             ".*",
			LookbackMinutes: 60,
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertQuantileSubqueries(t, "get_service_performance_details", *queries)
	})
}
