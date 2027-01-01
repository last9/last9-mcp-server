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
		switch r.URL.Path {
		case orgPrefix + "/loops/loops":
			_, _ = io.WriteString(w, `[]`)
		case orgPrefix + "/loops/connectors":
			_, _ = io.WriteString(w, `{"connectors":[{"slug":"slack","connected":true},{"slug":"github","connected":true}]}`)
		case orgPrefix + "/slack/channels":
			_, _ = io.WriteString(w, `{"channels":[{"id":"C1"}]}`)
		case orgPrefix + "/github/installation/repositories":
			_, _ = io.WriteString(w, `{"repositories":[{"id":1},{"id":2}],"total_count":2}`)
		default:
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := testCfg(srv.URL + orgPrefix)
	cfg.APIHost = "alpha.last9.io"
	result, _, err := NewGetLoopsStatusHandler(srv.Client(), cfg)(context.Background(), nil, emptyArgs{})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var st struct {
		Enabled             bool              `json:"enabled"`
		ConnectedConnectors []string          `json:"connected_connectors"`
		SlackChannelsCount  *int              `json:"slack_channels_count"`
		GitHubReposCount    *int              `json:"github_repos_count"`
		ConnectURLs         map[string]string `json:"connect_urls"`
	}
	if err := json.Unmarshal([]byte(text), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Enabled || strings.Join(st.ConnectedConnectors, ",") != "github,slack" {
		t.Fatalf("status = %s", text)
	}
	if st.SlackChannelsCount == nil || *st.SlackChannelsCount != 1 || st.GitHubReposCount == nil || *st.GitHubReposCount != 2 {
		t.Fatalf("counts = %s", text)
	}
	if st.ConnectURLs["slack"] != "https://alpha.last9.io/v2/organizations/acme/loops/connectors/slack" {
		t.Fatalf("connect_urls = %+v", st.ConnectURLs)
	}
}

// An agent must be able to tell "nothing connected" from "lookup failed": the
// first serves an empty list, the second omits the field and names it in
// readiness_unavailable.
func TestGetLoopsStatus_ReadinessEmptyVersusFailed(t *testing.T) {
	cases := []struct {
		name            string
		connectorsCode  int
		connectorsBody  string
		wantConnectors  string
		wantUnavailable string
	}{
		{name: "none connected", connectorsCode: http.StatusOK, connectorsBody: `{"connectors":[{"slug":"slack","connected":false}]}`, wantConnectors: `"connected_connectors":[]`},
		{name: "lookup failed", connectorsCode: http.StatusInternalServerError, connectorsBody: `{"error":"boom"}`, wantUnavailable: `"readiness_unavailable":["connected_connectors"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case orgPrefix + "/loops/loops":
					_, _ = io.WriteString(w, `[]`)
				case orgPrefix + "/loops/connectors":
					w.WriteHeader(tc.connectorsCode)
					_, _ = io.WriteString(w, tc.connectorsBody)
				case orgPrefix + "/slack/channels":
					_, _ = io.WriteString(w, `{"channels":[]}`)
				case orgPrefix + "/github/installation/repositories":
					_, _ = io.WriteString(w, `{"repositories":[]}`)
				default:
					t.Errorf("path = %q", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusBadRequest)
				}
			}))
			t.Cleanup(srv.Close)

			result, _, err := NewGetLoopsStatusHandler(srv.Client(), testCfg(srv.URL+orgPrefix))(context.Background(), nil, emptyArgs{})
			if err != nil {
				t.Fatal(err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if tc.wantConnectors != "" && !strings.Contains(text, tc.wantConnectors) {
				t.Fatalf("want %s in %s", tc.wantConnectors, text)
			}
			if tc.wantUnavailable == "" && strings.Contains(text, "readiness_unavailable") {
				t.Fatalf("unexpected readiness_unavailable in %s", text)
			}
			if tc.wantUnavailable != "" {
				if strings.Contains(text, "connected_connectors\":") {
					t.Fatalf("failed lookup must omit connected_connectors: %s", text)
				}
				if !strings.Contains(text, tc.wantUnavailable) {
					t.Fatalf("want %s in %s", tc.wantUnavailable, text)
				}
			}
		})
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

func TestListLoops_EnvironmentURLs(t *testing.T) {
	for _, tc := range []struct {
		name string
		host string
		want string
	}{
		{name: "alpha", host: "alpha.last9.io", want: "https://alpha.last9.io/v2/organizations/acme/loops/aut1"},
		{name: "prod", host: "app.last9.io", want: "https://app.last9.io/v2/organizations/acme/loops/aut1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `[{"id":"aut1","name":"One","enabled":false,"status":"draft","action_mode":"simulated"}]`)
			}))
			t.Cleanup(srv.Close)
			cfg := testCfg(srv.URL + orgPrefix)
			cfg.APIHost = tc.host
			result, _, err := NewListLoopsHandler(srv.Client(), cfg)(context.Background(), nil, ListLoopsArgs{})
			if err != nil {
				t.Fatal(err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("want URL %q in %s", tc.want, text)
			}
		})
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
