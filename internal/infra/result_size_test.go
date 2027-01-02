package infra

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// label returns a valid DNS-label-shaped value of length n that ends in i, so
// every row gets distinct, maximally long label values.
func label(prefix string, n, i int) string {
	suffix := fmt.Sprintf("-%03d", i)
	return prefix + strings.Repeat("x", n-len(prefix)-len(suffix)) + suffix
}

type cappedResult struct {
	Count          int               `json:"count"`
	Returned       int               `json:"returned"`
	OmittedForSize int               `json:"omitted_for_size"`
	Hint           string            `json:"hint"`
	Workloads      []json.RawMessage `json:"workloads"`
	Hosts          []json.RawMessage `json:"hosts"`
}

func assertCappedResult(t *testing.T, text string, rows func(cappedResult) int, total int) {
	t.Helper()
	if len(text) > maxInfraResultBytes {
		t.Fatalf("result is %d bytes, want at most %d", len(text), maxInfraResultBytes)
	}
	var out cappedResult
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := rows(out)
	if out.Count != total {
		t.Errorf("count = %d, want %d", out.Count, total)
	}
	if got == 0 || got == total {
		t.Fatalf("expected a trimmed, non-empty list, got %d of %d rows", got, total)
	}
	if out.Returned != got {
		t.Errorf("returned = %d, but %d rows were rendered", out.Returned, got)
	}
	if out.OmittedForSize != total-got {
		t.Errorf("omitted_for_size = %d, want %d", out.OmittedForSize, total-got)
	}
	if out.Hint == "" {
		t.Error("trimmed result carries no hint")
	}
}

func TestGetKubernetesWorkloadsHandler_CapsRenderedSize(t *testing.T) {
	const pods = 100
	cluster, namespace := label("c", 63, 0), label("ns", 63, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Query string `json:"query"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		value := "1"
		if !strings.Contains(body.Query, "kube_pod_status_phase") {
			value = "2"
		}
		series := make([]any, 0, pods)
		for i := 0; i < pods; i++ {
			pod := label("a", 60, i) + "." + label("b", 60, i) + "." + label("p", 60, i)
			series = append(series, map[string]any{
				"metric": map[string]string{"cluster": cluster, "namespace": namespace, "pod": pod, "phase": "Running"},
				"value":  []any{float64(1700000000), value},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(series)
	}))
	defer srv.Close()

	handler := NewGetKubernetesWorkloadsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetKubernetesWorkloadsArgs{Limit: pods})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	assertCappedResult(t, res.Content[0].(*mcp.TextContent).Text, func(o cappedResult) int { return len(o.Workloads) }, pods)
}

func TestGetHostsHandler_CapsRenderedSize(t *testing.T) {
	const hosts = 100
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		series := make([]any, 0, hosts)
		for i := 0; i < hosts; i++ {
			series = append(series, map[string]any{
				"metric": map[string]string{
					"instance": label("i", 120, i) + ":9100",
					"cluster":  label("c", 63, i),
					"job":      label("j", 63, i),
					"nodename": label("n", 63, i),
				},
				"value": []any{float64(1700000000), "50"},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(series)
	}))
	defer srv.Close()

	handler := NewGetHostsHandler(srv.Client(), testInfraConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetHostsArgs{Limit: hosts})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	assertCappedResult(t, res.Content[0].(*mcp.TextContent).Text, func(o cappedResult) int { return len(o.Hosts) }, hosts)
}

// A result that already fits is rendered unchanged: no size fields appear.
func TestMarshalInfraResult_LeavesSmallResultsUntouched(t *testing.T) {
	out := map[string]any{"count": 2}
	payload, err := marshalInfraResult(out, infraRows[string]{key: "hosts", rows: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(payload), `{"count":2,"hosts":["a","b"],"returned":2}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
