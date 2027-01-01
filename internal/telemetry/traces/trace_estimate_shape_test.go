package traces

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"last9-mcp/internal/telemetry/guardrail"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The estimate must price the exact pipeline the query executes, including
// regexp escaping, and escaping must be applied exactly once.
func TestTraceEstimateMatchesExecutedPipeline(t *testing.T) {
	regexFilter := func(pattern string) []map[string]interface{} {
		return []map[string]interface{}{{
			"type":  "filter",
			"query": map[string]interface{}{"$regex": []interface{}{"attributes['db.statement']", pattern}},
		}}
	}
	pipelines := map[string]func() []map[string]interface{}{
		"literal regex filter": func() []map[string]interface{} { return regexFilter("example_table") },
		"escaped regex filter": func() []map[string]interface{} { return regexFilter(`\bexample_table\b`) },
		"regexp parse stage": func() []map[string]interface{} {
			return []map[string]interface{}{{
				"type":    "parse",
				"parser":  "regexp",
				"pattern": `(?i)\bFROM\s+(?P<table>[A-Z_]+)\b`,
			}}
		},
	}

	for _, mode := range []string{guardrail.ModeOff, guardrail.ModeShadow, guardrail.ModeEnforce} {
		for name, pipeline := range pipelines {
			t.Run(mode+"/"+name, func(t *testing.T) {
				var mu sync.Mutex
				var estimated, executed string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request struct {
						Pipeline json.RawMessage `json:"pipeline"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Errorf("decode: %v", err)
						http.Error(w, "bad JSON", http.StatusBadRequest)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if strings.HasSuffix(r.URL.Path, "/estimate") {
						estimated = string(request.Pipeline)
						_, _ = w.Write([]byte(`{"data":{"bytes":10,"scoped":true}}`))
						return
					}
					executed = string(request.Pipeline)
					_, _ = w.Write([]byte(traceAPIResponse(1)))
				}))
				defer server.Close()

				result, _, err := NewGetTracesHandler(server.Client(), guardrailConfig(server.URL, mode))(
					context.Background(), &mcp.CallToolRequest{},
					GetTracesArgs{LookbackMinutes: 1, TracejsonQuery: pipeline()},
				)
				if err != nil {
					t.Fatal(err)
				}
				if result.IsError {
					t.Fatal("unexpected tool error")
				}

				sanitized := pipeline()
				if err := SanitizeTraceJSONQuery(sanitized); err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(escapeTraceRegexpBackslashes(sanitized))
				if err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				defer mu.Unlock()
				if executed != string(want) {
					t.Errorf("executed pipeline = %s, want %s", executed, want)
				}
				if mode == guardrail.ModeOff {
					if estimated != "" {
						t.Errorf("off mode requested an estimate: %s", estimated)
					}
					return
				}
				if estimated != executed {
					t.Errorf("estimate = %s, query = %s", estimated, executed)
				}
			})
		}
	}
}
