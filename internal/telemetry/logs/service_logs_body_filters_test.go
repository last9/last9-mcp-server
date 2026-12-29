package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetServiceLogs_MultipleBodyFiltersAnnotateRawRows(t *testing.T) {
	out := callGetServiceLogs(t, []summaryTestLine{
		{severity: "ERROR", message: `transaction TXN-0001 failed`},
		{severity: "WARN", message: `status TRANSACTION_EXPIRED`},
		{severity: "ERROR", message: `txn-0001 is expired`},
	}, GetServiceLogsArgs{
		BodyFilters:  []string{"TXN-0001", "EXPIRED"},
		ResponseMode: "raw",
	})

	rows := out["rows"].([]any)
	want := map[string][]any{
		`transaction TXN-0001 failed`: {"TXN-0001"},
		`status TRANSACTION_EXPIRED`:  {"EXPIRED"},
		`txn-0001 is expired`:         {"TXN-0001", "EXPIRED"},
	}
	for _, entry := range rows {
		row := entry.(map[string]any)
		got, expected := row["matched_terms"], want[row["message"].(string)]
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("message %q matched_terms = %v, want %v", row["message"], got, expected)
		}
	}
}

func TestGetServiceLogs_NormalizesBodyFiltersBeforeAnnotatingRows(t *testing.T) {
	var requestBody map[string]any
	responseBody, err := json.Marshal(map[string]any{"query_result": streamsResult([]summaryTestLine{{message: "request timeout failed"}})})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&requestBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write(responseBody)
	}))
	t.Cleanup(srv.Close)
	args := GetServiceLogsArgs{
		ServiceName:  "api",
		StartTimeISO: "2023-11-14T22:13:20Z",
		EndTimeISO:   "2023-11-14T22:23:20Z",
		BodyFilters:  []string{" timeout ", "", "timeout", "failed"},
		ResponseMode: "raw",
	}
	result, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatalf("get_service_logs: %v", err)
	}
	out := parseToolJSONResult(t, result)

	row := out["rows"].([]any)[0].(map[string]any)
	want := []any{"timeout", "failed"}
	if got := row["matched_terms"]; !reflect.DeepEqual(got, want) {
		t.Errorf("matched_terms = %v, want %v", got, want)
	}
	wantPipeline := []map[string]any{{
		"type": "filter",
		"query": map[string]any{"$and": []any{
			map[string]any{"$eq": []any{"ServiceName", "api"}},
			map[string]any{"$or": []any{
				map[string]any{"$icontains": []any{"Body", "timeout"}},
				map[string]any{"$icontains": []any{"Body", "failed"}},
			}},
		}},
	}}
	if got := requestBody["pipeline"]; !reflect.DeepEqual(got, jsonRoundTrip(t, wantPipeline)) {
		t.Errorf("pipeline = %#v, want normalized filters %#v", got, wantPipeline)
	}
}

func jsonRoundTrip(t *testing.T, value any) any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}

func TestGetServiceLogs_OneBodyFilterDoesNotAnnotateRows(t *testing.T) {
	out := callGetServiceLogs(t, []summaryTestLine{{message: "request timed out"}}, GetServiceLogsArgs{
		BodyFilters:  []string{"timeout"},
		ResponseMode: "raw",
	})
	if _, ok := out["rows"].([]any)[0].(map[string]any)["matched_terms"]; ok {
		t.Error("one body filter added matched_terms")
	}
}

func TestGetServiceLogs_MultipleBodyFiltersAddSummaryCounts(t *testing.T) {
	lines := make([]summaryTestLine, maxRawLinesInSummaryMode+1)
	for i := range lines {
		message := fmt.Sprintf("TXN-%04d accepted", i)
		if i%2 == 0 {
			message += " EXPIRED"
		}
		lines[i] = summaryTestLine{message: message}
	}
	out := callGetServiceLogs(t, lines, GetServiceLogsArgs{
		BodyFilters: []string{"txn-", "expired", "missing"},
	})

	summary := out["summary"].(map[string]any)
	want := map[string]any{"txn-": float64(len(lines)), "expired": float64(11), "missing": float64(0)}
	if got := summary["matched_term_counts"]; !reflect.DeepEqual(got, want) {
		t.Errorf("matched_term_counts = %v, want %v", got, want)
	}
}

func TestBodyFilterMatchesUseBodyWithMessageProjection(t *testing.T) {
	values := make([]any, maxRawLinesInSummaryMode+1)
	for i := range values {
		values[i] = []any{"1700000000000000000", "timeout failed"}
	}
	responseBody, err := json.Marshal(map[string]any{"query_result": map[string]any{
		"status": "success",
		"data": map[string]any{"resultType": "streams", "result": []any{
			map[string]any{"stream": map[string]any{"msg": "selected message"}, "values": values},
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(responseBody)
	}))
	t.Cleanup(srv.Close)

	for _, mode := range []string{"raw", "summary"} {
		t.Run(mode, func(t *testing.T) {
			result, _, err := NewGetServiceLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:  "api",
				StartTimeISO: "2023-11-14T22:13:20Z",
				EndTimeISO:   "2023-11-14T22:23:20Z",
				BodyFilters:  []string{"timeout", "failed"},
				ResponseMode: mode,
				MessageField: `attributes['msg']`,
			})
			if err != nil {
				t.Fatal(err)
			}
			out := parseToolJSONResult(t, result)
			if mode == "raw" {
				row := out["rows"].([]any)[0].(map[string]any)
				if got := row["matched_terms"]; !reflect.DeepEqual(got, []any{"timeout", "failed"}) {
					t.Fatalf("matched_terms = %#v", got)
				}
				return
			}
			want := map[string]any{"timeout": float64(len(values)), "failed": float64(len(values))}
			if got := out["summary"].(map[string]any)["matched_term_counts"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("matched_term_counts = %#v, want %#v", got, want)
			}
		})
	}
}

func TestGetServiceLogs_MatchedTermCountsStayWithinSummaryBudget(t *testing.T) {
	longTerm := strings.Repeat("x", 2509)
	out := callGetServiceLogs(t, timeoutLines(maxRawLinesInSummaryMode+1), GetServiceLogsArgs{
		BodyFilters: []string{longTerm, "y" + longTerm},
	})
	summary := decodeSummary(t, out)
	if !slices.Contains(summary.DroppedFields, "matched_term_counts") {
		t.Errorf("dropped_fields = %v, want matched_term_counts", summary.DroppedFields)
	}
}

func TestServiceLogsBodyFilterDocsExplainAnyAndAllTerms(t *testing.T) {
	if !strings.Contains(prompts.GetServiceLogsDescription, "`last9://reference/service_logs`") {
		t.Error("description missing service logs reference")
	}
	if !strings.Contains(prompts.GetServiceLogsDescription, "`body_filters` match ANY term") {
		t.Error("description missing body_filters ANY semantics")
	}
	for _, want := range []string{
		"ANY term",
		"ALL terms",
		"returned lines only",
		"`get_logs`",
		"`$and`",
		"`$containsWords` uses word matching",
		"`body_filters` use substring matching",
	} {
		if !strings.Contains(prompts.ServiceLogsReference, want) {
			t.Errorf("reference missing %q", want)
		}
	}
}
