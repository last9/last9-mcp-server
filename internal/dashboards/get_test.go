package dashboards

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetDashboardHandler_RequiresRegion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dashboard": map[string]any{"id": "uuid-1", "name": "Test"},
		})
	}))
	defer srv.Close()

	cfg := testDashboardConfig(srv.URL)
	cfg.Region = ""

	handler := NewGetDashboardHandler(srv.Client(), cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1", Region: ""})
	if err == nil {
		t.Fatal("expected error for empty region")
	}
}

func TestGetDashboardHandler_SendsRegionQuery(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_ = json.NewEncoder(w).Encode(map[string]any{
			"dashboard": map[string]any{"id": "uuid-1", "name": "Test"},
		})
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1", Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, "region=us-east-1") {
		t.Fatalf("query %q", gotQuery)
	}
	refURL, ok := result.Meta["reference_url"].(string)
	if !ok {
		t.Fatalf("expected reference_url in meta, got %v", result.Meta)
	}
	if refURL != "https://app.last9.io/v2/organizations/test-org/dashboards/uuid-1" {
		t.Fatalf("reference_url %q", refURL)
	}
}

func TestGetDashboardHandler_UsesConfiguredRegionDefault(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		if r.URL.Path != fmt.Sprintf("/dashboards/%s", "uuid-1") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"dashboard": map[string]any{"id": "uuid-1"}})
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotQuery, "region=us-east-1") {
		t.Fatalf("query %q", gotQuery)
	}
}

func TestGetDashboardHandler_ReportsGenericForbiddenAsPermissionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"forbidden"}`))
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
	if err == nil {
		t.Fatal("expected permission error")
	}
	if !strings.Contains(err.Error(), "not permitted to access or modify dashboard") || strings.Contains(err.Error(), "readonly") {
		t.Fatalf("unexpected permission error: %q", err)
	}
}

func TestGetDashboardHandler_ServesLockStateAndAuthor(t *testing.T) {
	tests := []struct {
		name       string
		dashboard  string
		wantLocked bool
	}{
		{"locked", `{"id":"uuid-1","readonly":true,"created_by":"user-7"}`, true},
		{"unlocked", `{"id":"uuid-1","readonly":false,"created_by":"user-7"}`, false},
		{"omitted", `{"id":"uuid-1","created_by":"user-7"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = fmt.Fprintf(w, `{"dashboard":%s,"metadata":{"_type":"metrics","q":"a<b"}}`, tt.dashboard)
			}))
			defer srv.Close()

			handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
			if err != nil {
				t.Fatal(err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			var got struct {
				Locked     *bool           `json:"locked"`
				CreatedBy  string          `json:"created_by"`
				LockNotice string          `json:"lock_notice"`
				Dashboard  json.RawMessage `json:"dashboard"`
			}
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("%v: %s", err, text)
			}
			if got.Locked == nil || *got.Locked != tt.wantLocked || got.CreatedBy != "user-7" {
				t.Fatalf("locked/created_by wrong: %s", text)
			}
			if tt.wantLocked {
				for _, want := range []string{
					"dashboard is locked (created_by: user-7)",
					"do NOT edit it with patch_dashboard",
					"set_dashboard_lock",
					"create_dashboard",
				} {
					if !strings.Contains(got.LockNotice, want) {
						t.Fatalf("lock_notice %q missing %q", got.LockNotice, want)
					}
				}
			} else if got.LockNotice != "" || strings.Contains(text, `"lock_notice"`) {
				t.Fatalf("unlocked dashboard unexpectedly returned lock_notice: %s", text)
			}
			if string(got.Dashboard) != tt.dashboard || !strings.Contains(text, `"q":"a<b"`) {
				t.Fatalf("dashboard body not preserved: %s", text)
			}
		})
	}
}

func TestGetDashboardHandler_LockNoticeNamesOnlyServedTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","readonly":true,"created_by":"user-7"}}`))
	}))
	defer srv.Close()

	dashboardTools := []string{"patch_dashboard", "update_dashboard", "delete_dashboard", "set_dashboard_lock", "create_dashboard"}
	tests := []struct {
		name  string
		allow toolsets.Set
	}{
		{name: "read-only"},
		{name: "patch only", allow: toolsets.Set{"patch_dashboard": {}}},
		{name: "lock and create", allow: toolsets.Set{"set_dashboard_lock": {}, "create_dashboard": {}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testDashboardConfig(srv.URL)
			cfg.ToolFilter = toolsets.Filter{ReadOnly: true, AllowWrite: tt.allow}
			result, _, err := NewGetDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				LockNotice string `json:"lock_notice"`
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("%v: %s", err, text)
			}
			if !strings.Contains(got.LockNotice, "dashboard is locked (created_by: user-7)") || !strings.Contains(got.LockNotice, "org admin") {
				t.Fatalf("lock_notice %q lost the lock state or the unlock path", got.LockNotice)
			}
			for _, name := range dashboardTools {
				_, served := tt.allow[name]
				if named := strings.Contains(got.LockNotice, name); named != served {
					t.Errorf("lock_notice names %s = %v, served = %v: %q", name, named, served, got.LockNotice)
				}
			}
		})
	}
}

func TestGetDashboardHandler_AuthorOmittedIsNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1"}}`))
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"locked":false`) || !strings.Contains(text, `"created_by":null`) {
		t.Fatalf("text %s", text)
	}
}

func TestGetDashboardHandler_NormalizesEscapedHTMLCharacters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","name":"QA \u003c\u003e\u0026"}}`))
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"name":"QA <>&"`) {
		t.Fatalf("HTML characters were not preserved literally: %s", text)
	}
}

func TestGetDashboardHandler_NormalizationRoundTripsOtherText(t *testing.T) {
	// Literal escape text, quotes, backslashes and non-ASCII must survive the
	// decode/re-encode that unescapes <, > and &.
	name := `QA \` + `u003c <>& "q" \ é 🚀`
	wire, err := json.Marshal(map[string]any{"dashboard": map[string]any{"id": "uuid-1", "name": name}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wire)
	}))
	defer srv.Close()

	handler := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var got struct {
		Dashboard struct {
			Name string `json:"name"`
		} `json:"dashboard"`
	}
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("output is not valid JSON: %v: %s", err, text)
	}
	if got.Dashboard.Name != name {
		t.Fatalf("name = %q, want %q", got.Dashboard.Name, name)
	}
	if strings.Contains(text, `\`+`u0026`) || !strings.Contains(text, `<>&`) {
		t.Fatalf("HTML characters were not preserved literally: %s", text)
	}
}
