package knowledge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apiknowledge "last9-mcp/internal/last9api/knowledge"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchAIKnowledgeValidatesBeforeIO(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	handler := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))
	for name, query := range map[string]string{"blank": " \t", "too long": strings.Repeat("é", 257)} {
		t.Run(name, func(t *testing.T) {
			result, _, err := handler(context.Background(), nil, SearchAIKnowledgeArgs{Query: query})
			if err != nil {
				t.Fatal(err)
			}
			if result == nil || !result.IsError {
				t.Fatalf("result = %+v, want tool error", result)
			}
		})
	}
	if got := calls.Load(); got != 0 {
		t.Errorf("requests = %d, want 0", got)
	}
}

func TestSearchAIKnowledgeReturnsResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[],"uploads_not_searchable":[{"topic":"guide","title":"Scan","status":"failed","submitted_at":null,"error_code":"no_extractable_text"}]}`))
	}))
	defer srv.Close()
	result, _, err := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))(context.Background(), nil, SearchAIKnowledgeArgs{Query: "DE 48"})
	if err != nil {
		t.Fatal(err)
	}
	var got apiknowledge.SearchResponse
	if err := json.Unmarshal([]byte(toolText(t, result)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.UploadsNotSearchable) != 1 || got.UploadsNotSearchable[0].SubmittedAt != nil || got.UploadsNotSearchable[0].ErrorCode != "no_extractable_text" {
		t.Errorf("response = %#v", got)
	}
}

func TestSearchAIKnowledgeMapsNotFoundToUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer srv.Close()
	result, _, err := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))(context.Background(), nil, SearchAIKnowledgeArgs{Query: "DE 48"})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.IsError || !strings.Contains(toolText(t, result), "search is unavailable on this backend") {
		t.Fatalf("result = %+v", result)
	}
}

func TestSearchAIKnowledgeGuidesOversizedResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"results":[]}` + strings.Repeat(" ", 1<<20)))
	}))
	defer srv.Close()
	result, _, err := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))(context.Background(), nil, SearchAIKnowledgeArgs{Query: "e"})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.IsError || !strings.Contains(toolText(t, result), "narrow the query") {
		t.Fatalf("result = %+v, want narrowing guidance", result)
	}
}

func knowledgeConfig(baseURL string) models.Config {
	return models.Config{APIBaseURL: baseURL, OrgSlug: "acme", TokenManager: &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}}
}

func toolText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) != 1 {
		t.Fatalf("result = %+v", result)
	}
	return result.Content[0].(*mcp.TextContent).Text
}
