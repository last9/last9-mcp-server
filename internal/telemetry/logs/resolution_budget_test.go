package logs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestLogNameResolutionNoteFitsResponseBudget sizes the canonical retry so the
// bounded payload alone lands just under the cap: the closest-match note must
// still fit inside it rather than being appended past it.
func TestLogNameResolutionNoteFitsResponseBudget(t *testing.T) {
	for _, tool := range []string{"get_logs", "get_service_logs"} {
		t.Run(tool, func(t *testing.T) {
			call := func(lineLen int) *mcp.CallToolResult {
				t.Helper()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					if r.URL.Path == "/prom_query_instant" {
						_, _ = io.WriteString(w, `[{"metric":{"service_name":"checkout"}}]`)
						return
					}
					entries := `[]`
					if strings.Contains(string(raw), `"checkout"`) {
						entries = `[{"stream":{},"values":[["1700000000000000000","` + strings.Repeat("x", lineLen) + `"]]}]`
					}
					_, _ = io.WriteString(w, `{"query_result":{"status":"success","data":{"resultType":"streams","result":`+entries+`}},"total_matching_lines":0}`)
				}))
				defer srv.Close()
				cfg := apiModeCfg(srv.URL)
				cfg.PrometheusReadURL = "https://selected.example"
				var (
					result *mcp.CallToolResult
					err    error
				)
				if tool == "get_logs" {
					var pipeline []map[string]any
					if err := json.Unmarshal([]byte(`[{"type":"filter","query":{"$eq":["ServiceName","checkuot"]}}]`), &pipeline); err != nil {
						t.Fatal(err)
					}
					result, _, err = NewGetLogsHandler(srv.Client(), cfg)(context.Background(), nil, GetLogsArgs{LogjsonQuery: pipeline, StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z", Limit: 5, ResponseMode: "raw"})
				} else {
					result, _, err = NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), nil, GetServiceLogsArgs{ServiceName: "checkuot", StartTimeISO: "2023-11-14T22:13:20Z", EndTimeISO: "2023-11-14T22:23:20Z", Limit: 5, ResponseMode: "raw"})
				}
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			payloadSize := func(result *mcp.CallToolResult) int {
				t.Helper()
				payload := *result
				payload.Content = result.Content[:1]
				n, err := rawResultSize(&payload, nil)
				if err != nil {
					t.Fatal(err)
				}
				return n
			}

			const probeLen = 1000
			lineLen := probeLen + maxRawResultBytes - payloadSize(call(probeLen)) - 1
			result := call(lineLen)
			size, err := rawResultSize(result, nil)
			if err != nil {
				t.Fatal(err)
			}
			if size > maxRawResultBytes {
				t.Fatalf("resolved result is %d bytes, want <= %d", size, maxRawResultBytes)
			}
			last, ok := result.Content[len(result.Content)-1].(*mcp.TextContent)
			if !ok || !strings.Contains(last.Text, `closest match to "checkuot"`) {
				t.Fatalf("disclosure missing: %v", result.Content)
			}
		})
	}
}
