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
