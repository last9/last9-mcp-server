package dynprobes

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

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

// A rejected sensor URL may carry credentials in its userinfo or anywhere in an
// unparseable string, so the configuration error must never echo the value back.
func TestInvalidDynamicProbesURLIsNotEchoed(t *testing.T) {
	for _, raw := range []string{
		"ftp://u:url-secret@x.invalid",
		"http://u:url-secret@",
		"http://u:url-secret@[::bad",
		"url-secret",
	} {
		t.Run(raw, func(t *testing.T) {
			res, _, err := NewListDynamicProbesHandler(nil, models.Config{DynamicProbesURL: raw})(context.Background(), nil, ListDynamicProbesArgs{})
			if err != nil {
				t.Fatalf("list returned handler error: %v", err)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !res.IsError || !strings.Contains(text, "invalid LAST9_DYNAMIC_PROBES_URL") {
				t.Fatalf("IsError = %v, text %q; want the invalid-URL error", res.IsError, text)
			}
			if strings.Contains(text, "url-secret") {
				t.Fatalf("invalid URL error leaked the configured value: %s", text)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// probeToolErrors runs every probe tool against cfg and returns each one's error text,
// whether it surfaced as a tool error result or as a handler error (unknown write outcome).
func probeToolErrors(t *testing.T, client *http.Client, cfg models.Config) map[string]string {
	t.Helper()
	text := func(res *mcp.CallToolResult, err error) string {
		if err != nil {
			return err.Error()
		}
		if !res.IsError {
			t.Fatalf("tool succeeded, want an error: %+v", res)
		}
		return res.Content[0].(*mcp.TextContent).Text
	}
	ctx := context.Background()
	out := map[string]string{}
	res, _, err := NewListDynamicProbesHandler(client, cfg)(ctx, nil, ListDynamicProbesArgs{})
	out["list"] = text(res, err)
	res, _, err = NewGetDynamicProbeHandler(client, cfg)(ctx, nil, ProbeIDArgs{ProbeID: "probe-1"})
	out["get"] = text(res, err)
	res, _, err = NewCreateDynamicProbeHandler(client, cfg)(ctx, nil, CreateDynamicProbeArgs{ServiceName: "checkout"})
	out["create"] = text(res, err)
	res, _, err = NewDeleteDynamicProbeHandler(client, cfg)(ctx, nil, ProbeIDArgs{ProbeID: "probe-1"})
	out["delete"] = text(res, err)
	return out
}

// Credentials belong in LAST9_DYNAMIC_PROBES_TOKEN: Go keeps a URL's username in
// transport errors, so a base URL with userinfo, a query or a fragment is rejected
// before any request is sent.
func TestDynamicProbesURLRejectsUserinfoQueryAndFragment(t *testing.T) {
	for _, raw := range []string{
		"https://url-secret@example.invalid",
		"https://url-secret:@example.invalid",
		"https://user:url-secret@example.invalid",
		"https://example.invalid?token=url-secret",
		"https://example.invalid/#url-secret",
	} {
		t.Run(raw, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected request")
			})}
			for tool, text := range probeToolErrors(t, client, models.Config{DynamicProbesURL: raw}) {
				if !strings.Contains(text, "invalid LAST9_DYNAMIC_PROBES_URL") || strings.Contains(text, "url-secret") {
					t.Errorf("%s: %q; want the invalid-URL error without the configured value", tool, text)
				}
			}
			if calls != 0 {
				t.Fatalf("sent %d requests, want none", calls)
			}
		})
	}
}

// A transport failure must not repeat the request URL, whose path may carry a secret
// (an accepted base URL such as https://host/<secret>), in read or write tool output.
func TestDynamicProbeTransportErrorsDoNotEchoURL(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("injected dial failure")
	})}
	for tool, text := range probeToolErrors(t, client, models.Config{DynamicProbesURL: "https://sensor.invalid/url-secret"}) {
		if !strings.Contains(text, "injected dial failure") || strings.Contains(text, "url-secret") {
			t.Errorf("%s: %q; want the transport failure without the request URL", tool, text)
		}
	}
}

// Unwrapping *url.Error must keep a client timeout classifiable: a write that timed out
// may have been applied, so it stays an unknown outcome.
func TestDynamicProbeWriteTimeoutIsUnknownOutcome(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)

	client := &http.Client{Timeout: 50 * time.Millisecond}
	cfg := models.Config{DynamicProbesURL: srv.URL}
	_, _, createErr := NewCreateDynamicProbeHandler(client, cfg)(context.Background(), nil, CreateDynamicProbeArgs{ServiceName: "checkout"})
	_, _, deleteErr := NewDeleteDynamicProbeHandler(client, cfg)(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
	for tool, err := range map[string]error{"create": createErr, "delete": deleteErr} {
		var unknown *utils.WriteOutcomeUnknownError
		if !errors.As(err, &unknown) || unknown.Cause != "the request timed out" {
			t.Errorf("%s: err = %v; want an unknown outcome caused by the timeout", tool, err)
		}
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

// Valid JSON is not enough: a sensor or proxy answering `null`, a scalar, or the other
// operation's shape must not reach the agent as a probe list or probe.
func TestDynamicProbeReadsRequireProbeShape(t *testing.T) {
	tests := []struct {
		handler   string
		name      string
		response  string
		wantError bool
	}{
		{handler: "list", name: "empty list", response: `{"probes":[]}`},
		{handler: "list", name: "probes", response: `{"probes":[{"id":"probe-1","state":"armed"},{"id":"probe-2"}]}`},
		{handler: "list", name: "null", response: `null`, wantError: true},
		{handler: "list", name: "string", response: `"ok"`, wantError: true},
		{handler: "list", name: "number", response: `1`, wantError: true},
		{handler: "list", name: "boolean", response: `true`, wantError: true},
		{handler: "list", name: "bare array", response: `[]`, wantError: true},
		{handler: "list", name: "probe object", response: `{"id":"probe-1","captures":[]}`, wantError: true},
		{handler: "list", name: "null probes", response: `{"probes":null}`, wantError: true},
		{handler: "list", name: "probes not array", response: `{"probes":{"id":"probe-1"}}`, wantError: true},
		{handler: "list", name: "null entry", response: `{"probes":[null]}`, wantError: true},
		{handler: "list", name: "scalar entry", response: `{"probes":["probe-1"]}`, wantError: true},
		{handler: "list", name: "entry missing id", response: `{"probes":[{"state":"armed"}]}`, wantError: true},
		{handler: "list", name: "entry blank id", response: `{"probes":[{"id":" "}]}`, wantError: true},
		{handler: "list", name: "entry padded id", response: `{"probes":[{"id":"probe-1"},{"id":" probe-2"}]}`, wantError: true},
		{handler: "get", name: "probe", response: `{"id":"probe-1","captures":[]}`},
		{handler: "get", name: "probe without captures", response: `{"id":"probe-1","state":"armed"}`},
		{handler: "get", name: "null", response: `null`, wantError: true},
		{handler: "get", name: "string", response: `"ok"`, wantError: true},
		{handler: "get", name: "number", response: `1`, wantError: true},
		{handler: "get", name: "boolean", response: `false`, wantError: true},
		{handler: "get", name: "array", response: `[{"id":"probe-1"}]`, wantError: true},
		{handler: "get", name: "list object", response: `{"probes":[{"id":"probe-1"}]}`, wantError: true},
		{handler: "get", name: "missing id", response: `{"captures":[]}`, wantError: true},
		{handler: "get", name: "blank id", response: `{"id":""}`, wantError: true},
		{handler: "get", name: "non-string id", response: `{"id":7}`, wantError: true},
		{handler: "get", name: "other probe", response: `{"id":"probe-2","captures":[]}`, wantError: true},
		{handler: "get", name: "id differs by case", response: `{"id":"Probe-1","captures":[]}`, wantError: true},
		{handler: "get", name: "id padded", response: `{"id":" probe-1 ","captures":[]}`, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.handler+"/"+tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.response))
			}))
			defer srv.Close()

			cfg := models.Config{DynamicProbesURL: srv.URL}
			var res *mcp.CallToolResult
			var err error
			if tt.handler == "list" {
				res, _, err = NewListDynamicProbesHandler(srv.Client(), cfg)(context.Background(), nil, ListDynamicProbesArgs{})
			} else {
				res, _, err = NewGetDynamicProbeHandler(srv.Client(), cfg)(context.Background(), nil, ProbeIDArgs{ProbeID: "probe-1"})
			}
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if res.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v (text %q)", res.IsError, tt.wantError, text)
			}
			if !tt.wantError && text != tt.response {
				t.Fatalf("text = %q, want the sensor's body %q", text, tt.response)
			}
		})
	}
}

// A 404 on /debug/probes/<id> is ambiguous: the probe may be gone, or the sensor may not
// serve the probes API at all. Only a usable collection that omits the ID proves the former.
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
		{name: "probe gone", collectionCode: http.StatusOK, collectionBody: `{"probes":[]}`, want: `dynamic probe "probe-1" not found`, wantNot: "capability"},
		{name: "probe gone, others listed", collectionCode: http.StatusOK, collectionBody: `{"probes":[{"id":"probe-2"}]}`, want: `dynamic probe "probe-1" not found`, wantNot: "capability"},
		{name: "probe still listed", collectionCode: http.StatusOK, collectionBody: `{"probes":[{"id":"probe-2"},{"id":"probe-1"}]}`, want: `the sensor still lists dynamic probe "probe-1"`, wantNot: "not found"},
		{name: "probes API missing", collectionCode: http.StatusNotFound, collectionBody: `{"probes":[]}`, want: unavailable, wantNot: "probe-1"},
		{name: "collection null", collectionCode: http.StatusOK, collectionBody: `null`, want: unavailable, wantNot: "probe-1"},
		{name: "collection scalar", collectionCode: http.StatusOK, collectionBody: `"ok"`, want: unavailable, wantNot: "probe-1"},
		{name: "collection bare array", collectionCode: http.StatusOK, collectionBody: `[]`, want: unavailable, wantNot: "probe-1"},
		{name: "collection probe object", collectionCode: http.StatusOK, collectionBody: `{"id":"probe-2"}`, want: unavailable, wantNot: "probe-1"},
		{name: "collection entry missing id", collectionCode: http.StatusOK, collectionBody: `{"probes":[{}]}`, want: unavailable, wantNot: "probe-1"},
		{name: "collection lists requested id padded", collectionCode: http.StatusOK, collectionBody: `{"probes":[{"id":" probe-1 "}]}`, want: unavailable, wantNot: "probe-1"},
		{name: "collection lists other id padded", collectionCode: http.StatusOK, collectionBody: `{"probes":[{"id":"probe-2 "}]}`, want: unavailable, wantNot: "probe-1"},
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

// Writes must not follow redirects: Go re-sends a 301/302 as GET and a 307/308 replays the
// write to an unconfigured address. The endpoint already received the write, so a redirect
// is an unknown outcome: the caller must verify (list_dynamic_probes after a create,
// get_dynamic_probe after a delete) before retrying.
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

				if targetCalls != 0 {
					t.Fatalf("redirect target calls = %d, want 0", targetCalls)
				}
				if tt.redirect == 0 {
					if err != nil || res == nil || res.IsError {
						t.Fatalf("err = %v, res = %+v; want success", err, res)
					}
					return
				}
				var unknown *utils.WriteOutcomeUnknownError
				if !errors.As(err, &unknown) || !strings.Contains(err.Error(), "LAST9_DYNAMIC_PROBES_URL") {
					t.Fatalf("err = %v, res = %+v; want an unknown write outcome naming LAST9_DYNAMIC_PROBES_URL", err, res)
				}
			})
		}
	}
}

// Read redirects are ordinary tool errors: nothing was written, so a retry is safe.
func TestDynamicProbeReadsRejectRedirects(t *testing.T) {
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
	for handlerName, call := range handlers {
		for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
			t.Run(fmt.Sprintf("%s/%d", handlerName, code), func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, "/elsewhere", code)
				}))
				res, err := call(srv.Client(), models.Config{DynamicProbesURL: srv.URL})
				srv.Close()
				if err != nil || res == nil || !res.IsError {
					t.Fatalf("err = %v, res = %+v; want a tool error", err, res)
				}
				if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "LAST9_DYNAMIC_PROBES_URL") {
					t.Fatalf("text = %q, want it to name LAST9_DYNAMIC_PROBES_URL", text)
				}
			})
		}
	}
}

// Probe tools take no time range or service filter, so a timeout or rate limit must not
// relay the shared advice to narrow them: an agent cannot act on it.
func TestDynamicProbeBusyErrorsOmitQueryNarrowingAdvice(t *testing.T) {
	for _, code := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusGatewayTimeout} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(code)
			}))
			defer srv.Close()
			for tool, text := range probeToolErrors(t, srv.Client(), models.Config{DynamicProbesURL: srv.URL}) {
				if !strings.Contains(text, fmt.Sprintf("HTTP %d", code)) || strings.Contains(text, "time range") || strings.Contains(text, "filter") {
					t.Errorf("%s: %q; want the status without time-range or filter advice", tool, text)
				}
			}
		})
	}
}
