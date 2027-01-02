package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"last9-mcp/internal/constants"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestResponseBudgetPassesThroughSmallResponses(t *testing.T) {
	handler := withResponseBudget("get_logs", 1024, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: `{"status":"ok"}`}},
		}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; got != `{"status":"ok"}` {
		t.Fatalf("got %q, want untouched payload", got)
	}
}

func TestResponseBudgetTruncatesOversizedJSONArray(t *testing.T) {
	items := make([]map[string]any, 1000)
	for i := range items {
		items[i] = map[string]any{"id": i, "message": strings.Repeat("a", 80)}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const budget = 4096
	handler := withResponseBudget("get_logs", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := res.Content[0].(*mcp.TextContent).Text
	if len(got) > budget {
		t.Fatalf("bounded response %d bytes exceeds budget %d", len(got), budget)
	}
	var decoded struct {
		Items      []map[string]any   `json:"items"`
		Truncation TruncationMetadata `json:"_truncation"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("bounded response is not valid JSON: %v", err)
	}
	if !decoded.Truncation.Truncated {
		t.Fatalf("expected truncated=true")
	}
	if decoded.Truncation.ItemsTotal == nil || *decoded.Truncation.ItemsTotal != 1000 {
		t.Fatalf("unexpected items_total: %v", decoded.Truncation.ItemsTotal)
	}
	if decoded.Truncation.ItemsReturned == nil || *decoded.Truncation.ItemsReturned == 0 || *decoded.Truncation.ItemsReturned >= 1000 {
		t.Fatalf("unexpected items_returned: %v", decoded.Truncation.ItemsReturned)
	}
	if decoded.Truncation.ContinuationHint == "" {
		t.Fatalf("expected non-empty continuation_hint")
	}
}

func TestResponseBudgetTruncatesJSONObjectArrayField(t *testing.T) {
	spans := make([]map[string]any, 400)
	for i := range spans {
		spans[i] = map[string]any{"span_id": i, "payload": strings.Repeat("x", 60)}
	}
	raw, err := json.Marshal(map[string]any{
		"service": "checkout",
		"spans":   spans,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	const budget = 3072
	handler := withResponseBudget("get_service_traces", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}},
		}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := res.Content[0].(*mcp.TextContent).Text
	if len(got) > budget {
		t.Fatalf("bounded response %d bytes exceeds budget %d", len(got), budget)
	}
	var decoded struct {
		Service    string             `json:"service"`
		Spans      []map[string]any   `json:"spans"`
		Truncation TruncationMetadata `json:"_truncation"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if decoded.Service != "checkout" {
		t.Fatalf("expected service field preserved, got %q", decoded.Service)
	}
	if !decoded.Truncation.Truncated || len(decoded.Spans) == 0 || len(decoded.Spans) >= 400 {
		t.Fatalf("unexpected span truncation: len=%d meta=%+v", len(decoded.Spans), decoded.Truncation)
	}
}

func TestResponseBudgetTruncatesPlainTextUTF8(t *testing.T) {
	const budget = minMaxToolResponseBytes
	payload := strings.Repeat("é", budget)
	handler := withResponseBudget("get_logs", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: payload}},
		}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := res.Content[0].(*mcp.TextContent).Text
	if len(got) > budget {
		t.Fatalf("got %d bytes > budget %d", len(got), budget)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncated text contains invalid UTF-8")
	}
	if !strings.Contains(got, "[TRUNCATED:") {
		t.Fatalf("expected truncation notice in %q", got)
	}
}

func TestResponseBudgetLeavesErrorResultsUntouched(t *testing.T) {
	oversized := strings.Repeat("e", 5000)
	handler := withResponseBudget("get_logs", 512, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			IsError: true,
			Content: []mcp.Content{&mcp.TextContent{Text: oversized}},
		}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := res.Content[0].(*mcp.TextContent).Text; len(got) != len(oversized) {
		t.Fatalf("error result was modified")
	}
}

func TestResolvedMaxToolResponseBytes(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "")
	if got := resolvedMaxToolResponseBytes(); got != defaultMaxToolResponseBytes {
		t.Fatalf("empty env = %d, want %d", got, defaultMaxToolResponseBytes)
	}
	t.Setenv(maxToolResponseBytesEnv, "65536")
	if got := resolvedMaxToolResponseBytes(); got != 65536 {
		t.Fatalf("valid env = %d, want 65536", got)
	}
	t.Setenv(maxToolResponseBytesEnv, "not-a-number")
	if got := resolvedMaxToolResponseBytes(); got != defaultMaxToolResponseBytes {
		t.Fatalf("invalid env = %d, want %d", got, defaultMaxToolResponseBytes)
	}
}

// The floor must leave room for the marker even with a long tool name, so a
// cut result is always valid and says it was cut.
func TestResponseBudgetFloorFitsTruncationMarker(t *testing.T) {
	toolName := strings.Repeat("t", 64)
	cases := map[string]string{
		"json object": `{"value":"` + strings.Repeat("v", 5000) + `"}`,
		"plain text":  strings.Repeat("plain ", 1000),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			handler := withResponseBudget(toolName, 50, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: payload}}}, nil, nil
			})
			res, _, err := handler(context.Background(), nil, struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			got := res.Content[0].(*mcp.TextContent).Text
			if len(got) > minMaxToolResponseBytes {
				t.Fatalf("got %d bytes, over the %d-byte floor", len(got), minMaxToolResponseBytes)
			}
			if !strings.Contains(got, truncationKey) && !strings.Contains(got, "[TRUNCATED:") {
				t.Fatalf("cut result carries no marker: %q", got)
			}
			if strings.HasPrefix(payload, "{") && !json.Valid([]byte(got)) {
				t.Fatalf("cut JSON is invalid: %q", got)
			}
		})
	}
}

func TestResponseBudgetTrimsLongestStringFieldInObject(t *testing.T) {
	raw := `{"trace_id_num":1767225600123456789,"summary":"` + strings.Repeat("s", 5000) + `"}`
	const budget = 1024
	handler := withResponseBudget("get_trace", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: raw}}}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := res.Content[0].(*mcp.TextContent).Text
	if len(got) > budget {
		t.Fatalf("got %d bytes > budget %d", len(got), budget)
	}
	if !strings.Contains(got, `"trace_id_num":1767225600123456789`) {
		t.Fatalf("non-string field was rewritten: %s", got)
	}
	var decoded struct {
		Summary    string             `json:"summary"`
		Truncation TruncationMetadata `json:"_truncation"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if decoded.Summary == "" || len(decoded.Summary) >= 5000 || !decoded.Truncation.Truncated {
		t.Fatalf("unexpected string truncation: len=%d meta=%+v", len(decoded.Summary), decoded.Truncation)
	}
}

func TestResponseBudgetPreservesItemBytesWhenTruncating(t *testing.T) {
	item := `{"timestamp":1767225600123456789,"body":"` + strings.Repeat("x", 80) + `"}`
	items := strings.Repeat(item+",", 199) + item
	cases := map[string]string{
		"array":        "[" + items + "]",
		"object field": `{"service":"checkout","logs":[` + items + `]}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			const budget = 2048
			handler := withResponseBudget("get_logs", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: raw}}}, nil, nil
			})
			res, _, err := handler(context.Background(), nil, struct{}{})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(got, item) {
				t.Fatalf("truncated response rewrote item bytes:\n%s", got)
			}
			var decoded struct {
				Truncation TruncationMetadata `json:"_truncation"`
			}
			if err := json.Unmarshal([]byte(got), &decoded); err != nil {
				t.Fatalf("invalid JSON: %v", err)
			}
			if decoded.Truncation.ReturnedBytes != len(got) {
				t.Fatalf("returned_bytes = %d, want %d", decoded.Truncation.ReturnedBytes, len(got))
			}
		})
	}
}

func TestResponseBudgetDropsCursorPastDroppedItems(t *testing.T) {
	item := `{"id":"` + strings.Repeat("d", 60) + `"}`
	raw := `{"dashboards":[` + strings.Repeat(item+",", 99) + item + `],"total":100,"next_cursor":"MTAwOmFiYw"}`
	handler := withResponseBudget("list_dashboards", 1024, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: raw}}}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if got[truncationKey] == nil || got["next_cursor"] != nil {
		t.Fatalf("want _truncation and no next_cursor, got keys %v", got)
	}
}

func TestResponseBudgetBoundsNestedJSONValidly(t *testing.T) {
	panel := `{"id":1,"type":"timeseries"}`
	manyKeys := make([]string, 1000)
	for i := range manyKeys {
		manyKeys[i] = `"key` + strconv.Itoa(i) + `":` + strconv.Itoa(i)
	}
	cases := map[string]struct {
		raw       string
		wantItems bool
	}{
		"nested array":       {raw: `{"dashboard":{"panels":[` + strings.Repeat(panel+",", 499) + panel + `]}}`, wantItems: true},
		"nothing shrinkable": {raw: `{"labels":{` + strings.Join(manyKeys, ",") + `}}`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			const budget = 2048
			handler := withResponseBudget("grafana_get_dashboard", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: tc.raw}}}, nil, nil
			})
			res, _, err := handler(context.Background(), nil, struct{}{})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got := res.Content[0].(*mcp.TextContent).Text
			var decoded struct {
				Truncation *TruncationMetadata `json:"_truncation"`
			}
			if err := json.Unmarshal([]byte(got), &decoded); err != nil || decoded.Truncation == nil {
				t.Fatalf("want valid JSON with _truncation, err=%v:\n%s", err, got)
			}
			if len(got) > budget || decoded.Truncation.ReturnedBytes != len(got) {
				t.Fatalf("len=%d returned_bytes=%d budget=%d", len(got), decoded.Truncation.ReturnedBytes, budget)
			}
			if (decoded.Truncation.ItemsReturned != nil) != tc.wantItems {
				t.Fatalf("items_returned = %v, want present=%v", decoded.Truncation.ItemsReturned, tc.wantItems)
			}
		})
	}
}
func TestResponseBudgetKeepsTrailingContextBlock(t *testing.T) {
	const budget = 2000
	values := make([]string, 300)
	for i := range values {
		values[i] = fmt.Sprintf("service-%03d", i)
	}
	valuesJSON, _ := json.Marshal(values)
	note := "No values in the requested window; retried over the last 4 days."
	handler := withResponseBudget("prometheus_label_values", budget, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: string(valuesJSON)},
			&mcp.TextContent{Text: note},
		}}, nil, nil
	})
	res, _, err := handler(context.Background(), nil, struct{}{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := textBytes(res.Content); got > budget {
		t.Fatalf("got %d bytes > budget %d", got, budget)
	}
	if len(res.Content) != 2 || res.Content[1].(*mcp.TextContent).Text != note {
		t.Fatalf("trailing note dropped or changed: %#v", res.Content)
	}
	var bounded map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &bounded); err != nil || bounded[truncationKey] == nil {
		t.Fatalf("values block is not a truncated JSON envelope: %v", err)
	}
}

func TestResponseBudgetListDashboardsPaginationPreservesAllItems(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "2000")
	dashboards := make([]map[string]any, 120)
	for i := range dashboards {
		dashboards[i] = map[string]any{"id": fmt.Sprintf("dash-%03d", i), "name": fmt.Sprintf("Dashboard %03d", i)}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, constants.EndpointDashboards) {
			_ = json.NewEncoder(w).Encode(dashboards)
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	server := newRegisterTestServer(t)
	if _, err := registerTools(server, writeToolTestConfig(upstream.URL), upstream.Client()); err != nil {
		t.Fatal(err)
	}
	session := connectRegisteredServer(t, server)

	seen := make(map[string]int, 120)
	cursor := ""
	for range 120 {
		args := map[string]any{}
		if cursor != "" {
			args["cursor"] = cursor
		}
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "list_dashboards", Arguments: args})
		if err != nil {
			t.Fatalf("CallTool list_dashboards failed: %v", err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		var page struct {
			Dashboards []struct {
				ID string `json:"id"`
			} `json:"dashboards"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(text), &page); err != nil {
			t.Fatalf("invalid JSON page: %v (%s)", err, text)
		}
		for _, d := range page.Dashboards {
			seen[d.ID]++
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seen) != 120 {
		t.Fatalf("saw %d unique dashboards, want 120", len(seen))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("dashboard %s appeared %d times, want 1", id, count)
		}
	}
}

func TestResponseBudgetGrafanaDashboardNestedPayloadStaysValidJSON(t *testing.T) {
	runCase := func(t *testing.T, titleLen int, wantTruncated bool) {
		t.Helper()
		payload := map[string]any{
			"meta": map[string]any{"slug": "checkout"},
			"dashboard": map[string]any{
				"uid":   "abc123",
				"title": "Checkout",
				"panels": []any{
					map[string]any{"id": 1, "title": strings.Repeat("p", titleLen)},
				},
			},
		}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "/api/dashboards/uid/") {
				_ = json.NewEncoder(w).Encode(payload)
				return
			}
			http.NotFound(w, r)
		}))
		defer upstream.Close()

		cfg := writeToolTestConfig(upstream.URL)
		cfg.GrafanaAPIBaseURL = upstream.URL
		server := newRegisterTestServer(t)
		if _, err := registerTools(server, cfg, upstream.Client()); err != nil {
			t.Fatal(err)
		}
		session := connectRegisteredServer(t, server)
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "grafana_get_dashboard",
			Arguments: map[string]any{"uid": "abc123", "full_json": true},
		})
		if err != nil {
			t.Fatalf("CallTool failed: %v", err)
		}
		text := res.Content[0].(*mcp.TextContent).Text
		if len(text) > defaultMaxToolResponseBytes {
			t.Fatalf("response %d bytes exceeds default budget %d", len(text), defaultMaxToolResponseBytes)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			t.Fatalf("response is not valid JSON: %v", err)
		}
		_, hasTruncation := decoded["_truncation"]
		if hasTruncation != wantTruncated {
			t.Fatalf("_truncation present = %v, want %v", hasTruncation, wantTruncated)
		}
	}

	t.Run("oversized nested panel title", func(t *testing.T) { runCase(t, 140000, true) })
	t.Run("small control", func(t *testing.T) { runCase(t, 100, false) })
}

func TestResponseBudgetPrometheusLabelValuesPreservesRetryNote(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "2000")
	var calls atomic.Int32
	values := make([]string, 300)
	for i := range values {
		values[i] = fmt.Sprintf("bucket-value-%03d", i)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, constants.EndpointPromLabelValues) {
			if calls.Add(1) == 1 {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode(values)
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	server := newRegisterTestServer(t)
	if _, err := registerTools(server, writeToolTestConfig(upstream.URL), upstream.Client()); err != nil {
		t.Fatal(err)
	}
	session := connectRegisteredServer(t, server)
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "prometheus_label_values",
		Arguments: map[string]any{"match_query": "aws_s3_bucketsizebytes", "label": "BucketName"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	var joined strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			joined.WriteString(tc.Text)
			joined.WriteByte('\n')
		}
	}
	if !strings.Contains(joined.String(), "last 4 days") {
		t.Fatalf("expected 4-day retry explanation to survive budget, got: %s", joined.String())
	}
}
