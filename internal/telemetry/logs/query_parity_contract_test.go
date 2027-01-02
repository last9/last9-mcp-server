package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLogDiscoveryHintsMapTopLevelKeyToAlias(t *testing.T) {
	server := bodySamplingServer(t, `{"status":"success","data":[]}`, []string{
		`{"http.status":"literal","http":{"status":"nested"},"request-id":"hyphen","request_id":"underscore"}`,
	}, nil)
	defer server.Close()

	scope := map[string]any{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "example"}}}
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), testAttrConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]any{scope}, LookbackMinutes: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	attrs := decodeLogAttributes(t, result)
	for _, tt := range []struct{ name, source string }{
		{"request_id", "request_id"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attr := attrByName(attrs, tt.name)
			if attr == nil {
				t.Fatalf("missing discovered top-level key %q", tt.name)
			}
			var stages []map[string]any
			if err := json.Unmarshal([]byte(attr.Hint), &stages); err != nil {
				t.Fatal(err)
			}
			if len(stages) < 2 {
				t.Fatalf("incomplete parse/filter hint: %s", attr.Hint)
			}
			labels, _ := stages[0]["labels"].(map[string]any)
			if labels[tt.source] != tt.name {
				t.Fatalf("hint must read top-level key %q into alias %q, got %v", tt.source, tt.name, labels)
			}
			// The filter must read the unquoted alias; a quoted one would target another field.
			filter, _ := stages[1]["query"].(map[string]any)
			wantFilter := map[string]any{"$eq": []any{fmt.Sprintf("attributes['%s']", tt.name), "<value>"}}
			if !reflect.DeepEqual(filter, wantFilter) {
				t.Fatalf("hint filter must read alias %q, got %v", tt.name, stages[1]["query"])
			}
			if _, err := prepareLogJSONQuery(append([]map[string]any{scope}, stages...), "logjson_query"); err != nil {
				t.Fatalf("discovery returned an unusable hint: %v", err)
			}
		})
	}
}
