package exceptionfixer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/prompts"
)

func TestCatalogSeparatesReadOnlyAndWriteTools(t *testing.T) {
	tools := Catalog()
	if len(tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(tools))
	}
	wantDescriptions := map[string]string{
		ToolListCandidates:  prompts.ListExceptionFixCandidatesDescription,
		ToolInvestigateCase: prompts.InvestigateExceptionCaseDescription,
		ToolPreviewFix:      prompts.PreviewExceptionFixDescription,
		ToolRequestPR:       prompts.RequestExceptionFixPRDescription,
		ToolGetStatus:       prompts.GetExceptionFixStatusDescription,
		ToolCancelFix:       prompts.CancelExceptionFixDescription,
	}
	readOnly := 0
	write := 0
	for _, tool := range tools {
		if want, ok := wantDescriptions[tool.Name]; !ok || tool.Description == "" || tool.Description != want {
			t.Fatalf("unexpected description for %s: got %q, want %q", tool.Name, tool.Description, want)
		}
		if tool.ReadOnly {
			readOnly++
		} else {
			write++
		}
	}
	if readOnly != 4 || write != 2 {
		t.Fatalf("expected 4 read-only and 2 write tools, got %d/%d", readOnly, write)
	}
}

func TestClientCallsVersionedAPIEndpoints(t *testing.T) {
	var seenMethod, seenPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-LAST9-API-TOKEN") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("unexpected Authorization header: %q", got)
		}
		seenMethod = r.Method
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{}, "has_more": false})
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, OrgSlug: "acme", AuthHeader: "Bearer tok"}
	res, err := c.ListCandidates(context.Background(), ListCandidatesRequest{
		ClusterID: "c1", From: 100, To: 200, PageSize: 25, IncludeExcluded: true,
	})
	if err != nil {
		t.Fatalf("ListCandidates failed: %v", err)
	}
	if seenMethod != http.MethodPost || seenPath != "/v4/organizations/acme/exceptions/fix-candidates" {
		t.Fatalf("unexpected request: %s %s", seenMethod, seenPath)
	}
	if res["has_more"] != false {
		t.Fatalf("unexpected response: %+v", res)
	}

	if _, err := c.GetCaseStatus(context.Background(), "case-123"); err != nil {
		t.Fatalf("GetCaseStatus failed: %v", err)
	}
	if seenMethod != http.MethodGet || seenPath != "/v4/organizations/acme/exceptions/cases/case-123" {
		t.Fatalf("unexpected case status request: %s %s", seenMethod, seenPath)
	}

	if _, err := c.CancelProposal(context.Background(), "prop-456"); err != nil {
		t.Fatalf("CancelProposal failed: %v", err)
	}
	if seenMethod != http.MethodPost || seenPath != "/v4/organizations/acme/exceptions/proposals/prop-456/cancel" {
		t.Fatalf("unexpected cancel request: %s %s", seenMethod, seenPath)
	}
}

func TestClientSanitizesUpstreamErrorsAndValidatesInputs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("fixture backend diagnostic"))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL, OrgSlug: "acme", AuthHeader: "Bearer tok", HTTPClient: srv.Client()}

	for name, call := range map[string]func() error{
		"GetCaseStatus": func() error {
			_, err := c.GetCaseStatus(context.Background(), "case-123")
			return err
		},
		"ListCandidates": func() error {
			_, err := c.ListCandidates(context.Background(), ListCandidatesRequest{ClusterID: "c1", From: 100, To: 200})
			return err
		},
		"CancelProposal": func() error {
			_, err := c.CancelProposal(context.Background(), "prop-456")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil {
				t.Fatal("expected error on HTTP 500")
			}
			if strings.Contains(err.Error(), "fixture backend diagnostic") {
				t.Fatalf("error leaked raw upstream diagnostic: %v", err)
			}
		})
	}

	if _, err := (&Client{}).GetCaseStatus(context.Background(), "case-123"); err == nil {
		t.Fatal("expected error when BaseURL and OrgSlug are missing")
	}
	if _, err := c.GetCaseStatus(context.Background(), "  "); err == nil || !strings.Contains(err.Error(), "case_id is required") {
		t.Fatalf("unexpected validation error for blank case_id: %v", err)
	}
	if _, err := c.CancelProposal(context.Background(), "  "); err == nil || !strings.Contains(err.Error(), "proposal_id is required") {
		t.Fatalf("unexpected validation error for blank proposal_id: %v", err)
	}
}
