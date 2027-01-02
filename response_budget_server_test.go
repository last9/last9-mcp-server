package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connectBudgetSession serves one registered tool against a fake upstream,
// so the response budget runs exactly as it does in production.
func connectBudgetSession(t *testing.T, tool string, upstream http.HandlerFunc) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(upstream)
	t.Cleanup(srv.Close)

	server := newRegisterTestServer(t)
	cfg := models.Config{
		APIBaseURL:        srv.URL,
		GrafanaAPIBaseURL: srv.URL,
		TokenManager:      &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
		ToolFilter:        toolsets.Filter{Tools: toolsets.Set{tool: {}}},
	}
	if _, err := registerTools(server, cfg, srv.Client()); err != nil {
		t.Fatal(err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func callBudgetTool(t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) string {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", tool, err)
	}
	if res.IsError {
		t.Fatalf("call %s returned an error result: %s", tool, toolResultText(res))
	}
	return toolResultText(res)
}

func TestResponseBudgetKeepsDashboardPagingComplete(t *testing.T) {
	t.Setenv(maxToolResponseBytesEnv, "2000")
	const total = 120
	dashboards := make([]map[string]any, total)
	for i := range dashboards {
		dashboards[i] = map[string]any{"id": fmt.Sprintf("dash-%03d", i), "name": fmt.Sprintf("Dashboard %03d", i), "updated_at": "2026-01-01T00:00:00Z", "created_by": "owner@example.com"}
	}
	session := connectBudgetSession(t, "list_dashboards", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != constants.EndpointDashboards {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(dashboards)
	})

	seen := map[string]int{}
	args := map[string]any{}
	for page := 0; page <= total; page++ {
		text := callBudgetTool(t, session, "list_dashboards", args)
		if len(text) > 2000 {
			t.Fatalf("page %d is %d bytes, over the 2000-byte budget", page, len(text))
		}
		var body struct {
			Dashboards []struct {
				ID string `json:"id"`
			} `json:"dashboards"`
			NextCursor string `json:"next_cursor"`
		}
		if err := json.Unmarshal([]byte(text), &body); err != nil {
			t.Fatalf("page %d is not JSON: %v\n%s", page, err, text)
		}
		for _, d := range body.Dashboards {
			seen[d.ID]++
		}
		if body.NextCursor == "" {
			break
		}
		args = map[string]any{"cursor": body.NextCursor}
	}
	for i := range total {
		if id := fmt.Sprintf("dash-%03d", i); seen[id] != 1 {
			t.Errorf("%s seen %d times, want once", id, seen[id])
		}
	}
}
