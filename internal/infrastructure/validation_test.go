package infrastructure

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestInfrastructureValidationPrecedesUpstream(t *testing.T) {
	requestCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requestCount++
		http.Error(w, "upstream must not be called", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	cfg := testResolveConfig(srv.URL)
	cfg.PrometheusReadURL = "https://prom.example/read"
	search := NewSearchInfrastructureEntitiesHandler(srv.Client(), cfg)
	resolve := NewGetInfrastructureContextHandler(srv.Client(), cfg)

	t.Run("invalid search cursor", func(t *testing.T) {
		requestCount = 0
		_, _, err := search(context.Background(), &mcp.CallToolRequest{}, SearchInfrastructureEntitiesArgs{
			EntityType: "host",
			Cursor:     "not-a-cursor",
		})
		if err == nil || !strings.Contains(err.Error(), "invalid cursor") {
			t.Fatalf("got %v", err)
		}
		if requestCount != 0 {
			t.Fatalf("made %d upstream requests, want 0", requestCount)
		}
	})

	invalidSelectors := []struct {
		name       string
		entityType string
		selectors  InfrastructureSelectors
		wantError  string
	}{
		{name: "host without identity", entityType: "host", wantError: "instance, host_id, or host_name"},
		{name: "host with blank identity", entityType: "host", selectors: InfrastructureSelectors{HostName: "  "}, wantError: "instance, host_id, or host_name"},
		{name: "node without cluster", entityType: "k8s_node", selectors: InfrastructureSelectors{Node: "node-1"}, wantError: "cluster"},
		{name: "node without node", entityType: "k8s_node", selectors: InfrastructureSelectors{Cluster: "prod"}, wantError: "node"},
		{name: "pod uid without cluster", entityType: "k8s_pod", selectors: InfrastructureSelectors{UID: "uid-1"}, wantError: "cluster"},
		{name: "pod without identity", entityType: "k8s_pod", selectors: InfrastructureSelectors{Cluster: "prod"}, wantError: "uid or namespace and pod"},
		{name: "pod with partial name", entityType: "k8s_pod", selectors: InfrastructureSelectors{Cluster: "prod", Namespace: "default"}, wantError: "uid or namespace and pod"},
		{name: "pod without namespace", entityType: "k8s_pod", selectors: InfrastructureSelectors{Cluster: "prod", Pod: "web-1"}, wantError: "uid or namespace and pod"},
	}
	for _, tc := range invalidSelectors {
		t.Run(tc.name, func(t *testing.T) {
			requestCount = 0
			_, _, err := resolve(context.Background(), &mcp.CallToolRequest{}, GetInfrastructureContextArgs{
				EntityType: tc.entityType,
				Selectors:  tc.selectors,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("got %v, want error containing %q", err, tc.wantError)
			}
			if requestCount != 0 {
				t.Fatalf("made %d upstream requests, want 0", requestCount)
			}
		})
	}
}

func TestInfrastructureSelectorValidationAcceptsValidShapes(t *testing.T) {
	tests := []struct {
		name       string
		entityType string
		selectors  InfrastructureSelectors
	}{
		{name: "host instance", entityType: "host", selectors: InfrastructureSelectors{Instance: "host:9100"}},
		{name: "host id", entityType: "host", selectors: InfrastructureSelectors{HostID: "i-123"}},
		{name: "host name", entityType: "host", selectors: InfrastructureSelectors{HostName: "web-1"}},
		{name: "node", entityType: "k8s_node", selectors: InfrastructureSelectors{Cluster: "prod", Node: "node-1"}},
		{name: "pod uid", entityType: "k8s_pod", selectors: InfrastructureSelectors{Cluster: "prod", UID: "uid-1"}},
		{name: "pod name", entityType: "k8s_pod", selectors: InfrastructureSelectors{Cluster: "prod", Namespace: "default", Pod: "web-1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := buildResolveRequest(testResolveConfig("http://example.invalid"), GetInfrastructureContextArgs{
				EntityType: tc.entityType,
				Selectors:  tc.selectors,
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
