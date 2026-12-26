package dynprobes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDynamicProbeClientRedactsUpstreamErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `rejected token=secret-value customer@example.com`, http.StatusBadRequest)
	}))
	defer srv.Close()

	res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(context.Background(), nil, ListDynamicProbesArgs{})
	if err != nil {
		t.Fatalf("list returned handler error: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, "secret-value") {
		t.Fatalf("upstream error leaked secret: %s", text)
	}
}

// Read tools must only report success for a usable JSON body: an empty, malformed or
// truncated success would let an agent treat a missing list or probe as valid data.
func TestDynamicProbeReadsRejectUnusableSuccess(t *testing.T) {
	handlers := map[string]func(*http.Client, models.Config) (*mcp.CallToolResult, error){
		"list": func(c *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			res, _, err := NewListDynamicProbesHandler(c, cfg)(context.Background(), nil, ListDynamicProbesArgs{})
			return res, err
		},
		"get": func(c *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			res, _, err := NewGetDynamicProbeHandler(c, cfg)(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
			return res, err
		},
	}
	tests := []struct {
		name      string
		status    int
		response  string
		wantError bool
	}{
		{name: "valid", status: http.StatusOK, response: `{"probes":[],"id":"probe-1"}`},
		{name: "no content", status: http.StatusNoContent, wantError: true},
		{name: "empty body", status: http.StatusOK, wantError: true},
		{name: "whitespace body", status: http.StatusOK, response: " \n", wantError: true},
		{name: "malformed", status: http.StatusOK, response: `{"probes":[`, wantError: true},
		{name: "over limit", status: http.StatusOK, response: `{"probes":"` + strings.Repeat("x", maxRespBytes) + `"}`, wantError: true},
	}
	for handlerName, call := range handlers {
		for _, tt := range tests {
			t.Run(handlerName+"/"+tt.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tt.status)
					_, _ = w.Write([]byte(tt.response))
				}))
				defer srv.Close()

				res, err := call(srv.Client(), models.Config{DynamicProbesURL: srv.URL})
				if err != nil {
					t.Fatalf("handler error: %v", err)
				}
				if res.IsError != tt.wantError {
					t.Fatalf("IsError = %v, want %v (text %q)", res.IsError, tt.wantError, res.Content[0].(*mcp.TextContent).Text)
				}
			})
		}
	}
}

// A 404 on /debug/probes/<id> is ambiguous: the probe may be gone, or the sensor may not
// serve the probes API at all. Only a collection endpoint answering with usable JSON
// proves the former.
func testProbeItemNotFound(t *testing.T, newHandler func(*http.Client, models.Config) mcp.ToolHandlerFor[ProbeIDArgs, any]) {
	t.Helper()
	const unavailable = "capability may be unavailable"
	tests := []struct {
		name           string
		collectionCode int
		collectionBody string
		want           string
		wantNot        string
	}{
		{name: "probe gone", collectionCode: http.StatusOK, collectionBody: `[]`, want: `dynamic probe "probe-1" not found`, wantNot: "capability"},
		{name: "probes API missing", collectionCode: http.StatusNotFound, collectionBody: `[]`, want: unavailable, wantNot: "probe-1"},
		{name: "collection no content", collectionCode: http.StatusNoContent, want: unavailable, wantNot: "probe-1"},
		{name: "collection empty body", collectionCode: http.StatusOK, want: unavailable, wantNot: "probe-1"},
		{name: "collection whitespace body", collectionCode: http.StatusOK, collectionBody: " \n", want: unavailable, wantNot: "probe-1"},
		{name: "collection malformed", collectionCode: http.StatusOK, collectionBody: `{"probes":[`, want: unavailable, wantNot: "probe-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/debug/probes" && r.Method == http.MethodGet {
					w.WriteHeader(tt.collectionCode)
					_, _ = w.Write([]byte(tt.collectionBody))
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()

			handler := newHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})
			res, _, err := handler(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
			if err != nil || res == nil || !res.IsError {
				t.Fatalf("want tool error, got err=%v res=%+v", err, res)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tt.want) || strings.Contains(text, tt.wantNot) {
				t.Fatalf("text = %q, want it to contain %q and not %q", text, tt.want, tt.wantNot)
			}
		})
	}
}

// Writes must not follow redirects: Go re-sends a 301/302 as GET, so a redirected delete
// could report success while the probe stays armed, and a 307/308 would replay the write
// against an address nobody configured.
func TestDynamicProbeWritesRejectRedirects(t *testing.T) {
	handlers := map[string]func(*http.Client, models.Config) (*mcp.CallToolResult, error){
		"create": func(c *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			res, _, err := NewCreateDynamicProbeHandler(c, cfg)(context.Background(), nil, CreateDynamicProbeArgs{ServiceName: "checkout"})
			return res, err
		},
		"delete": func(c *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			res, _, err := NewDeleteDynamicProbeHandler(c, cfg)(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
			return res, err
		},
	}
	tests := []struct {
		name     string
		redirect int
	}{
		{name: "direct success"},
		{name: "301", redirect: http.StatusMovedPermanently},
		{name: "302", redirect: http.StatusFound},
		{name: "307", redirect: http.StatusTemporaryRedirect},
		{name: "308", redirect: http.StatusPermanentRedirect},
	}
	for handlerName, call := range handlers {
		for _, tt := range tests {
			t.Run(handlerName+"/"+tt.name, func(t *testing.T) {
				targetCalls := 0
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/elsewhere" {
						targetCalls++
					} else if tt.redirect != 0 {
						http.Redirect(w, r, "/elsewhere", tt.redirect)
						return
					}
					_, _ = w.Write([]byte(`{"id":"probe-1"}`))
				}))
				res, err := call(srv.Client(), models.Config{DynamicProbesURL: srv.URL})
				srv.Close()

				wantFailed := tt.redirect != 0
				if failed := err != nil || res.IsError; failed != wantFailed || targetCalls != 0 {
					t.Fatalf("failed = %v (err %v, res %+v), redirect target calls = %d; want failed = %v and no target calls",
						failed, err, res, targetCalls, wantFailed)
				}
			})
		}
	}
}
