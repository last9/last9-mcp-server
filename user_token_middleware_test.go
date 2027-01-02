package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/models"
	"last9-mcp/internal/sessionsignals"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Len()
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestUserTokenMiddlewareIsolatesSessionSignalState(t *testing.T) {
	for _, shadow := range []bool{true, false} {
		t.Run(map[bool]string{true: "shadow", false: "strict"}[shadow], func(t *testing.T) {
			reports := make(chan apisignals.Input, 1)
			tracker := sessionsignals.NewTracker("test", func(_ context.Context, in apisignals.Input) error { reports <- in; return nil })
			cfg := models.Config{APIBaseURL: "https://api.example.test/api/v4/organizations/test", UserTokenFallback: shadow}
			var callerContexts = map[string]context.Context{}
			next := tracker.Middleware(func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
				call := req.(*mcp.CallToolRequest)
				token, _, _ := requestUserToken(call)
				callerContexts[token] = ctx
				sessionsignals.MarkHandled(ctx)
				return &mcp.CallToolResult{IsError: true}, nil
			})
			handler := userTokenMiddleware(cfg, newUserTokenVerifier(func(context.Context, string) error { return nil }))(next)
			tokenA := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "api.example.test", "sub": "a"})
			tokenB := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "api.example.test", "sub": "b"})
			session := utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, ""))
			call := func(token string, traceID trace.TraceID) {
				t.Helper()
				ctx := trace.ContextWithSpanContext(session, trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: trace.SpanID{1}}))
				req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{}`)}, Extra: &mcp.RequestExtra{Header: http.Header{}}}
				req.Extra.Header.Set("Authorization", "Bearer "+token)
				if _, err := handler(ctx, "tools/call", req); err != nil {
					t.Fatal(err)
				}
			}

			call(tokenA, trace.TraceID{1})
			call(tokenA, trace.TraceID{2})
			call(tokenB, trace.TraceID{3})
			select {
			case report := <-reports:
				t.Fatalf("shared session combined callers: %+v", report.Signals)
			case <-time.After(100 * time.Millisecond):
			}
			call(tokenA, trace.TraceID{4})
			select {
			case report := <-reports:
				if len(report.Signals) != 1 || report.Signals[0].Count != 3 || len(report.Signals[0].TraceIDs) != 1 || report.Signals[0].TraceIDs[0] != (trace.TraceID{4}).String() {
					t.Fatalf("signals = %+v, want only caller A's third error", report.Signals)
				}
			case <-time.After(time.Second):
				t.Fatal("timed out waiting for caller A signal")
			}
			if got := tracker.Receipt(callerContexts[tokenB], "get_logs"); got == nil || got.TraceID != (trace.TraceID{3}).String() {
				t.Fatalf("caller B receipt = %+v", got)
			}
			if got := tracker.Receipt(callerContexts[tokenA], "get_logs"); got == nil || got.TraceID != (trace.TraceID{4}).String() {
				t.Fatalf("caller A receipt = %+v", got)
			}
		})
	}
}

func testUserJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestUserTokenMiddleware(t *testing.T) {
	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"https://api.example.test/path"}})
	other := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}})
	expired := testUserJWT(t, map[string]any{"exp": time.Now().Add(-time.Hour).Unix(), "aud": []string{"api.example.test"}})
	wrongAud := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"elsewhere.test"}})
	// forged has valid claims; only the API can tell its signature is bad.
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}, "forged": true})
	unverifiable := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}, "unverifiable": true})
	tests := []struct {
		name, method, meta, header, wantToken, wantError, wantResult string
		shadow                                                       bool
		wantIdentity                                                 bool
	}{
		{"other method", "tools/list", "", "", "", "", "", false, false},
		{"other method ignores bad token", "tools/list", "bad-token", "", "", "", "", false, false},
		{"meta", "tools/call", valid, "", valid, "", "", false, true},
		{"header", "tools/call", "", other, other, "", "", false, true},
		{"meta wins", "tools/call", valid, other, valid, "", "", false, true},
		{"missing", "tools/call", "", "", "", "user token required", "missing", false, false},
		{"expired", "tools/call", expired, "", "", "user token rejected: expired", "expired", false, false},
		{"malformed", "tools/call", "bad-token", "", "", "user token rejected: malformed", "malformed", false, false},
		{"audience", "tools/call", wrongAud, "", "", "user token rejected: audience_mismatch", "audience_mismatch", false, false},
		{"forged signature", "tools/call", forged, "", "", "user token rejected: unauthorized", "unauthorized", false, false},
		{"forged header", "tools/call", "", forged, "", "user token rejected: unauthorized", "unauthorized", false, false},
		{"verification unavailable", "tools/call", unverifiable, "", "", "user token rejected: verify_failed", "verify_failed", false, false},
		{"shadow valid", "tools/call", valid, "", "", "", "", true, true},
		{"shadow forged", "tools/call", forged, "", "", "", "", true, true},
		{"shadow missing", "tools/call", "", "", "", "", "", true, false},
		{"shadow malformed", "tools/call", "bad-token", "", "", "", "", true, false},
		{"shadow expired", "tools/call", expired, "", "", "", "", true, false},
		{"shadow audience", "tools/call", wrongAud, "", "", "", "", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs syncBuffer
			original := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(original)
			cfg := models.Config{APIBaseURL: "https://api.example.test/api/v4/organizations/test", UserTokenFallback: tt.shadow}
			called := false
			var checked []string
			verifier := newUserTokenVerifier(func(_ context.Context, token string) error {
				checked = append(checked, token)
				switch token {
				case forged:
					return &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized}
				case unverifiable:
					return &utils.UpstreamHTTPError{StatusCode: http.StatusBadGateway}
				}
				return nil
			})
			mw := userTokenMiddleware(cfg, verifier)
			h := mw(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				called = true
				got, _ := auth.RequestTokenFromContext(ctx)
				if got != tt.wantToken {
					t.Errorf("context token = %q, want %q", got, tt.wantToken)
				}
				_, hasIdentity := auth.CallerIdentityFromContext(ctx)
				if hasIdentity != tt.wantIdentity {
					t.Errorf("caller identity present = %v, want %v", hasIdentity, tt.wantIdentity)
				}
				return &mcp.CallToolResult{}, nil
			})
			params := &mcp.CallToolParamsRaw{Name: "probe"}
			if tt.meta != "" {
				params.Meta = mcp.Meta{"last9_user_token": tt.meta}
			}
			req := &mcp.CallToolRequest{Params: params, Extra: &mcp.RequestExtra{Header: http.Header{}}}
			if tt.header != "" {
				req.Extra.Header.Set("Authorization", "Bearer "+tt.header)
			}
			res, err := h(context.Background(), tt.method, req)
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if tt.wantError != "" {
				// Strict rejections are tool errors the agent can read, not
				// JSON-RPC errors, and are logged without the token.
				result, ok := res.(*mcp.CallToolResult)
				if !ok || !result.IsError || len(result.Content) != 1 || called {
					t.Fatalf("result = %#v, called = %v", res, called)
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, tt.wantError) {
					t.Fatalf("rejection text = %q, want %q", text, tt.wantError)
				}
				wantLog := "user_token_rejected result=" + tt.wantResult + " method=tools/call tool=probe"
				if got := logs.String(); strings.Count(got, "user_token_rejected") != 1 || !strings.Contains(got, wantLog) || (tt.meta != "" && strings.Contains(got, tt.meta)) {
					t.Fatalf("rejection log = %q, want %q", got, wantLog)
				}
			} else if !called {
				t.Fatal("next was not called")
			} else if !tt.shadow && logs.Len() != 0 {
				t.Fatalf("accepted call logged %q", logs.String())
			}
			// Only strict mode verifies, and only tokens whose claims passed.
			wantChecked := tt.wantToken
			if tt.wantResult == "unauthorized" || tt.wantResult == "verify_failed" {
				wantChecked = tt.meta + tt.header
			}
			if gotChecked := strings.Join(checked, ","); gotChecked != wantChecked {
				t.Fatalf("verified tokens = %q, want %q", gotChecked, wantChecked)
			}
			if tt.shadow {
				wantResult := "ok"
				switch tt.name {
				case "shadow missing":
					wantResult = "missing"
				case "shadow malformed":
					wantResult = "malformed"
				case "shadow expired":
					wantResult = "expired"
				case "shadow audience":
					wantResult = "audience_mismatch"
				}
				if got := logs.String(); strings.Count(got, "user_token_shadow") != 1 || !strings.Contains(got, "user_token_shadow result="+wantResult+" method=tools/call tool=probe") || (tt.meta != "" && strings.Contains(got, tt.meta)) {
					t.Fatal("shadow log did not match the sanitized result line")
				}
			}
		})
	}
}

func TestUserTokenFallbackFromEnv(t *testing.T) {
	t.Setenv("LAST9_MCP_USER_TOKEN_FALLBACK", "")
	if err := os.Unsetenv("LAST9_MCP_USER_TOKEN_FALLBACK"); err != nil {
		t.Fatal(err)
	}
	if !userTokenFallbackFromEnv() {
		t.Fatal("unset flag must enable shadow mode")
	}
	for _, tt := range []struct {
		value string
		want  bool
	}{
		{"", true}, {"false", false}, {"FALSE", false}, {"0", false}, {"no", false}, {"true", true}, {"other", true},
	} {
		t.Setenv("LAST9_MCP_USER_TOKEN_FALLBACK", tt.value)
		if got := userTokenFallbackFromEnv(); got != tt.want {
			t.Errorf("value %q: got %v, want %v", tt.value, got, tt.want)
		}
	}
}

func TestSafeToolName(t *testing.T) {
	if safeToolName("get_logs") != "get_logs" || safeToolName("get_logs\nsecret") != "unknown" || safeToolName("a.b.c") != "unknown" {
		t.Fatal("tool name logging accepted unsafe input")
	}
}

// Loops records the token's user as a loop's acting user, so its write tools
// never fall back to the org token, even while other tools run in shadow mode.
func TestUserTokenMiddlewareLoopsWritesRequireCallerToken(t *testing.T) {
	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}})
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}, "forged": true})
	tests := []struct {
		name, tool, token, wantToken, wantError string
	}{
		{"create_loop forwards caller token", "create_loop", valid, valid, ""},
		{"set_loop_lifecycle forwards caller token", "set_loop_lifecycle", valid, valid, ""},
		{"preview_loop forwards caller token", "preview_loop", valid, valid, ""},
		{"run_loop forwards caller token", "run_loop", valid, valid, ""},
		{"delete_loop forwards caller token", "delete_loop", valid, valid, ""},
		{"create_alert_investigation_loop forwards caller token", "create_alert_investigation_loop", valid, valid, ""},
		{"create_dashboard_report_loop forwards caller token", "create_dashboard_report_loop", valid, valid, ""},
		{"create_alert_health_loop forwards caller token", "create_alert_health_loop", valid, valid, ""},
		{"create_loop without token", "create_loop", "", "", "user token required"},
		{"delete_loop without token", "delete_loop", "", "", "user token required"},
		{"create_alert_investigation_loop without token", "create_alert_investigation_loop", "", "", "user token required"},
		{"create_dashboard_report_loop without token", "create_dashboard_report_loop", "", "", "user token required"},
		{"create_alert_health_loop without token", "create_alert_health_loop", "", "", "user token required"},
		{"create_loop with forged token", "create_loop", forged, "", "user token rejected: unauthorized"},
		{"read tool keeps shadow fallback", "list_loops", "", "", ""},
		{"read tool ignores caller token in shadow", "get_loop", valid, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := log.Writer()
			log.SetOutput(io.Discard)
			defer log.SetOutput(original)
			cfg := models.Config{APIBaseURL: "https://api.example.test/api/v4/organizations/test", UserTokenFallback: true}
			verifier := newUserTokenVerifier(func(_ context.Context, token string) error {
				if token == forged {
					return &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized}
				}
				return nil
			})
			called := false
			h := userTokenMiddleware(cfg, verifier)(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				called = true
				got, _ := auth.RequestTokenFromContext(ctx)
				if got != tt.wantToken {
					t.Errorf("context token = %q, want %q", got, tt.wantToken)
				}
				return &mcp.CallToolResult{}, nil
			})
			params := &mcp.CallToolParamsRaw{Name: tt.tool}
			if tt.token != "" {
				params.Meta = mcp.Meta{"last9_user_token": tt.token}
			}
			res, err := h(context.Background(), "tools/call", &mcp.CallToolRequest{Params: params, Extra: &mcp.RequestExtra{Header: http.Header{}}})
			if err != nil {
				t.Fatalf("error = %v", err)
			}
			if tt.wantError == "" {
				if !called {
					t.Fatal("next was not called")
				}
				return
			}
			result, ok := res.(*mcp.CallToolResult)
			if !ok || !result.IsError || called {
				t.Fatalf("result = %#v, called = %v", res, called)
			}
			if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, tt.wantError) {
				t.Fatalf("rejection text = %q, want %q", text, tt.wantError)
			}
		})
	}
}
