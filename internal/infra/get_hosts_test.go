package infra

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetHostsHandler_MergesMetricsAndSortsByCPU(t *testing.T) {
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
		switch {
		case strings.Contains(body.Query, "node_uname_info"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"metric": map[string]string{"instance": "10.0.0.1:9100", "nodename": "ip-10-0-0-1", "cluster": "prod", "sysname": "Linux"}, "value": []any{float64(1700000000), "1"}},
				map[string]any{"metric": map[string]string{"instance": "10.0.0.2:9100", "nodename": "ip-10-0-0-2", "cluster": "prod", "sysname": "Linux"}, "value": []any{float64(1700000000), "1"}},
			})
		case strings.Contains(body.Query, "node_cpu_seconds_total"):
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"metric": map[string]string{"instance": "10.0.0.1:9100", "cluster": "prod"}, "value": []any{float64(1700000000), "18.5"}},
				map[string]any{"metric": map[string]string{"instance": "10.0.0.2:9100", "cluster": "prod"}, "value": []any{float64(1700000000), "82.1"}},
			})
		default:
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"metric": map[string]string{"instance": "10.0.0.1:9100", "cluster": "prod"}, "value": []any{float64(1700000000), "42.0"}},
				map[string]any{"metric": map[string]string{"instance": "10.0.0.2:9100", "cluster": "prod"}, "value": []any{float64(1700000000), "67.5"}},
			})
		}
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{Cluster: "prod"})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	var out struct {
		Count int           `json:"count"`
		Hosts []HostSummary `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Count != 2 || len(out.Hosts) != 2 {
		t.Fatalf("expected 2 hosts, got %+v", out)
	}
	if out.Hosts[0].Host != "ip-10-0-0-2" || out.Hosts[0].CPUPercent == nil || *out.Hosts[0].CPUPercent < 80 {
		t.Fatalf("expected ip-10-0-0-2 sorted first by CPU, got %+v", out.Hosts[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 3 {
		t.Fatalf("expected 3 prom queries, got %d", len(queries))
	}
}

// Prometheus returns "NaN" (e.g. MemTotal 0) and "+Inf" as sample strings;
// json.Marshal rejects both, so one bad host must not fail the whole call.
func TestGetHostsHandler_OmitsNonFiniteValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		value := "NaN"
		if strings.Contains(body.Query, "node_cpu_seconds_total") {
			value = "+Inf"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{
			map[string]any{"metric": map[string]string{"instance": "10.0.0.1:9100", "nodename": "ip-10-0-0-1"}, "value": []any{float64(1700000000), value}},
		})
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out struct {
		Hosts []HostSummary `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Hosts) != 1 || out.Hosts[0].CPUPercent != nil || out.Hosts[0].MemoryPercent != nil {
		t.Fatalf("expected one host with no cpu/memory values, got %+v", out.Hosts)
	}
}

// Two clusters can reuse one instance address; each must stay its own host
// with its own metrics instead of being merged into one entry.
func TestGetHostsHandler_KeepsSameInstanceInDifferentClustersSeparate(t *testing.T) {
	series := func(cluster, nodename, value string) map[string]any {
		metric := map[string]string{"instance": "10.0.0.1:9100", "cluster": cluster}
		if nodename != "" {
			metric["nodename"] = nodename
		}
		return map[string]any{"metric": metric, "value": []any{float64(1700000000), value}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(body.Query, "node_uname_info"):
			_ = json.NewEncoder(w).Encode([]any{series("a", "node-a", "1"), series("b", "node-b", "1")})
		case strings.Contains(body.Query, "node_cpu_seconds_total"):
			_ = json.NewEncoder(w).Encode([]any{series("a", "", "10"), series("b", "", "90")})
		default:
			_ = json.NewEncoder(w).Encode([]any{series("a", "", "20"), series("b", "", "80")})
		}
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out struct {
		Count int           `json:"count"`
		Hosts []HostSummary `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.Count != 2 || len(out.Hosts) != 2 {
		t.Fatalf("expected 2 hosts, got %+v", out.Hosts)
	}
	want := map[string]struct {
		host     string
		cpu, mem float64
	}{
		"a": {"node-a", 10, 20},
		"b": {"node-b", 90, 80},
	}
	for _, h := range out.Hosts {
		w, ok := want[h.Cluster]
		if !ok {
			t.Fatalf("unexpected or duplicate cluster %q in %+v", h.Cluster, out.Hosts)
		}
		if h.Host != w.host || h.CPUPercent == nil || *h.CPUPercent != w.cpu || h.MemoryPercent == nil || *h.MemoryPercent != w.mem {
			t.Errorf("cluster %s: got host=%s cpu=%v mem=%v, want %+v", h.Cluster, h.Host, h.CPUPercent, h.MemoryPercent, w)
		}
		delete(want, h.Cluster)
	}
}

// The dashboard's host detail page loads its metrics from the hostIP (the
// instance label) and job query params, not from the path segment alone.
func TestGetHostsHandler_LinksCarryHostDetailParams(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		metric := map[string]string{"instance": "10.0.0.1:9100", "cluster": "prod"}
		if strings.Contains(body.Query, "node_uname_info") {
			metric["nodename"] = "ip-10-0-0-1"
			metric["job"] = "node-exporter"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]any{map[string]any{"metric": metric, "value": []any{float64(1700000000), "1"}}})
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	var out struct {
		Hosts []HostSummary `json:"hosts"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Hosts) != 1 {
		t.Fatalf("expected 1 host, got %+v", out.Hosts)
	}
	u, err := url.Parse(out.Hosts[0].URL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	q := u.Query()
	if u.Path != "/v2/organizations/acme/hosts/ip-10-0-0-1" || q.Get("hostIP") != "10.0.0.1:9100" || q.Get("job") != "node-exporter" {
		t.Fatalf("host link misses detail params: %s", out.Hosts[0].URL)
	}
}

// Hosts with equal CPU and hostname order by cluster, then instance, so the
// order doesn't follow map iteration.
func TestGetHostsHandler_BreaksCPUTiesByClusterThenInstance(t *testing.T) {
	series := func(cluster, instance, value string) map[string]any {
		metric := map[string]string{"instance": instance, "cluster": cluster, "nodename": "node"}
		return map[string]any{"metric": metric, "value": []any{float64(1700000000), value}}
	}
	all := func(value string) []any {
		return []any{
			series("b", "10.0.0.1:9100", value),
			series("a", "10.0.0.2:9100", value),
			series("a", "10.0.0.1:9100", value),
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(body.Query, "node_uname_info") {
			_ = json.NewEncoder(w).Encode(all("1"))
			return
		}
		_ = json.NewEncoder(w).Encode(all("50"))
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	want := []struct{ cluster, instance string }{
		{"a", "10.0.0.1:9100"},
		{"a", "10.0.0.2:9100"},
		{"b", "10.0.0.1:9100"},
	}
	for i := range 20 {
		res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{})
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		var out struct {
			Hosts []HostSummary `json:"hosts"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if len(out.Hosts) != len(want) {
			t.Fatalf("expected %d hosts, got %+v", len(want), out.Hosts)
		}
		for j, w := range want {
			if h := out.Hosts[j]; h.Cluster != w.cluster || h.Instance != w.instance {
				t.Fatalf("call %d: hosts[%d] = %s/%s, want %s/%s", i, j, h.Cluster, h.Instance, w.cluster, w.instance)
			}
		}
	}
}
