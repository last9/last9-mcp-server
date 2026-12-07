package loops

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type recordedRequest struct {
	Method string
	Path   string
	Body   map[string]any
}

// fakeLoopsAPI answers by "METHOD path" and records every request it saw.
type fakeLoopsAPI struct {
	mu       sync.Mutex
	requests []recordedRequest
}

type fakeResponse struct {
	status int
	body   string
}

func newFakeLoopsAPI(t *testing.T, routes map[string]fakeResponse) (*fakeLoopsAPI, *httptest.Server) {
	t.Helper()
	api := &fakeLoopsAPI{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recordedRequest{Method: r.Method, Path: r.URL.Path}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			if err := json.Unmarshal(raw, &rec.Body); err != nil {
				t.Errorf("request body is not a JSON object: %s", raw)
			}
		}
		api.mu.Lock()
		api.requests = append(api.requests, rec)
		api.mu.Unlock()
		resp, ok := routes[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if resp.status != 0 {
			w.WriteHeader(resp.status)
		}
		_, _ = io.WriteString(w, resp.body)
	}))
	t.Cleanup(srv.Close)
	return api, srv
}

func (a *fakeLoopsAPI) seen() []recordedRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]recordedRequest(nil), a.requests...)
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		t.Fatal("empty result")
	}
	return result.Content[0].(*mcp.TextContent).Text
}
