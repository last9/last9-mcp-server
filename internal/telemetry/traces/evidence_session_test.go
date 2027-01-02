package traces

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP re-encodes structuredContent compactly, so only the text content keeps
// the service bytes: clients hash the text. Both fixtures are indented, which is
// what makes the two encodings differ.
func TestEvidenceTextContentIsTheHashSourceOverMCP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		fixture func(*testing.T) []byte
		add     func(*mcp.Server, *http.Client, string)
		args    map[string]any
	}{
		{
			name:    "get_trace_attribute_deviations",
			fixture: deviationEndpointFixture,
			add: func(s *mcp.Server, c *http.Client, url string) {
				mcp.AddTool(s, &mcp.Tool{Name: "get_trace_attribute_deviations", InputSchema: GetTraceAttributeDeviationsInputSchema()},
					NewGetTraceAttributeDeviationsHandler(c, tracesTestConfig(url)))
			},
			args: map[string]any{"comparison_mode": "errors", "service_name": "checkout", "environment": "production"},
		},
		{
			name:    "get_trace_waterfall",
			fixture: waterfallFixture,
			add: func(s *mcp.Server, c *http.Client, url string) {
				mcp.AddTool(s, &mcp.Tool{Name: "get_trace_waterfall"}, NewGetTraceWaterfallHandler(c, verifyTraceCfg(url)))
			},
			args: map[string]any{"trace_id": testValidTraceID},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := tc.fixture(t)
			if !bytes.Contains(fixture, []byte("\n  ")) {
				t.Fatal("fixture is not indented, so it cannot show re-encoding")
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(fixture)
			}))
			defer upstream.Close()

			server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "test"}, nil)
			tc.add(server, upstream.Client(), upstream.URL)
			result := callOverMCP(t, server, tc.name, tc.args)

			text, ok := result.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("unexpected content type %T", result.Content[0])
			}
			if sha256.Sum256([]byte(text.Text)) != sha256.Sum256(fixture) {
				t.Fatalf("text content hash differs from the service bytes:\n%s", text.Text)
			}
			var fromText any
			decoder := json.NewDecoder(bytes.NewReader([]byte(text.Text)))
			decoder.UseNumber()
			if err := decoder.Decode(&fromText); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(result.StructuredContent, fromText) {
				t.Fatalf("structured content is not the text's JSON value:\n%v", result.StructuredContent)
			}
		})
	}
}

func callOverMCP(t *testing.T, server *mcp.Server, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()
	result, err := clientSession.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s failed: %+v", tool, result.Content)
	}
	return result
}
