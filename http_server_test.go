package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestStatelessStreamableHandler verifies the HTTP handler runs in stateless
// mode: a request carrying an Mcp-Session-Id that this instance never issued
// must still succeed instead of returning 404 "session not found". This is what
// makes running more than one replica behind a load balancer safe — in stateful
// mode a follow-up request routed to a different pod than the one that handled
// initialize fails, surfacing to clients as "tools fetch failed". A regression
// back to stateful mode (opts nil / Stateless:false) fails this test.
func TestStatelessStreamableHandler(t *testing.T) {
	srv, err := last9mcp.NewServerWithOptions("test", "0", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	ts := httptest.NewServer(srv.NewStreamableHTTPHandler(&mcp.StreamableHTTPOptions{Stateless: true}))
	defer ts.Close()

	t.Run("tools/list with unknown session returns 200, not 404", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
		req, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		// A session id this instance never created — the exact multi-replica case.
		req.Header.Set("Mcp-Session-Id", "session-this-instance-never-issued")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(resp.Body)

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("got HTTP %d, want 200 (stateful mode would 404 here); body: %s",
				resp.StatusCode, respBody)
		}
		if strings.Contains(string(respBody), "session not found") {
			t.Fatalf("response contains 'session not found' — handler is stateful, not stateless; body: %s", respBody)
		}
	})

	t.Run("GET SSE stream returns 405 in stateless mode", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		req.Header.Set("Accept", "text/event-stream")

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()

		// Stateless mode has no per-session push channel, so GET is 405.
		// Stateful mode would open a 200 SSE stream instead.
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("got HTTP %d, want 405", resp.StatusCode)
		}
	})
}

func TestStatelessHTTPUserToken(t *testing.T) {
	// forged has valid claims but the API refuses it, as it would a bad signature.
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"http://127.0.0.1"}, "forged": true})
	var mu sync.Mutex
	seen := map[string]string{}
	verified := map[string]int{}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		token := r.Header.Get("X-LAST9-API-TOKEN")
		if r.URL.Path == "/datasources" {
			verified[token]++
			if token == "Bearer "+forged {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		} else {
			seen[r.URL.Query().Get("id")] = token
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer api.Close()

	cfg := models.Config{HTTPMode: true, APIBaseURL: api.URL, UserTokenFallback: false, TokenManager: &auth.TokenManager{}}
	srv, err := last9mcp.NewServerWithOptions("test", "0", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	srv.Server.AddReceivingMiddleware(userTokenMiddleware(cfg, newUserTokenVerifier(apiUserTokenCheck(cfg))))
	mcp.AddTool(srv.Server, &mcp.Tool{Name: "probe"}, func(ctx context.Context, _ *mcp.CallToolRequest, in struct {
		ID string `json:"id"`
	}) (*mcp.CallToolResult, any, error) {
		err := last9api.NewClient(api.Client(), cfg).Do(ctx, "probe", last9api.Request{Method: http.MethodGet, Path: "/probe?id=" + in.ID}, nil)
		return &mcp.CallToolResult{}, nil, err
	})
	ts := httptest.NewServer(srv.NewStreamableHTTPHandler(&mcp.StreamableHTTPOptions{Stateless: true}))
	defer ts.Close()

	post := func(body string, bearer ...string) map[string]any {
		t.Helper()
		result, err := postMCPTestRequest(ts.Client(), ts.URL, body, bearer...)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	for _, body := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	} {
		if result := post(body); result["error"] != nil {
			t.Fatalf("tokenless request failed: %v", result["error"])
		}
	}
	if result := post(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"probe","arguments":{"id":"missing"}}}`); !isToolError(result, "user token required") {
		t.Fatalf("tokenless call was not a tool error: %v", result)
	}

	tokens := []string{
		testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{api.URL}}),
		testUserJWT(t, map[string]any{"exp": time.Now().Add(2 * time.Hour).Unix(), "aud": []string{api.URL}}),
	}
	results := make([]map[string]any, len(tokens))
	errs := make([]error, len(tokens))
	var wg sync.WaitGroup
	for i, token := range tokens {
		wg.Go(func() {
			body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": i + 4, "method": "tools/call", "params": map[string]any{"name": "probe", "arguments": map[string]any{"id": string(rune('a' + i))}, "_meta": map[string]any{"last9_user_token": token}}})
			if err != nil {
				errs[i] = err
				return
			}
			results[i], errs[i] = postMCPTestRequest(ts.Client(), ts.URL, string(body))
		})
	}
	wg.Wait()
	for i, result := range results {
		if errs[i] != nil {
			t.Fatalf("call %d: %v", i, errs[i])
		}
		if result["error"] != nil {
			t.Fatalf("call %d: %v", i, result["error"])
		}
	}
	if result := post(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"probe","arguments":{"id":"header"}}}`, tokens[0]); result["error"] != nil {
		t.Fatalf("header call: %v", result["error"])
	}
	if result := post(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"probe","arguments":{"id":"forged"}}}`, forged); !isToolError(result, "user token rejected: unauthorized") {
		t.Fatalf("forged token call was not rejected: %v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen["a"] != "Bearer "+tokens[0] || seen["b"] != "Bearer "+tokens[1] || seen["header"] != "Bearer "+tokens[0] {
		t.Fatalf("downstream tokens did not match their calls: %v", seen)
	}
	if _, ran := seen["forged"]; ran {
		t.Fatal("tool ran with a token the API refused")
	}
	// One verification per token: the header call reused tokens[0]'s.
	if verified["Bearer "+tokens[0]] != 1 || verified["Bearer "+tokens[1]] != 1 || verified["Bearer "+forged] != 1 {
		t.Fatalf("verification calls per token = %v, want 1 each", verified)
	}
}

// isToolError reports whether a decoded JSON-RPC response is a tools/call
// result with isError set and text containing want.
func isToolError(response map[string]any, want string) bool {
	result, _ := response["result"].(map[string]any)
	if result == nil || result["isError"] != true {
		return false
	}
	raw, _ := json.Marshal(result["content"])
	return strings.Contains(string(raw), want)
}

// TestNarrowedToolsetServersEnforceUserToken pins that every server main
// builds under --http, startup and per-request narrowed ones alike, runs the
// user token middleware: a narrowed request must not bypass strict mode.
func TestNarrowedToolsetServersEnforceUserToken(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.HTTPMode = true
	cfg.UserTokenFallback = false
	cfg.Datasources = []models.DatasourceInfo{{Name: "startup-cached-datasource", IsDefault: true}}
	ts, builds := newToolsetHTTPServerFor(t, cfg, "all")
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_datasources","arguments":{}}}`
	for _, header := range []string{"", "investigate"} {
		_, body := postRPC(t, ts, header, "", call, nil)
		if !strings.Contains(body, "user token required") || strings.Contains(body, "startup-cached-datasource") {
			t.Errorf("toolsets %q: tokenless call was not rejected: %s", header, body)
		}
	}
	if got := builds.Load(); got != 2 {
		t.Fatalf("builds = %d, want startup plus one narrowed server", got)
	}
}

// TestStrictModeGuardsStartupCachedDatasources pins that list_datasources,
// which answers from data cached at startup under the server's credentials,
// is released only to a token the API accepts: valid claims are not enough.
func TestStrictModeGuardsStartupCachedDatasources(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer api.Close()
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": api.URL})
	expired := testUserJWT(t, map[string]any{"exp": int64(1), "aud": api.URL})
	for _, shadow := range []bool{false, true} {
		cfg := testToolRegistrationConfig()
		cfg.APIBaseURL = api.URL
		cfg.HTTPMode = true
		cfg.UserTokenFallback = shadow
		cfg.Datasources = []models.DatasourceInfo{{Name: "startup-cached-datasource", IsDefault: true}}
		ts, _ := newToolsetHTTPServerFor(t, cfg, "all")
		for _, tc := range []struct{ name, token, want string }{
			{"missing", "", "user token required"},
			{"expired", expired, "user token rejected: expired"},
			{"forged", forged, "user token rejected: unauthorized"},
		} {
			params := map[string]any{"name": "list_datasources", "arguments": map[string]any{}}
			if tc.token != "" {
				params["_meta"] = map[string]any{"last9_user_token": tc.token}
			}
			call, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
			for _, header := range []string{"", "investigate"} {
				_, body := postRPC(t, ts, header, "", string(call), nil)
				exposed := strings.Contains(body, "startup-cached-datasource")
				if shadow && !exposed {
					t.Errorf("shadow %s toolsets %q: cached datasource not served: %s", tc.name, header, body)
				}
				if !shadow && (exposed || !strings.Contains(body, tc.want)) {
					t.Errorf("strict %s toolsets %q: want rejection %q without cached data: %s", tc.name, header, tc.want, body)
				}
			}
		}
	}
}

// TestHandleHealthReportsBuildVersion pins that /health reports the ldflag
// Version var, not a hardcoded literal (this regressed once before).
func TestHandleHealthReportsBuildVersion(t *testing.T) {
	// Mutates the package-global Version: this test must not run under
	// t.Parallel() alongside anything that reads Version.
	const sentinel = "9.9.9-test-version"
	orig := Version
	Version = sentinel
	t.Cleanup(func() { Version = orig })

	// Wire /health exactly as HTTPServer.Start does.
	h := &HTTPServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", h.handleHealth)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got status %d, want 200; body: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("got Content-Type %q, want application/json", ct)
	}

	var got map[string]string
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode health body %q: %v", body, err)
	}

	if got["status"] != "healthy" {
		t.Errorf("status = %q, want healthy", got["status"])
	}
	if got["server"] != "last9-mcp" {
		t.Errorf("server = %q, want last9-mcp", got["server"])
	}
	if got["version"] != sentinel {
		t.Errorf("version = %q, want %q (the package-level Version var)", got["version"], sentinel)
	}
}

func TestServerCardMatchesDiscovery(t *testing.T) {
	const sentinel = "9.9.9-test-version"
	orig := Version
	Version = sentinel
	t.Cleanup(func() { Version = orig })

	server, err := buildServer(testToolRegistrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	ts := httptest.NewServer(NewHTTPServer(server, models.Config{}, nil).Handler())
	defer ts.Close()

	var discover struct {
		SupportedVersions []string `json:"supportedVersions"`
		Meta              struct {
			ServerInfo mcp.Implementation `json:"io.modelcontextprotocol/serverInfo"`
		} `json:"_meta"`
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "server/discover")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	payload := string(raw)
	if i := strings.Index(payload, "data: "); i >= 0 {
		payload = strings.SplitN(payload[i+len("data: "):], "\n", 2)[0]
	}
	var rpc struct {
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal([]byte(payload), &rpc); err != nil {
		t.Fatalf("decode server/discover envelope %q: %v", raw, err)
	}
	if len(rpc.Result) == 0 {
		t.Fatalf("server/discover returned no result: %s", raw)
	}
	if err := json.Unmarshal(rpc.Result, &discover); err != nil {
		t.Fatalf("decode server/discover response: %v", err)
	}

	manifestBody, err := os.ReadFile("server.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Description string `json:"description"`
		Icons       []struct {
			Src      string   `json:"src"`
			MIMEType string   `json:"mimeType"`
			Sizes    []string `json:"sizes"`
		} `json:"icons"`
		Remotes []struct {
			URL string `json:"url"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(manifestBody, &manifest); err != nil {
		t.Fatalf("decode server.json: %v", err)
	}
	if len(manifest.Remotes) != 1 {
		t.Fatalf("server.json remotes = %+v", manifest.Remotes)
	}
	if len(manifest.Icons) != 1 {
		t.Fatalf("server.json icons = %+v", manifest.Icons)
	}
	if !strings.Contains(strings.ToLower(manifest.Description), "profiles") {
		t.Errorf("server.json description = %q, want profiles mentioned", manifest.Description)
	}

	for _, path := range []string{"/server-card", "/mcp/server-card"} {
		t.Run(path, func(t *testing.T) {
			resp, err := ts.Client().Get(ts.URL + path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want 200: %s", resp.StatusCode, body)
			}
			if got := resp.Header.Get("Content-Type"); got != "application/mcp-server-card+json" {
				t.Errorf("Content-Type = %q", got)
			}
			if got := resp.Header.Get("ETag"); got == "" {
				t.Error("ETag is empty")
			}
			var card struct {
				Name        string `json:"name"`
				Version     string `json:"version"`
				Description string `json:"description"`
				Icons       []struct {
					Src      string   `json:"src"`
					MIMEType string   `json:"mimeType"`
					Sizes    []string `json:"sizes"`
				} `json:"icons"`
				Remotes []struct {
					Type                      string   `json:"type"`
					URL                       string   `json:"url"`
					SupportedProtocolVersions []string `json:"supportedProtocolVersions"`
					Variables                 map[string]struct {
						Description string `json:"description"`
						IsRequired  bool   `json:"isRequired"`
					} `json:"variables"`
				} `json:"remotes"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
				t.Fatal(err)
			}
			if card.Name != discover.Meta.ServerInfo.Name || card.Version != discover.Meta.ServerInfo.Version {
				t.Errorf("card identity = %s@%s, discover identity = %s@%s", card.Name, card.Version, discover.Meta.ServerInfo.Name, discover.Meta.ServerInfo.Version)
			}
			if !strings.Contains(strings.ToLower(card.Description), "profiles") {
				t.Errorf("card description = %q, want profiles mentioned", card.Description)
			}
			if len(card.Icons) != 1 || card.Icons[0].Src != manifest.Icons[0].Src || card.Icons[0].MIMEType != manifest.Icons[0].MIMEType || !slices.Equal(card.Icons[0].Sizes, manifest.Icons[0].Sizes) {
				t.Errorf("card icons = %+v, server.json icons = %+v", card.Icons, manifest.Icons)
			}
			if len(card.Remotes) != 1 || card.Remotes[0].Type != "streamable-http" {
				t.Fatalf("remotes = %+v", card.Remotes)
			}
			if card.Remotes[0].URL != manifest.Remotes[0].URL {
				t.Errorf("card remote URL = %q, server.json remote URL = %q", card.Remotes[0].URL, manifest.Remotes[0].URL)
			}
			if len(card.Remotes[0].Variables) != 0 {
				t.Errorf("card remote variables = %+v, want none", card.Remotes[0].Variables)
			}
			if !slices.Equal(card.Remotes[0].SupportedProtocolVersions, discover.SupportedVersions) {
				t.Errorf("card protocols = %v, discover protocols = %v", card.Remotes[0].SupportedProtocolVersions, discover.SupportedVersions)
			}
		})
	}
}

func TestServerCardConditionalRequestCORSPreflight(t *testing.T) {
	server, err := buildServer(testToolRegistrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	ts := httptest.NewServer(NewHTTPServer(server, models.Config{}, nil).Handler())
	defer ts.Close()

	for _, path := range []string{"/server-card", "/mcp/server-card"} {
		t.Run(path, func(t *testing.T) {
			get, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
			get.Header.Set("Origin", "https://client.example")
			resp, err := ts.Client().Do(get)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET status = %d, want 200", resp.StatusCode)
			}
			etag := resp.Header.Get("ETag")
			if etag == "" {
				t.Fatal("GET ETag is empty")
			}

			preflight, _ := http.NewRequest(http.MethodOptions, ts.URL+path, nil)
			preflight.Header.Set("Origin", "https://client.example")
			preflight.Header.Set("Access-Control-Request-Method", http.MethodGet)
			preflight.Header.Set("Access-Control-Request-Headers", "if-none-match")
			resp, err = ts.Client().Do(preflight)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNoContent {
				t.Fatalf("OPTIONS status = %d, want 204", resp.StatusCode)
			}
			if got := resp.Header.Get("Access-Control-Allow-Methods"); got != http.MethodGet {
				t.Errorf("Access-Control-Allow-Methods = %q, want GET", got)
			}
			if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(got), "if-none-match") {
				t.Errorf("Access-Control-Allow-Headers = %q, want If-None-Match", got)
			}

			conditional, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
			conditional.Header.Set("Origin", "https://client.example")
			conditional.Header.Set("If-None-Match", etag)
			resp, err = ts.Client().Do(conditional)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusNotModified {
				t.Errorf("conditional GET status = %d, want 304", resp.StatusCode)
			}
			if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
				t.Errorf("conditional GET Access-Control-Allow-Origin = %q, want *", got)
			}
		})
	}
}

// newToolsetHTTPServer serves --http with startup toolsets spec through
// main's per-request builder and counts how many MCP servers it builds.
func newToolsetHTTPServer(t *testing.T, spec string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return newToolsetHTTPServerFor(t, testToolRegistrationConfig(), spec)
}

func newToolsetHTTPServerFor(t *testing.T, cfg models.Config, spec string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	allowed, err := toolsets.Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ToolFilter.Tools = allowed
	builds := &atomic.Int32{}
	buildFor := toolsetServerBuilder(cfg)
	build := func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		builds.Add(1)
		return buildFor(allowed)
	}
	startup, err := build(allowed)
	if err != nil {
		t.Fatal(err)
	}
	h := NewHTTPServer(startup, cfg, build)
	ts := httptest.NewServer(h.Handler())
	t.Cleanup(ts.Close)
	return ts, builds
}

// postRPC posts one JSON-RPC body with an optional toolsets header and query,
// and decodes the result into out when the server answers 200.
func postRPC(t *testing.T, ts *httptest.Server, header, query, body string, out any) (int, string) {
	t.Helper()
	url, headers := rpcTarget(ts, header, query)
	return postRPCWithHeaders(t, url, headers, body, out)
}

func rpcTarget(ts *httptest.Server, header, query string) (string, []string) {
	url := ts.URL + "/mcp"
	if query != "" {
		url += "?toolsets=" + query
	}
	if header == "" {
		return url, nil
	}
	return url, []string{header}
}

// postRPCWithHeaders sends each of headers as a separate X-Last9-Toolsets line.
func postRPCWithHeaders(t *testing.T, url string, headers []string, body string, out any) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for _, header := range headers {
		req.Header.Add("X-Last9-Toolsets", header)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, string(raw)
	}
	payload := string(raw)
	if i := strings.Index(payload, "data: "); i >= 0 {
		payload = strings.SplitN(payload[i+len("data: "):], "\n", 2)[0]
	}
	rpc := struct {
		Result any `json:"result"`
	}{Result: out}
	if err := json.Unmarshal([]byte(payload), &rpc); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return resp.StatusCode, string(raw)
}

// listTools posts tools/list with an optional toolsets header and query.
func listTools(t *testing.T, ts *httptest.Server, header, query string) (int, string, map[string]bool) {
	t.Helper()
	url, headers := rpcTarget(ts, header, query)
	return listToolsWithHeaders(t, url, headers)
}

func listToolsWithHeaders(t *testing.T, url string, headers []string) (int, string, map[string]bool) {
	t.Helper()
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	status, body := postRPCWithHeaders(t, url, headers, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, &result)
	if status != http.StatusOK {
		return status, body, nil
	}
	names := map[string]bool{}
	for _, tool := range result.Tools {
		names[tool.Name] = true
	}
	return status, body, names
}

func assertTools(t *testing.T, got map[string]bool, want, deny []string) {
	t.Helper()
	for _, name := range want {
		if !got[name] {
			t.Errorf("tools/list missing %s", name)
		}
	}
	for _, name := range deny {
		if got[name] {
			t.Errorf("tools/list serves %s", name)
		}
	}
}

func TestHTTPToolsetsPerRequest(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "logs,alerts")
	core := []string{"get_current_time", "get_workspace_overview"}

	tests := []struct {
		name          string
		header, query string
		want, deny    []string
	}{
		{name: "no header serves the startup set", want: append([]string{"get_logs", "get_alerts"}, core...), deny: []string{"get_traces"}},
		{name: "header narrows", header: "logs", want: append([]string{"get_logs"}, core...), deny: []string{"get_alerts", "get_traces"}},
		{name: "header cannot widen", header: "traces", want: core, deny: []string{"get_traces", "get_logs", "get_alerts"}},
		{name: "header all keeps the startup set", header: "all", want: []string{"get_logs", "get_alerts"}, deny: []string{"get_traces"}},
		{name: "query param narrows", query: "alerts", want: append([]string{"get_alerts"}, core...), deny: []string{"get_logs"}},
		{name: "header beats query param", header: "logs", query: "alerts", want: []string{"get_logs"}, deny: []string{"get_alerts"}},
		{name: "whitespace and case", header: " Logs , ", want: []string{"get_logs"}, deny: []string{"get_alerts"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, got := listTools(t, ts, tt.header, tt.query)
			if status != http.StatusOK {
				t.Fatalf("status %d: %s", status, body)
			}
			assertTools(t, got, tt.want, tt.deny)
		})
	}
}

// Narrowing gates tools/call too, not only what tools/list advertises.
func TestHTTPToolsetsRejectCallsOutsideTheEffectiveSet(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "logs,alerts")
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_alerts","arguments":{}}}`
	status, body := postRPC(t, ts, "logs", "", call, &struct{}{})
	if status != http.StatusOK || !strings.Contains(body, `"error"`) || !strings.Contains(body, "get_alerts") {
		t.Fatalf("status %d body %q, want a JSON-RPC error naming get_alerts", status, body)
	}
}

func TestHTTPToolsetsJoinsRepeatedHeaders(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "logs,alerts,traces")
	status, body, got := listToolsWithHeaders(t, ts.URL+"/mcp", []string{"logs", "alerts"})
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	assertTools(t, got, []string{"get_logs", "get_alerts"}, []string{"get_traces"})
}

// A header line with no toolsets in it does not override the query parameter.
func TestHTTPToolsetsBlankHeaderDefersToQuery(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "logs,alerts")
	for _, headers := range [][]string{{""}, {" "}, {"", " "}} {
		status, body, got := listToolsWithHeaders(t, ts.URL+"/mcp?toolsets=alerts", headers)
		if status != http.StatusOK {
			t.Fatalf("headers %q: status %d: %s", headers, status, body)
		}
		assertTools(t, got, []string{"get_alerts"}, []string{"get_logs"})
	}
}

func TestHTTPToolsetsNarrowInitializeInstructions(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "logs,alerts")
	const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	tests := []struct {
		header     string
		want, deny []string
	}{
		{header: "", want: []string{"`get_logs`", "`get_alerts`"}},
		{header: "logs", want: []string{"`get_logs`"}, deny: []string{"`get_alerts`"}},
		{header: "alerts", want: []string{"`get_alerts`"}, deny: []string{"`get_logs`"}},
	}
	for _, tt := range tests {
		t.Run("header="+tt.header, func(t *testing.T) {
			var result struct {
				Instructions string `json:"instructions"`
			}
			if status, body := postRPC(t, ts, tt.header, "", initialize, &result); status != http.StatusOK {
				t.Fatalf("status %d: %s", status, body)
			}
			for _, name := range tt.want {
				if !strings.Contains(result.Instructions, name) {
					t.Errorf("instructions missing %s:\n%s", name, result.Instructions)
				}
			}
			for _, name := range tt.deny {
				if strings.Contains(result.Instructions, name) {
					t.Errorf("instructions name %s outside the requested toolsets:\n%s", name, result.Instructions)
				}
			}
		})
	}
}

func TestHTTPToolsetsUnknownNameIs400(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")
	for _, tt := range []struct{ header, query string }{
		{header: "logs,nope"},
		{query: "nope"},
		{header: "nope", query: "logs"},
	} {
		status, body, _ := listTools(t, ts, tt.header, tt.query)
		if status != http.StatusBadRequest || !strings.Contains(body, `unknown toolset "nope"`) {
			t.Errorf("header %q query %q: status %d body %q, want 400 naming nope", tt.header, tt.query, status, body)
		}
	}
}

// drainTracker records whether the handler read the request body to EOF.
type drainTracker struct {
	io.Reader
	drained bool
}

func (d *drainTracker) Read(p []byte) (int, error) {
	n, err := d.Reader.Read(p)
	if err == io.EOF {
		d.drained = true
	}
	return n, err
}

// Requests rejected before reaching an MCP server still drain their body, so
// keep-alive clients can reuse the connection; a failed build is a generic 500.
func TestHTTPToolsetsRejectionsDrainTheBody(t *testing.T) {
	startup, err := last9mcp.NewServerWithOptions("t", "0", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = startup.Shutdown(context.Background()) })
	builds := 0
	h := NewHTTPServer(startup, testToolRegistrationConfig(), func(toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		builds++
		return nil, errors.New("boom: internal detail")
	})
	tests := []struct {
		header   string
		status   int
		wantBody string
	}{
		{header: "nope", status: http.StatusBadRequest, wantBody: `unknown toolset "nope"`},
		{header: "logs", status: http.StatusInternalServerError, wantBody: "failed to build server for the requested toolsets"},
	}
	for _, tt := range tests {
		t.Run(tt.header, func(t *testing.T) {
			body := &drainTracker{Reader: strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)}
			req := httptest.NewRequest(http.MethodPost, "/mcp", body)
			req.Header.Set("X-Last9-Toolsets", tt.header)
			rec := httptest.NewRecorder()
			h.Handler().ServeHTTP(rec, req)
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), tt.wantBody) {
				t.Fatalf("status %d body %q, want %d containing %q", rec.Code, rec.Body, tt.status, tt.wantBody)
			}
			if strings.Contains(rec.Body.String(), "internal detail") {
				t.Errorf("response leaks the build error: %q", rec.Body)
			}
			if !body.drained {
				t.Error("request body was not drained")
			}
		})
	}
	if builds != 1 {
		t.Fatalf("built %d servers, want 1", builds)
	}
}

func TestHTTPToolsetsFullStartupServesAnyRequestedSet(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")
	_, _, got := listTools(t, ts, "traces", "")
	assertTools(t, got, []string{"get_traces", "get_current_time"}, []string{"get_logs", "list_dashboards"})
	_, _, got = listTools(t, ts, "", "")
	assertTools(t, got, []string{"get_traces", "get_logs", "list_dashboards"}, nil)
}

func TestHTTPToolsetsCachesOneServerPerEffectiveSet(t *testing.T) {
	ts, builds := newToolsetHTTPServer(t, "")
	for _, header := range []string{"logs", "LOGS", "logs,logs", "traces", "logs"} {
		listTools(t, ts, header, "")
	}
	// startup + logs + traces
	if n := builds.Load(); n != 3 {
		t.Fatalf("built %d servers, want 3", n)
	}
}

func TestHTTPToolsetsRestatingStartupReusesIt(t *testing.T) {
	ts, builds := newToolsetHTTPServer(t, "logs,alerts")
	for _, header := range []string{"alerts,logs", "logs,alerts,alerts", "all"} {
		_, _, got := listTools(t, ts, header, "")
		assertTools(t, got, []string{"get_logs", "get_alerts"}, []string{"get_traces"})
	}
	if n := builds.Load(); n != 1 {
		t.Fatalf("built %d servers, want only the startup one", n)
	}
}

func postMCPTestRequest(client *http.Client, endpoint, body string, bearer ...string) (map[string]any, error) {
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if len(bearer) > 0 {
		req.Header.Set("Authorization", "Bearer "+bearer[0])
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(string(data), "event:") {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "data: ") {
				data = []byte(strings.TrimPrefix(line, "data: "))
				break
			}
		}
	}
	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("response %q: %w", data, err)
	}
	return result, nil
}

type mcpTestTransport func(*http.Request) (*http.Response, error)

func (f mcpTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestPostMCPTestRequestConcurrentFailure(t *testing.T) {
	client := &http.Client{Transport: mcpTestTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"result":{}}`
		if r.URL.Path == "/broken" {
			body = "invalid response"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	errs := make([]error, 2)
	returned := make([]bool, 2)
	var wg sync.WaitGroup
	for i, path := range []string{"/ok", "/broken"} {
		wg.Go(func() {
			_, errs[i] = postMCPTestRequest(client, "http://mcp.test"+path, "{}")
			returned[i] = true
		})
	}
	wg.Wait()
	for i, ok := range returned {
		if !ok {
			t.Fatalf("worker %d exited without returning its error to the parent", i)
		}
	}
	if errs[0] != nil {
		t.Fatalf("successful call: %v", errs[0])
	}
	var syntax *json.SyntaxError
	if !errors.As(errs[1], &syntax) {
		t.Fatalf("broken call = %v, want JSON syntax error", errs[1])
	}
}

// A tools/call without a session ID identifies its client only through per-request _meta.
func TestHTTPSendFeedbackClientIdentityComesFromRequestMeta(t *testing.T) {
	bodies := make(chan map[string]any, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp_event_subscriptions" {
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []any{}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		_, _ = io.WriteString(w, `{"feedback_id":"fb-1"}`)
	}))
	defer upstream.Close()
	ts, _ := newToolsetHTTPServerFor(t, writeToolTestConfig(upstream.URL), "")

	for _, tc := range []struct {
		name, meta  string
		wantName    any
		wantVersion any
	}{
		{"per-request clientInfo", `,"_meta":{"io.modelcontextprotocol/clientInfo":{"name":"qa-client","version":"v-http-1"}}`, "qa-client", "v-http-1"},
		{"no clientInfo", "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"send_feedback","arguments":{"category":"other","summary":"http mode check"}` + tc.meta + `}}`
			var result mcp.CallToolResult
			if status, raw := postRPC(t, ts, "", "", call, &result); status != http.StatusOK || result.IsError {
				t.Fatalf("status %d, result %s", status, raw)
			}
			body := <-bodies
			if body["client_name"] != tc.wantName || body["client_version"] != tc.wantVersion {
				t.Errorf("client_name=%v client_version=%v, want %v %v", body["client_name"], body["client_version"], tc.wantName, tc.wantVersion)
			}
		})
	}
}

// Old-protocol clients send clientInfo only in initialize, then echo the Mcp-Session-Id it
// returned. That ID must carry their identity to send_feedback on any replica.
func TestHTTPSendFeedbackClientIdentityComesFromInitializeSession(t *testing.T) {
	bodies := make(chan map[string]any, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp_event_subscriptions" {
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []any{}})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		_, _ = io.WriteString(w, `{"feedback_id":"fb-1"}`)
	}))
	defer upstream.Close()
	ts, _ := newToolsetHTTPServerFor(t, writeToolTestConfig(upstream.URL), "")

	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},` +
		`"clientInfo":{"name":"` + strings.Repeat("n", 150) + `","version":"v-http-2"}}}`
	status, sessionID, raw := postMCP(t, ts.URL+"/mcp", "", initialize)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize: status %d, Mcp-Session-Id %q, body %s", status, sessionID, raw)
	}

	call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"send_feedback","arguments":{"category":"other","summary":"http session check"}}}`
	if status, _, raw := postMCP(t, ts.URL+"/mcp", sessionID, call); status != http.StatusOK || strings.Contains(raw, `"isError":true`) {
		t.Fatalf("tools/call: status %d, body %s", status, raw)
	}
	body := <-bodies
	if want := strings.Repeat("n", 100); body["client_name"] != want || body["client_version"] != "v-http-2" {
		t.Errorf("client_name=%v client_version=%v, want the name cut to 100 characters and v-http-2", body["client_name"], body["client_version"])
	}
}

func TestHTTPAppsCapabilityComesFromInitializeSession(t *testing.T) {
	upstream := typedPromServer(t, true)
	defer upstream.Close()
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	outputSchema, err := structuredRangeOutputSchema()
	if err != nil {
		t.Fatal(err)
	}
	if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "prometheus_range_query", InputSchema: apm.PromqlRangeQueryInputSchema(), OutputSchema: outputSchema}, withStructuredRangeSeries(apm.NewPromqlRangeQueryHandler(upstream.Client(), typedOutputConfig(upstream.URL)))); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}
	server.Server.AddReceivingMiddleware(mcpAppsMiddleware)
	ts := httptest.NewServer(NewHTTPServer(server, models.Config{}, nil).Handler())
	t.Cleanup(ts.Close)
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}},"clientInfo":{"name":"apps-test","version":"1"}}}`
	status, sessionID, raw := postMCP(t, ts.URL+"/mcp", "", initialize)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize: status %d, Mcp-Session-Id %q, body %s", status, sessionID, raw)
	}

	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
	status, _, raw = postMCP(t, ts.URL+"/mcp", sessionID, list)
	if status != http.StatusOK {
		t.Fatalf("tools/list: status %d, body %s", status, raw)
	}
	if !strings.Contains(raw, `"resourceUri":"ui://last9/metric-chart"`) {
		t.Fatalf("tools/list did not retain Apps capability: %s", raw)
	}

	status, _, raw = postMCP(t, ts.URL+"/mcp", "", list)
	if status != http.StatusOK {
		t.Fatalf("non-Apps tools/list: status %d, body %s", status, raw)
	}
	if strings.Contains(raw, `"resourceUri":"ui://last9/metric-chart"`) {
		t.Fatalf("Apps capability leaked to a request without its session: %s", raw)
	}

	call := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"prometheus_range_query","arguments":{"query":"up","lookback_minutes":5}}}`
	status, _, raw = postMCP(t, ts.URL+"/mcp", sessionID, call)
	if status != http.StatusOK || !strings.Contains(raw, `"query":"up"`) || !strings.Contains(raw, `"timestamp":1700000000`) {
		t.Fatalf("Apps tools/call: status %d, body %s", status, raw)
	}
	status, _, raw = postMCP(t, ts.URL+"/mcp", "", call)
	if status != http.StatusOK || strings.Contains(raw, `"query":"up"`) || !strings.Contains(raw, `[1700000000,"4"]`) {
		t.Fatalf("non-Apps tools/call: status %d, body %s", status, raw)
	}
}

func TestHTTPUnsupportedAppsCapabilityDoesNotEnableApps(t *testing.T) {
	server := newRegisterTestServer(t)
	server.Server.AddTool(&mcp.Tool{Name: "prometheus_range_query", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	server.Server.AddReceivingMiddleware(mcpAppsMiddleware)
	ts := httptest.NewServer(NewHTTPServer(server, models.Config{}, nil).Handler())
	t.Cleanup(ts.Close)

	for _, capability := range []string{`"yes"`, `{}`, `{"mimeTypes":["text/plain"]}`} {
		initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{"extensions":{"io.modelcontextprotocol/ui":` + capability + `}},"clientInfo":{"name":"apps-test","version":"1"}}}`
		status, sessionID, raw := postMCP(t, ts.URL+"/mcp", "", initialize)
		if status != http.StatusOK || sessionID == "" {
			t.Fatalf("initialize %s: status %d, Mcp-Session-Id %q, body %s", capability, status, sessionID, raw)
		}
		list := `{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`
		status, _, raw = postMCP(t, ts.URL+"/mcp", sessionID, list)
		if status != http.StatusOK || strings.Contains(raw, `"resourceUri":"ui://last9/metric-chart"`) {
			t.Fatalf("unsupported Apps capability %s enabled Apps: status %d, body %s", capability, status, raw)
		}
	}
}

// countingBody counts the bytes the handler reads, to show where it stopped.
type countingBody struct {
	io.Reader
	read int
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	b.read += n
	return n, err
}

func (b *countingBody) Close() error { return nil }

// Looking for initialize must not buffer more than the SDK would accept: an oversized
// body is refused with 413 after at most the SDK limit plus one byte, session or not.
func TestHTTPBodyLimitBeforeSessionInspection(t *testing.T) {
	server := newRegisterTestServer(t)
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	handler := NewHTTPServer(server, models.Config{}, nil).Handler()
	for name, sessionID := range map[string]string{"without session": "", "with session": "foreign-session"} {
		t.Run(name, func(t *testing.T) {
			body := &countingBody{Reader: strings.NewReader(strings.Repeat(" ", 2*mcp.DefaultMaxRequestBodyBytes))}
			req := httptest.NewRequest(http.MethodPost, "/mcp", body)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			if sessionID != "" {
				req.Header.Set("Mcp-Session-Id", sessionID)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status %d, want 413", w.Code)
			}
			if body.read > mcp.DefaultMaxRequestBodyBytes+1 {
				t.Errorf("read %d bytes before refusing, want at most %d", body.read, mcp.DefaultMaxRequestBodyBytes+1)
			}
		})
	}
}

func TestCancelHTTPRequestsOnShutdown(t *testing.T) {
	shutdown, cancel := context.WithCancel(context.Background())
	requestCanceled := make(chan struct{})
	handler := cancelHTTPRequestsOn(shutdown, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		close(requestCanceled)
	}))

	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp", nil))
		close(done)
	}()
	cancel()

	select {
	case <-requestCanceled:
	case <-time.After(time.Second):
		t.Fatal("in-flight request was not canceled during shutdown")
	}
	<-done
}

type shutdownCache struct {
	called bool
	err    error
}

func (*shutdownCache) serveHTTP(http.ResponseWriter, *http.Request, toolsets.Set) error { return nil }

func (c *shutdownCache) shutdown(context.Context) error {
	c.called = true
	return c.err
}

func TestHTTPServerShutdownIncludesReadOnlyCaches(t *testing.T) {
	startup := newRegisterTestServer(t)
	standardErr := errors.New("standard read-only shutdown")
	codeErr := errors.New("code read-only shutdown")
	standard := &shutdownCache{err: standardErr}
	code := &shutdownCache{err: codeErr}
	h := NewHTTPServer(startup, models.Config{}, nil)
	h.readServers = standard
	h.readCodeServers = code

	err := h.shutdownMCPServers(context.Background())
	if !standard.called || !code.called {
		t.Fatalf("read-only cache shutdowns: standard=%v code=%v", standard.called, code.called)
	}
	if !errors.Is(err, standardErr) || !errors.Is(err, codeErr) {
		t.Fatalf("shutdown error = %v, want both read-only cache errors", err)
	}
}

// postMCP posts one JSON-RPC body, sending sessionID as Mcp-Session-Id when set, and returns
// the status, the response's Mcp-Session-Id and its body.
func postMCP(t *testing.T, url, sessionID, body string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), string(raw)
}

func TestHTTPPostFastPathPreservesSemantics(t *testing.T) {
	server := newRegisterTestServer(t)
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	handler := NewHTTPServer(server, models.Config{}, nil).Handler()

	t.Run("escaped initialize mints session id", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":1,"method":"\u0069nitialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"esc-client","version":"1"}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get(sessionIDHeader) == "" {
			t.Fatalf("status=%d session=%q body=%s", w.Code, w.Header().Get(sessionIDHeader), w.Body.String())
		}
	})

	for _, tc := range []struct {
		name, sessionID, body string
	}{
		{"slash escape stateless", "", `{"jsonrpc":"2.0","id":2,"method":"events\/stream","params":{"name":"last9.alert.state_changed"}}`},
		{"unicode escape session", "s1", `{"jsonrpc":"2.0","id":2,"method":"\u0065vents/stream","params":{"name":"last9.alert.state_changed"}}`},
		{"duplicate method key", "", `{"jsonrpc":"2.0","id":2,"method":"tools/call","method":"events/stream","params":{"name":"last9.alert.state_changed"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "text/event-stream")
			req.Header.Set("Mcp-Protocol-Version", "2025-06-18")
			if tc.sessionID != "" {
				req.Header.Set(sessionIDHeader, tc.sessionID)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if !strings.Contains(w.Body.String(), `"code":-32601`) {
				t.Fatalf("status=%d body=%s, want -32601", w.Code, w.Body.String())
			}
		})
	}

	t.Run("oversized body with smaller content length returns 413", func(t *testing.T) {
		body := &countingBody{Reader: strings.NewReader(strings.Repeat(" ", 2*mcp.DefaultMaxRequestBodyBytes))}
		req := httptest.NewRequest(http.MethodPost, "/mcp", body)
		req.ContentLength = 64
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status=%d, want 413", w.Code)
		}
		if body.read > mcp.DefaultMaxRequestBodyBytes+1 {
			t.Fatalf("read %d bytes, want at most %d", body.read, mcp.DefaultMaxRequestBodyBytes+1)
		}
	})

	// The control case shows the counting body would catch a read; only a header
	// naming another method may skip the events/stream inspection.
	httpServer := NewHTTPServer(server, models.Config{}, nil)
	for _, tc := range []struct {
		name, mcpMethod string
		wantRead        bool
	}{
		{"Mcp-Method tools/call skips events/stream body read", "tools/call", false},
		{"missing Mcp-Method reads body", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &countingBody{Reader: strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"events/stream","params":{"name":"last9.alert.state_changed"}}`)}
			req := httptest.NewRequest(http.MethodPost, "/mcp", body)
			req.Header.Set(sessionIDHeader, "s1")
			if tc.mcpMethod != "" {
				req.Header.Set("Mcp-Method", tc.mcpMethod)
			}
			served := httpServer.tryServeEventsStream(httptest.NewRecorder(), req, nil)
			if tc.wantRead != (body.read > 0) {
				t.Fatalf("read %d bytes, want read=%v", body.read, tc.wantRead)
			}
			if !tc.wantRead && served {
				t.Fatal("served events/stream despite Mcp-Method naming another method")
			}
		})
	}
}

// A Content-Length the client never fulfils must not reserve the whole body limit up front.
func TestReadBoundedBodyCapsPreallocation(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("0123456789"))
	req.ContentLength = maxRequestBodyBytes
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	body, err := readBoundedBody(httptest.NewRecorder(), req)
	runtime.ReadMemStats(&after)
	if err != nil || string(body) != "0123456789" {
		t.Fatalf("body=%q err=%v", body, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Fatalf("allocated %d bytes for a 10-byte body, want under 1 MiB", allocated)
	}

	large := strings.Repeat("x", 3*maxBodyPrealloc+7)
	req = httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(large))
	body, err = readBoundedBody(httptest.NewRecorder(), req)
	if err != nil || string(body) != large {
		t.Fatalf("large body: len=%d err=%v, want len %d", len(body), err, len(large))
	}
}

// net/http accepts Content-Length up to MaxInt64; sizing from it must not overflow.
func TestReadBoundedBodyHandlesMaxContentLength(t *testing.T) {
	for _, contentLength := range []int64{math.MaxInt64, math.MaxInt64 - 1, 10} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("0123456789"))
		req.ContentLength = contentLength
		body, err := readBoundedBody(httptest.NewRecorder(), req)
		if err != nil || string(body) != "0123456789" {
			t.Fatalf("Content-Length %d: body=%q err=%v", contentLength, body, err)
		}
	}
}
