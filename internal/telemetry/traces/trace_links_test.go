package traces

import (
	"encoding/json"
	"fmt"
	"testing"

	"last9-mcp/internal/deeplink"
)

func traceRows(n int) map[string]interface{} {
	rows := make([]any, 0, n)
	for i := range n {
		rows = append(rows, map[string]any{"TraceId": fmt.Sprintf("%032x", i+1)})
	}
	return map[string]interface{}{"data": map[string]interface{}{"result": rows}}
}

func testTraceLinker() traceResultLinker {
	builder := deeplink.NewBuilderWithHost("app.last9.io", "an-organization-slug", "0123456789abcdef0123456789abcdef")
	return traceResultLinker{builder: builder, startMs: 1_700_000_000_000, endMs: 1_700_003_600_000}
}

func TestTraceResultLinksOpenTraceModeOnlyForExactTraceIDLookup(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	oneRow := map[string]interface{}{"data": map[string]interface{}{"result": []any{map[string]any{"TraceId": id}}}}
	for _, tc := range []struct {
		name  string
		query any
		want  string
	}{
		{"broad filter that matched one trace", []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}}}, ""},
		{"no pipeline", nil, ""},
		{"exact TraceId lookup", []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"TraceId", id}}}}, id},
		{"TraceId OR another condition", traceFilter(map[string]interface{}{"$or": []interface{}{traceIDEq(id), map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}}}), ""},
		{"TraceId OR the same TraceId", traceFilter(map[string]interface{}{"$or": []interface{}{traceIDEq(id), traceIDEq(id)}}), id},
		{"TraceId AND another condition", traceFilter(map[string]interface{}{"$and": []interface{}{map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}, traceIDEq(id)}}), id},
		{"AND nesting a mixed OR", traceFilter(map[string]interface{}{"$and": []interface{}{map[string]interface{}{"$or": []interface{}{traceIDEq(id), map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}}}}}), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			links, single := testTraceLinker().resultLinks(tc.query, oneRow)
			if single != tc.want {
				t.Errorf("single trace ID = %q, want %q", single, tc.want)
			}
			if _, ok := links[id]; !ok {
				t.Errorf("trace_links missing %s: %v", id, links)
			}
		})
	}
}

func traceFilter(condition map[string]interface{}) []map[string]interface{} {
	return []map[string]interface{}{{"type": "filter", "query": condition}}
}

func traceIDEq(id string) map[string]interface{} {
	return map[string]interface{}{"$eq": []interface{}{"TraceId", id}}
}

// Every get_traces text result carries trace_links, so its size is a per-call cost.
func TestTraceLinksStayWithinPayloadBudget(t *testing.T) {
	const budgetBytes = 3000
	for _, rows := range []int{maxTraceLinksPerResponse - 1, maxTraceLinksPerResponse, maxTraceLinksPerResponse + 1, 100} {
		links, _ := testTraceLinker().resultLinks(nil, traceRows(rows))
		if want := min(rows, maxTraceLinksPerResponse); len(links) != want {
			t.Errorf("%d rows: %d links, want %d", rows, len(links), want)
		}
		encoded, err := json.Marshal(links)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) > budgetBytes {
			t.Errorf("%d rows: trace_links is %d bytes, budget %d", rows, len(encoded), budgetBytes)
		}
	}
}
