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

func TestDynamicProbeClientRedactsUpstreamErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `rejected token=secret-value customer@example.com`, http.StatusBadRequest)
	}))
	defer srv.Close()

	res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(context.Background(), nil, ListDynamicProbesArgs{})
	if err != nil {
		t.Fatalf("list returned handler error: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, "secret-value") {
		t.Fatalf("upstream error leaked secret: %s", text)
	}
}

func TestDynamicProbeClientRejectsOversizedResponse(t *testing.T) {
	tests := []struct {
		name      string
		response  string
		wantError bool
	}{
		{name: "small", response: `{"probes":[]}`},
		{name: "over limit", response: `{"probes":"` + strings.Repeat("x", maxRespBytes) + `"}`, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.response))
			}))
			defer srv.Close()

			res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(context.Background(), nil, ListDynamicProbesArgs{})
			if err != nil {
				t.Fatalf("list returned handler error: %v", err)
			}
			if res.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v", res.IsError, tt.wantError)
			}
		})
	}
}

// A 404 on /debug/probes/<id> is ambiguous: the probe may be gone, or the sensor may not
// serve the probes API at all. Only a working collection endpoint proves the former.
func testProbeItemNotFound(t *testing.T, newHandler func(*http.Client, models.Config) mcp.ToolHandlerFor[ProbeIDArgs, any]) {
	t.Helper()
	tests := []struct {
		name           string
		collectionCode int
		want           string
		wantNot        string
	}{
		{name: "probe gone", collectionCode: http.StatusOK, want: `dynamic probe "probe-1" not found`, wantNot: "capability"},
		{name: "probes API missing", collectionCode: http.StatusNotFound, want: "capability may be unavailable", wantNot: "probe-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/debug/probes" && r.Method == http.MethodGet {
					w.WriteHeader(tt.collectionCode)
					_, _ = w.Write([]byte(`[]`))
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()

			handler := newHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})
			res, _, err := handler(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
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
