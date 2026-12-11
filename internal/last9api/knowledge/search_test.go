package knowledge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestSearchKnowledgePinsRequestAndDecodesCompleteResponse(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.Query().Get("q")
		gotToken = r.Header.Get("X-LAST9-API-TOKEN")
		_, _ = w.Write([]byte(`{"results":[{"path":"tenant-skills/guide/SKILL.md","matches":[{"line":7,"text":"Field DE 48"}]}],"uploads_not_searchable":[{"topic":"guide","title":"Pending guide","status":"pending","submitted_at":null},{"topic":"runbook","title":"Failed runbook","status":"failed","submitted_at":"2026-12-10T12:00:00Z","error_code":"poll_timeout"}]}`))
	}))
	defer srv.Close()
	cfg := models.Config{APIBaseURL: srv.URL + "/api/v4/organizations/acme", OrgSlug: "acme", TokenManager: &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}}

	got, err := SearchKnowledge(context.Background(), last9api.NewClient(srv.Client(), cfg), " DE 48 ")
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodGet || gotPath != "/api/v4/organizations/acme/ai/knowledge/search" || gotQuery != " DE 48 " || gotToken != "Bearer token" {
		t.Errorf("request = %s %s?q=%q token=%q", gotMethod, gotPath, gotQuery, gotToken)
	}
	want := SearchResponse{
		Results: []SearchResult{{Path: "tenant-skills/guide/SKILL.md", Matches: []SearchMatch{{Line: 7, Text: "Field DE 48"}}}},
		UploadsNotSearchable: []UnsearchableUpload{
			{Topic: "guide", Title: "Pending guide", Status: "pending", SubmittedAt: nil},
			{Topic: "runbook", Title: "Failed runbook", Status: "failed", SubmittedAt: stringPtr("2026-12-10T12:00:00Z"), ErrorCode: "poll_timeout"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("response = %#v, want %#v", got, want)
	}
}

func TestSearchKnowledgeBoundsResponse(t *testing.T) {
	for _, size := range []int{1 << 20, 1<<20 + 1} {
		t.Run(fmt.Sprintf("%d bytes", size), func(t *testing.T) {
			body := `{"results":[]}` + strings.Repeat(" ", size-len(`{"results":[]}`))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			got, err := SearchKnowledge(context.Background(), last9api.NewClient(srv.Client(), testConfig(srv.URL)), "e")
			if size <= 1<<20 {
				if err != nil || got.Results == nil {
					t.Fatalf("SearchKnowledge() = %#v, %v", got, err)
				}
				return
			}
			var tooLarge *last9api.ResponseTooLargeError
			if !errors.As(err, &tooLarge) || tooLarge.MaxBytes != 1<<20 {
				t.Fatalf("SearchKnowledge() error = %#v, want 1 MiB response limit", err)
			}
		})
	}
}

func testConfig(baseURL string) models.Config {
	return models.Config{APIBaseURL: baseURL, TokenManager: &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}}
}

func stringPtr(s string) *string { return &s }
