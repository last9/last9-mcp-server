package loops

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The Loops API refuses a viewer's write with a 403, with or without its error
// envelope. Every write tool must say the role was refused and nothing changed,
// never hint at credentials or report an unknown outcome the agent would retry.
func TestLoopsWriteTools_ViewerForbiddenFailsClosed(t *testing.T) {
	tools := []struct {
		name  string
		route string
		extra map[string]fakeResponse
		call  func(context.Context, *http.Client, string) (*mcp.CallToolResult, error)
		want  []string
	}{
		{
			name:  "create_loop",
			route: "POST /loops/loops",
			call: func(ctx context.Context, client *http.Client, url string) (*mcp.CallToolResult, error) {
				result, _, err := NewCreateLoopHandler(client, testCfg(url))(ctx, nil, CreateLoopArgs{TemplateSlug: "investigate-last9-alert"})
				return result, err
			},
			want: []string{"role", "nothing was created"},
		},
		{
			name:  "set_loop_lifecycle",
			route: "PATCH /loops/loops/loop-1",
			extra: map[string]fakeResponse{"GET /loops/loops/loop-1": {body: loopV3}},
			call: func(ctx context.Context, client *http.Client, url string) (*mcp.CallToolResult, error) {
				result, _, err := NewSetLoopLifecycleHandler(client, testCfg(url))(ctx, nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "published"})
				return result, err
			},
			want: []string{"role", "nothing was changed"},
		},
		{
			name:  "run_loop",
			route: "POST /loops/loops/loop-1/runs",
			call: func(ctx context.Context, client *http.Client, url string) (*mcp.CallToolResult, error) {
				result, _, err := NewRunLoopHandler(client, testCfg(url))(ctx, nil, RunLoopArgs{LoopID: "loop-1"})
				return result, err
			},
			want: []string{"role", "nothing was run"},
		},
		{
			name:  "preview_loop",
			route: "POST /loops/loops/test",
			call: func(ctx context.Context, client *http.Client, url string) (*mcp.CallToolResult, error) {
				result, _, err := NewPreviewLoopHandler(client, testCfg(url))(ctx, nil, PreviewLoopArgs{TemplateSlug: "investigate-last9-alert"})
				return result, err
			},
			want: []string{"role", "nothing was previewed"},
		},
		{
			name:  "delete_loop",
			route: "DELETE /loops/loops/loop-1",
			call: func(ctx context.Context, client *http.Client, url string) (*mcp.CallToolResult, error) {
				result, _, err := NewDeleteLoopHandler(client, testCfg(url))(ctx, nil, DeleteLoopArgs{LoopID: "loop-1", Confirm: true})
				return result, err
			},
			want: []string{"delete-scope", "nothing was deleted"},
		},
	}
	bodies := map[string]string{
		"envelope":    `{"error":{"code":"forbidden","message":"viewer role cannot modify loops"}}`,
		"no envelope": ``,
	}
	for _, tool := range tools {
		for bodyName, body := range bodies {
			t.Run(tool.name+"/"+bodyName, func(t *testing.T) {
				routes := map[string]fakeResponse{tool.route: {status: http.StatusForbidden, body: body}}
				for route, resp := range tool.extra {
					routes[route] = resp
				}
				api, srv := newFakeLoopsAPI(t, routes)
				result, err := tool.call(context.Background(), srv.Client(), srv.URL)
				if err != nil {
					t.Fatalf("err = %v, want an isError result", err)
				}
				text := resultText(t, result)
				if !result.IsError {
					t.Fatalf("not isError: %s", text)
				}
				for _, w := range tool.want {
					if !strings.Contains(text, w) {
						t.Fatalf("result %q missing %q", text, w)
					}
				}
				for _, bad := range []string{"credentials", "may or may not", ": ."} {
					if strings.Contains(text, bad) {
						t.Fatalf("result %q contains %q", text, bad)
					}
				}
				writes := 0
				for _, req := range api.seen() {
					if req.Method+" "+req.Path == tool.route {
						writes++
					}
				}
				if writes != 1 {
					t.Fatalf("sent %d writes, want exactly 1 (no retry after a 403)", writes)
				}
			})
		}
	}
}
