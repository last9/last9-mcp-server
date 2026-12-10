package loops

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

// orgPrefix mirrors the production APIBaseURL suffix so handler tests pin the
// full last9-api route.
const orgPrefix = "/api/v4/organizations/acme"

func testCfg(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		OrgSlug:    "acme",
		TokenManager: &auth.TokenManager{
			AccessToken: "tok",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestGetLoopsStatus_Enabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/loops" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(srv.Close)

	result, _, err := NewGetLoopsStatusHandler(srv.Client(), testCfg(srv.URL+orgPrefix))(context.Background(), nil, emptyArgs{})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var st map[string]any
	if err := json.Unmarshal([]byte(text), &st); err != nil {
		t.Fatal(err)
	}
	if st["enabled"] != true {
		t.Fatalf("status = %s", text)
	}
}

func TestGetLoopsStatus_NotEnabled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"LOOPS_NOT_ENABLED"}`)
	}))
	t.Cleanup(srv.Close)

	result, _, err := NewGetLoopsStatusHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, emptyArgs{})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"enabled":false`) || !strings.Contains(text, "LOOPS_NOT_ENABLED") {
		t.Fatalf("status = %s", text)
	}
}

func TestGetLoop_RequiresID(t *testing.T) {
	result, _, err := NewGetLoopHandler(http.DefaultClient, testCfg("http://unused"))(context.Background(), nil, GetLoopArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatal("expected tool error")
	}
}

// delete_loop's write-fault guidance tells agents a not-found get_loop means
// the delete landed, so get_loop must say "not found" like its write siblings.
func TestGetLoop_MissingLoopReportsNotFound(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops/loop-gone": {status: http.StatusNotFound, body: `{"error":{"code":"not_found","message":"No loop with id loop-gone."}}`},
	})
	result, _, err := NewGetLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, GetLoopArgs{LoopID: "loop-gone"})
	if err != nil {
		t.Fatalf("err = %v, want a not-found tool result", err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, `loop "loop-gone" not found`) {
		t.Fatalf("result = %s", text)
	}
}

func TestListLoops_HappyPath(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/loops" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `[{"id":"aut1","name":"One","enabled":false,"status":"draft","action_mode":"simulated"}]`)
	}))
	t.Cleanup(srv.Close)

	result, _, err := NewListLoopsHandler(srv.Client(), testCfg(srv.URL+orgPrefix))(context.Background(), nil, ListLoopsArgs{})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"count":1`) || !strings.Contains(text, "aut1") {
		t.Fatalf("list = %s", text)
	}
}
