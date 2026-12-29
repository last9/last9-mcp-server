package exceptionfixer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCatalogSeparatesReadOnlyAndWriteTools(t *testing.T) {
	tools := Catalog()
	if len(tools) != 6 {
		t.Fatalf("expected 6 tools, got %d", len(tools))
	}
	readOnly := 0
	write := 0
	for _, tool := range tools {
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
