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

func TestListDynamicProbes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"probes":[{"id":"probe-1"}]}`))
	}))
	defer srv.Close()

	res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(
		context.Background(), nil, ListDynamicProbesArgs{},
	)
	if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "probe-1") {
		t.Fatalf("list failed: err=%v res=%+v", err, res)
	}
}

func TestListDynamicProbesErrors(t *testing.T) {
	ctx := context.Background()
	res, _, err := NewListDynamicProbesHandler(nil, models.Config{})(ctx, nil, ListDynamicProbesArgs{})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "LAST9_DYNAMIC_PROBES_URL") {
		t.Fatalf("expected unset URL error, got err=%v res=%+v", err, res)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	httpRes, _, _ := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(ctx, nil, ListDynamicProbesArgs{})
	if !httpRes.IsError || !strings.Contains(httpRes.Content[0].(*mcp.TextContent).Text, "HTTP 401") {
		t.Fatalf("expected HTTP 401 error, got %+v", httpRes)
	}
}
