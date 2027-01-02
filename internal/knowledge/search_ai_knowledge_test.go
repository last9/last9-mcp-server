package knowledge

import (
	"bytes"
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

func TestSearchAIKnowledgeCountsQueryLengthInCharacters(t *testing.T) {
	query := strings.Repeat("é", 256) // 512 bytes: the limit is characters, not bytes
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.URL.Query().Get("q")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer srv.Close()
	result, _, err := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))(context.Background(), nil, SearchAIKnowledgeArgs{Query: query})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.IsError {
		t.Fatalf("result = %+v, want success", result)
	}
	if sent != query {
		t.Errorf("upstream q = %q, want the query unchanged", sent)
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

func TestSearchAIKnowledgeBoundsEncodedResult(t *testing.T) {
	for _, tt := range []struct {
		name      string
		special   string
		wantError bool
	}{
		{name: "plain text at limit"},
		{name: "HTML-sensitive text over limit", special: strings.Repeat("<>&", 50_000), wantError: true},
		{name: "Unicode-escaped text over limit", special: strings.Repeat("\u2028\u2029", 60_000), wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			encodedSize := 1 << 20
			if tt.wantError {
				encodedSize++
			}
			body := knowledgeResponseAtEncodedSize(t, encodedSize, tt.special)
			if len(body) > 1<<20 {
				t.Fatalf("upstream body = %d bytes, want at most 1 MiB", len(body))
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
			defer srv.Close()

			result, _, err := NewSearchAIKnowledgeHandler(srv.Client(), knowledgeConfig(srv.URL))(context.Background(), nil, SearchAIKnowledgeArgs{Query: "e"})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != tt.wantError {
				t.Fatalf("result = %+v, want IsError %t", result, tt.wantError)
			}
			if tt.wantError && !strings.Contains(toolText(t, result), "narrow the query") {
				t.Fatalf("result = %+v, want narrowing guidance", result)
			}
			if !tt.wantError && len(toolText(t, result)) != 1<<20 {
				t.Fatalf("encoded result = %d bytes, want %d", len(toolText(t, result)), 1<<20)
			}
		})
	}
}

func knowledgeResponseAtEncodedSize(t *testing.T, size int, special string) []byte {
	t.Helper()
	out := apiknowledge.SearchResponse{Results: []apiknowledge.SearchResult{{Matches: []apiknowledge.SearchMatch{{Text: special}}}}}
	encoded, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	padding := size - len(encoded)
	if padding < 0 {
		t.Fatalf("special text encodes to %d bytes, want at most %d", len(encoded), size)
	}
	out.Results[0].Path = strings.Repeat("a", padding)

	var upstream bytes.Buffer
	encoder := json.NewEncoder(&upstream)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(out); err != nil {
		t.Fatal(err)
	}
	body := bytes.ReplaceAll(upstream.Bytes(), []byte(`\u2028`), []byte("\u2028"))
	body = bytes.ReplaceAll(body, []byte(`\u2029`), []byte("\u2029"))
	return bytes.TrimSuffix(body, []byte("\n"))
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
