package dynprobes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A 404 on /debug/probes/<id> is ambiguous: the probe may be gone, or the sensor may not
// serve the probes API at all. Only a working collection endpoint proves the former.
func TestProbeItemNotFound(t *testing.T) {
	handlers := map[string]mcp.ToolHandlerFor[ProbeIDArgs, any]{}
	tests := []struct {
		name           string
		collectionCode int
		want           string
		wantNot        string
	}{
		{name: "probe gone", collectionCode: http.StatusOK, want: `dynamic probe "probe-1" not found`, wantNot: "capability"},
		{name: "probes API missing", collectionCode: http.StatusNotFound, want: "capability may be unavailable", wantNot: "probe-1"},
	}
	for _, tool := range []string{"get", "delete"} {
		for _, tt := range tests {
			t.Run(tool+"/"+tt.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/debug/probes" && r.Method == http.MethodGet {
						w.WriteHeader(tt.collectionCode)
						_, _ = w.Write([]byte(`[]`))
						return
					}
					http.NotFound(w, r)
				}))
				defer srv.Close()

				cfg := models.Config{DynamicProbesURL: srv.URL}
				handlers["get"] = NewGetDynamicProbeHandler(srv.Client(), cfg)
				handlers["delete"] = NewDeleteDynamicProbeHandler(srv.Client(), cfg)
				res, _, err := handlers[tool](context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
				if err != nil || res == nil || !res.IsError {
					t.Fatalf("want tool error, got err=%v res=%+v", err, res)
				}
				text := res.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, tt.want) || strings.Contains(text, tt.wantNot) {
					t.Fatalf("text = %q, want it to contain %q and not %q", text, tt.want, tt.wantNot)
				}
			})
		}
	}
}
