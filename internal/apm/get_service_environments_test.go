package apm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestServiceEnvironmentsAPMNoFallback(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = io.WriteString(w, `["prod","staging"]`)
	}))
	defer srv.Close()

	cfg := models.Config{
		APIBaseURL: srv.URL, Region: "ap-south-1",
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}
	res, _, err := NewServiceEnvironmentsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, ServiceEnvironmentsArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1 (no RUM fallback when APM returns envs)", calls)
	}
	var envs []string
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &envs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(envs) != 2 || envs[0] != "prod" {
		t.Fatalf("envs = %v", envs)
	}
}

func TestServiceEnvironmentsRUMFallbackAndUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Matches []string `json:"matches"`
		}
		_ = json.Unmarshal(raw, &req)
		if len(req.Matches) > 0 && strings.Contains(req.Matches[0], `domain='rum'`) && strings.Contains(req.Matches[0], `service_name="web-app"`) {
			_, _ = io.WriteString(w, `["production"]`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	cfg := models.Config{
		APIBaseURL: srv.URL, Region: "ap-south-1", OrgSlug: "acme",
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}
	h := NewServiceEnvironmentsHandler(srv.Client(), cfg)

	rumRes, _, err := h(context.Background(), &mcp.CallToolRequest{}, ServiceEnvironmentsArgs{ServiceName: "web-app"})
	if err != nil {
		t.Fatal(err)
	}
	text := rumRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "list_rum_applications") || !strings.Contains(text, "production") {
		t.Fatalf("expected RUM guidance and env, got: %s", text)
	}

	unknownRes, _, err := h(context.Background(), &mcp.CallToolRequest{}, ServiceEnvironmentsArgs{ServiceName: "missing-svc"})
	if err != nil {
		t.Fatal(err)
	}
	if got := unknownRes.Content[0].(*mcp.TextContent).Text; got != "[]" {
		t.Fatalf("unknown service = %q, want []", got)
	}
}
