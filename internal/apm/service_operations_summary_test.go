package apm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/deeplink"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestServiceOperationsSummary_EnvRegexQuoting(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		wantMatch  string
		wantReject string
	}{
		{name: "empty env matches anything", env: "", wantMatch: "anything-env", wantReject: ""},
		{name: "plain env", env: "prod", wantMatch: "prod", wantReject: "staging"},
		{name: "dotted env", env: "prod.v1", wantMatch: "prod.v1", wantReject: "prodXv1"},
		{name: "bracketed env", env: "prod[blue]", wantMatch: "prod[blue]", wantReject: "prodb"},
		{name: "anchored env", env: "^production$", wantMatch: "production", wantReject: "production-eu"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu       sync.Mutex
				captured []string
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Query string `json:"query"`
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("failed to read request body: %v", err)
					return
				}
				if err := json.Unmarshal(b, &body); err != nil {
					t.Errorf("failed to unmarshal request body %q: %v", b, err)
					return
				}
				mu.Lock()
				captured = append(captured, body.Query)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("[]"))
			}))
			defer server.Close()

			handler := NewServiceOperationsSummaryHandler(server.Client(), apmTestConfig(server.URL))
			now := time.Now().UTC()
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ServiceOperationsSummaryArgs{
				ServiceName:  "svc",
				StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
				EndTimeISO:   now.Format(time.RFC3339),
				Env:          tt.env,
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(captured) == 0 {
				t.Fatal("expected at least one query to be captured")
			}
			for _, q := range captured {
				assertEnvMatcherBehavior(t, q, tt.wantMatch, tt.wantReject)
			}
		})
	}
}

func TestServiceOperationsLimit(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			http.Error(w, "bad request", 400)
			return
		}
		rows := "[]"
		if strings.HasPrefix(body.Query, "sum by") && !strings.Contains(body.Query, "duration") {
			switch {
			case strings.Contains(body.Query, "trace_endpoint_count"):
				rows = `[{"metric":{"span_name":"quiet"},"value":[1,"1"]}]`
			case strings.Contains(body.Query, "messaging_system!=''"):
				rows = `[{"metric":{"span_name":"z"},"value":[1,"9"]},{"metric":{"span_name":"a"},"value":[1,"9"]}]`
			}
		}
		io.WriteString(w, rows)
	}))
	defer server.Close()
	handler := NewServiceOperationsSummaryHandler(server.Client(), apmTestConfig(server.URL))
	for _, tc := range []struct {
		limit *int
		names []string
	}{
		{nil, []string{"quiet", "z", "a"}}, {new(1), []string{"a"}}, {new(2), []string{"a", "z"}}, {new(3), []string{"a", "z", "quiet"}}, {new(8), []string{"a", "z", "quiet"}},
	} {
		result, _, err := handler(context.Background(), nil, ServiceOperationsSummaryArgs{ServiceName: "example", Limit: tc.limit})
		if err != nil {
			t.Fatal(err)
		}
		var got ServiceOperationsSummaryResponse
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &got); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, op := range got.Operations {
			names = append(names, op.Name)
		}
		if !slices.Equal(names, tc.names) || (tc.limit == nil) != (got.TotalOperations == nil) || got.TotalOperations != nil && *got.TotalOperations != 3 {
			t.Fatalf("unexpected response: %+v", got)
		}
		limit := "none"
		if tc.limit != nil {
			limit = strconv.Itoa(*tc.limit)
		}
		cut := tc.limit != nil && *tc.limit < 3
		if cut != strings.Contains(got.Hint, "omit limit") || !cut && got.Hint != "" {
			t.Fatalf("limit %s: hint = %q, want one only when operations were cut", limit, got.Hint)
		}
	}
	before := calls.Load()
	for _, limit := range []int{0, -1} {
		_, _, err := handler(context.Background(), nil, ServiceOperationsSummaryArgs{ServiceName: "example", Limit: &limit})
		if err == nil || calls.Load() != before {
			t.Fatal("invalid limit should fail before querying")
		}
	}
}

func TestServiceOperationsErrorPercentIndependentOfThroughput(t *testing.T) {
	for _, category := range []string{"server", "db", "http", "messaging"} {
		t.Run(category, func(t *testing.T) {
			low := map[string]string{"span_name": "low-volume"}
			high := map[string]string{"span_name": "high-volume"}
			resp := callOpsSummaryHandler(t, map[string]string{
				category + "_throughput": opsSumRows(opsSumRow(low, "2"), opsSumRow(high, "200")),
				category + "_errorRate":  opsSumRows(opsSumRow(low, "25"), opsSumRow(high, "25")),
			}, "")
			if len(resp.Operations) != 2 {
				t.Fatalf("got %d operations, want 2", len(resp.Operations))
			}
			for _, op := range resp.Operations {
				if op.ErrorPercent != 25 || op.ErrorRate != 25 {
					t.Errorf("%s at %g rpm: error_percent=%g, error_rate=%g, want 25 for both", op.Name, op.Throughput, op.ErrorPercent, op.ErrorRate)
				}
			}
		})
	}
}

func TestServiceOperationsSummary_ServerGRPCKeepsProtocol(t *testing.T) {
	grpcRow := map[string]string{"span_name": "orders.OrdersService/GetOrder", "rpc_system": "grpc", "span_kind": "SPAN_KIND_SERVER"}
	resp := callOpsSummaryHandler(t, map[string]string{
		"server_throughput": opsSumRows(opsSumRow(grpcRow, "12")),
	}, "prod")
	if len(resp.Operations) != 1 {
		t.Fatalf("got %d operations, want 1", len(resp.Operations))
	}
	op := resp.Operations[0]
	if op.OperationType != "grpcServer" {
		t.Fatalf("got operation_type=%q, want grpcServer", op.OperationType)
	}
	if op.RPCSystem != "grpc" {
		t.Fatalf("got rpc_system=%q, want grpc", op.RPCSystem)
	}
	if !strings.Contains(op.URL, "operation_type=grpcServer") || !strings.Contains(op.URL, "operation_value=grpc") {
		t.Fatalf("expected grpcServer URL identity, got %q", op.URL)
	}
}

// An HTTP and a gRPC operation can share a span name; each must keep its own
// protocol, metrics and link rather than merging or inheriting the other's.
func TestServiceOperationsSummary_EqualSpanNamesAcrossProtocols(t *testing.T) {
	tests := []struct {
		name     string
		category string
		kind     string
		httpType string
		grpcType string
	}{
		{name: "server", category: "server", kind: "SPAN_KIND_SERVER", httpType: "httpServer", grpcType: "grpcServer"},
		{name: "client", category: "http", kind: "SPAN_KIND_CLIENT", httpType: "httpClient", grpcType: "grpcClient"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpRow := map[string]string{"span_name": "Get", "span_kind": tt.kind}
			grpcRow := map[string]string{"span_name": "Get", "span_kind": tt.kind, "rpc_system": "grpc"}
			withQuantile := func(m map[string]string) map[string]string {
				out := map[string]string{"quantile": "p95"}
				for k, v := range m {
					out[k] = v
				}
				return out
			}
			resp := callOpsSummaryHandler(t, map[string]string{
				tt.category + "_throughput": opsSumRows(opsSumRow(httpRow, "10"), opsSumRow(grpcRow, "20")),
				tt.category + "_respTime":   opsSumRows(opsSumRow(withQuantile(httpRow), "100"), opsSumRow(withQuantile(grpcRow), "200")),
			}, "prod")
			if len(resp.Operations) != 2 {
				t.Fatalf("got %d operations, want 2: %+v", len(resp.Operations), resp.Operations)
			}
			want := map[string]struct {
				throughput, p95 float64
			}{
				tt.httpType: {throughput: 10, p95: 100},
				tt.grpcType: {throughput: 20, p95: 200},
			}
			for _, op := range resp.Operations {
				w, ok := want[op.OperationType]
				if !ok {
					t.Fatalf("unexpected operation_type %q", op.OperationType)
				}
				delete(want, op.OperationType)
				if op.Throughput != w.throughput || op.ResponseTime["p95"] != w.p95 {
					t.Errorf("%s: throughput=%g p95=%g, want %g and %g", op.OperationType, op.Throughput, op.ResponseTime["p95"], w.throughput, w.p95)
				}
				if !strings.Contains(op.URL, "operation_type="+op.OperationType) {
					t.Errorf("%s: URL %q does not carry its operation_type", op.OperationType, op.URL)
				}
			}
		})
	}
}

func TestServiceOperationsSummary_CapsPerItemURLsToAttachedLinks(t *testing.T) {
	const totalOps = 210
	rows := make([]string, 0, totalOps)
	for i := range totalOps {
		rows = append(rows, opsSumRow(map[string]string{
			"span_name": "GET /api/v1/resource/" + strconv.Itoa(i),
			"span_kind": "SPAN_KIND_SERVER",
		}, strconv.Itoa(totalOps-i)))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Query string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		if strings.Contains(body.Query, "trace_endpoint_count") && !strings.Contains(body.Query, "duration") {
			io.WriteString(w, "["+strings.Join(rows, ",")+"]")
			return
		}
		io.WriteString(w, "[]")
	}))
	defer server.Close()

	handler := NewServiceOperationsSummaryHandler(server.Client(), apmTestConfig(server.URL))
	now := time.Now().UTC()
	result, _, err := handler(context.Background(), nil, ServiceOperationsSummaryArgs{
		ServiceName:  "checkout",
		Env:          "prod",
		StartTimeISO: now.Add(-time.Hour).Format(time.RFC3339),
		EndTimeISO:   now.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	rawText := result.Content[0].(*mcp.TextContent).Text
	var got ServiceOperationsSummaryResponse
	if err := json.Unmarshal([]byte(rawText), &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(got.Operations) != totalOps {
		t.Fatalf("got %d operations, want %d", len(got.Operations), totalOps)
	}
	var itemURLs []string
	for _, op := range got.Operations {
		if op.URL != "" {
			itemURLs = append(itemURLs, op.URL)
		}
	}
	if len(itemURLs) != deeplink.MaxAttachedLinks {
		t.Fatalf("got %d per-item URLs, want %d", len(itemURLs), deeplink.MaxAttachedLinks)
	}
	metaLinks, ok := result.Meta["links"].([]map[string]string)
	if !ok || len(metaLinks) != deeplink.MaxAttachedLinks {
		t.Fatalf("got Meta[links]=%T len=%d, want %d", result.Meta["links"], len(metaLinks), deeplink.MaxAttachedLinks)
	}
	for i, link := range metaLinks {
		if link["url"] != itemURLs[i] {
			t.Errorf("Meta[links][%d] = %q, want %q", i, link["url"], itemURLs[i])
		}
	}
	withoutURLs := got
	withoutURLs.Operations = slices.Clone(got.Operations)
	for i := range withoutURLs.Operations {
		withoutURLs.Operations[i].URL = ""
	}
	baselineBytes, err := json.Marshal(withoutURLs)
	if err != nil {
		t.Fatalf("marshal baseline: %v", err)
	}
	overhead := len(rawText) - len(baselineBytes)
	if overhead > 6000 {
		t.Fatalf("URL payload overhead = %d bytes (total=%d, baseline=%d), want <= 6000", overhead, len(rawText), len(baselineBytes))
	}
}
