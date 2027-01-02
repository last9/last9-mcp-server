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

func TestDeleteDynamicProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/debug/probes/probe-1" {
			t.Errorf("request = %s %s, want DELETE /debug/probes/probe-1", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	res, _, err := NewDeleteDynamicProbeHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(
		context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"},
	)
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"deleted":true`) {
		t.Fatalf("delete failed: err=%v res=%+v", err, res)
	}
}

func TestDeleteDynamicProbeNotFound(t *testing.T) {
	testProbeItemNotFound(t, NewDeleteDynamicProbeHandler)
}
