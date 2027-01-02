package infra

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testInfraConfig(serverURL string) models.Config {
	return models.Config{
		APIBaseURL:        serverURL,
		PrometheusReadURL: serverURL,
		OrgSlug:           "acme",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestGetKubernetesWorkloadsHandler_SortsUnhealthyAndFilters(t *testing.T) {
	var (
		mu      sync.Mutex
		queries []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		queries = append(queries, body.Query)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Query, "kube_pod_status_phase") {
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "api-1", "phase": "Running"}, "value": []any{float64(1700000000), "1"}},
				map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "worker-1", "phase": "Pending"}, "value": []any{float64(1700000000), "1"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode([]any{
			map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "api-1"}, "value": []any{float64(1700000000), "0"}},
			map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "worker-1"}, "value": []any{float64(1700000000), "3"}},
		})
	}))
	defer srv.Close()

	handler := NewGetKubernetesWorkloadsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{
		Cluster:   "c1",
		Namespace: "prod",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	var out struct {
		Count     int                  `json:"count"`
		Workloads []KubernetesWorkload `json:"workloads"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Count != 2 || len(out.Workloads) != 2 {
		t.Fatalf("expected 2 workloads, got %+v", out)
	}
	if out.Workloads[0].Pod != "worker-1" || out.Workloads[0].Phase != "Pending" {
		t.Fatalf("expected Pending worker-1 first, got %+v", out.Workloads[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 2 {
		t.Fatalf("expected 2 prom queries, got %d", len(queries))
	}
}

func TestGetKubernetesWorkloadsHandler_DistinguishesMissingRestartsFromZero(t *testing.T) {
	restartSample := func(value string) []any {
		return []any{
			map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "api-1"}, "value": []any{float64(1700000000), value}},
		}
	}
	cases := []struct {
		name         string
		restarts     []any
		wantRestarts *float64
	}{
		{name: "no restart sample", restarts: []any{}},
		{name: "non-finite restart sample", restarts: restartSample("NaN")},
		{name: "zero restart sample", restarts: restartSample("0"), wantRestarts: new(float64)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Query string `json:"query"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(body.Query, "kube_pod_status_phase") {
					_ = json.NewEncoder(w).Encode([]any{
						map[string]any{"metric": map[string]string{"cluster": "c1", "namespace": "prod", "pod": "api-1", "phase": "Running"}, "value": []any{float64(1700000000), "1"}},
					})
					return
				}
				_ = json.NewEncoder(w).Encode(tc.restarts)
			}))
			defer srv.Close()

			handler := NewGetKubernetesWorkloadsHandler(srv.Client(), testInfraConfig(srv.URL))
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{})
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}

			var out struct {
				Workloads []map[string]any `json:"workloads"`
			}
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(out.Workloads) != 1 {
				t.Fatalf("expected 1 workload, got %+v", out.Workloads)
			}
			got, present := out.Workloads[0]["restarts"]
			if tc.wantRestarts == nil {
				if present {
					t.Fatalf("restarts = %v, want omitted when no valid sample exists", got)
				}
				return
			}
			if !present || got != *tc.wantRestarts {
				t.Fatalf("restarts = %v (present=%v), want %v", got, present, *tc.wantRestarts)
			}
		})
	}
}

// Pods sharing a namespace and name in two clusters stay separate rows, and
// ties break on cluster so the order doesn't follow map iteration.
func TestGetKubernetesWorkloadsHandler_KeepsClustersSeparateInStableOrder(t *testing.T) {
	series := func(cluster, phase, value string) map[string]any {
		metric := map[string]string{"cluster": cluster, "namespace": "prod", "pod": "api-1"}
		if phase != "" {
			metric["phase"] = phase
		}
		return map[string]any{"metric": metric, "value": []any{float64(1700000000), value}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Query, "kube_pod_status_phase") {
			_ = json.NewEncoder(w).Encode([]any{series("b", "Running", "1"), series("a", "Running", "1")})
			return
		}
		_ = json.NewEncoder(w).Encode([]any{series("b", "", "2"), series("a", "", "2")})
	}))
	defer srv.Close()

	handler := NewGetKubernetesWorkloadsHandler(srv.Client(), testInfraConfig(srv.URL))
	for i := range 20 {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var out struct {
			Count     int                  `json:"count"`
			Workloads []KubernetesWorkload `json:"workloads"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if out.Count != 2 || len(out.Workloads) != 2 {
			t.Fatalf("expected 2 workloads, got %+v", out.Workloads)
		}
		for j, cluster := range []string{"a", "b"} {
			w := out.Workloads[j]
			if w.Cluster != cluster || w.Restarts == nil || *w.Restarts != 2 {
				t.Fatalf("call %d: workloads[%d] = %+v, want cluster %s with 2 restarts", i, j, w, cluster)
			}
		}
	}
}
