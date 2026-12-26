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

func TestGetDynamicProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/debug/probes/probe-1" {
			t.Errorf("path = %q, want /debug/probes/probe-1", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":"probe-1","captures":[]}`))
	}))
	defer srv.Close()

	res, _, err := NewGetDynamicProbeHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(
		context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"},
	)
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "captures") {
		t.Fatalf("get failed: err=%v res=%+v", err, res)
	}
}

func TestGetDynamicProbeMatchesTrimmedRequestID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"id":"probe-1","captures":[]}`))
	}))
	defer srv.Close()

	res, _, err := NewGetDynamicProbeHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(
		context.Background(), nil, ProbeIDArgs{ProbeID: " probe-1 "},
	)
	if err != nil || res.IsError {
		t.Fatalf("get with padded probe_id failed: err=%v res=%+v", err, res)
	}
}

func TestGetDynamicProbeRequiresID(t *testing.T) {
	res, _, err := NewGetDynamicProbeHandler(nil, models.Config{DynamicProbesURL: "http://127.0.0.1:1"})(
		context.Background(), nil, ProbeIDArgs{},
	)
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "probe_id") {
		t.Fatalf("expected missing probe_id error, got err=%v res=%+v", err, res)
	}
}

func TestGetDynamicProbeNotFound(t *testing.T) {
	testProbeItemNotFound(t, NewGetDynamicProbeHandler)
}
