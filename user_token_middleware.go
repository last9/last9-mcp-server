package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const jsonrpcCodeUnauthorized int64 = -32001

func userTokenFallbackFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LAST9_MCP_USER_TOKEN_FALLBACK"))) {
	case "false", "0", "no":
		return false
	default:
		return true
	}
}

// callerAttributedTools are writes Loops attributes to the token's user (creator,
// acting user, role), so they require a verified caller token even in fallback
// mode and never run as the org token.
var callerAttributedTools = map[string]bool{
	"create_loop":                     true,
	"create_alert_investigation_loop": true,
	"create_dashboard_report_loop":    true,
	"create_alert_health_loop":        true,
	"set_loop_lifecycle":              true,
	"preview_loop":                    true,
	"run_loop":                        true,
	"run_loop_runbook":                true,
	"delete_loop":                     true,
}

func userTokenMiddleware(cfg models.Config, verifier *userTokenVerifier) mcp.Middleware {
	expectedHost := expectedTokenHost(cfg)
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			isToolCall := method == "tools/call"
			isEventsMethod := strings.HasPrefix(method, "events/")
			isTask := isTaskMethod(method)
			if !isToolCall && !isEventsMethod && !isTask {
				return next(ctx, method, req)
			}

			var tool = method
			if isToolCall {
				call, ok := req.(*mcp.CallToolRequest)
				if !ok || call.Params == nil {
					return nil, errors.New("malformed user token request")
				}
				tool = safeToolName(call.Params.Name)
			}
			meta, header := requestTokenInputs(req)
			requiresCaller := false
			if isToolCall {
				call := req.(*mcp.CallToolRequest)
				requiresCaller = callerAttributedTools[call.Params.Name]
			}
			enforce := !cfg.UserTokenFallback || isEventsMethod || requiresCaller
			token, result := evaluateUserToken(ctx, userTokenInput{
				meta: meta, header: header, expectedHost: expectedHost,
				fallback: !enforce, verifier: verifier,
			})
			if !enforce {
				if isToolCall {
					log.Printf("user_token_shadow result=%s method=tools/call tool=%s", result, tool)
				} else {
					log.Printf("user_token_shadow result=%s method=%s", result, method)
				}
				if result == "ok" {
					ctx = callerContext(ctx, token, false)
				}
				return next(ctx, method, req)
			}
			if result != "ok" {
				if isToolCall {
					log.Printf("user_token_rejected result=%s method=tools/call tool=%s", result, tool)
					return userTokenRejection(result), nil
				}
				log.Printf("user_token_rejected result=%s method=%s", result, method)
				if isTask {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: userTokenErrorMessage(result)}
				}
				return nil, &jsonrpc.Error{Code: jsonrpcCodeUnauthorized, Message: userTokenErrorMessage(result)}
			}
			return next(callerContext(ctx, token, true), method, req)
		}
	}
}

func isTaskMethod(method string) bool {
	return method == "tasks/get" || method == "tasks/update" || method == "tasks/cancel"
}

func requestTokenInputs(req mcp.Request) (mcp.Meta, http.Header) {
	if req == nil {
		return nil, nil
	}
	var meta mcp.Meta
	if params := req.GetParams(); params != nil {
		meta = params.GetMeta()
	}
	var header http.Header
	if extra := req.GetExtra(); extra != nil {
		header = extra.Header
	}
	return meta, header
}

func callerContext(ctx context.Context, token string, authenticated bool) context.Context {
	ctx = auth.WithCallerIdentity(ctx, token)
	if authenticated {
		ctx = auth.WithRequestToken(ctx, token)
	}
	return ctx
}

type userTokenInput struct {
	meta         map[string]any
	header       http.Header
	expectedHost string
	fallback     bool
	verifier     *userTokenVerifier
}

func evaluateUserToken(ctx context.Context, in userTokenInput) (string, string) {
	token, present, malformed := extractUserToken(in.meta, in.header)
	result := "missing"
	var exp time.Time
	switch {
	case malformed:
		result = "malformed"
	case present:
		result, exp = validateUserToken(token, in.expectedHost)
	}
	if in.fallback {
		return token, result
	}
	// Claims are unsigned: only the API can prove the token is genuine.
	if result == "ok" && in.verifier != nil {
		result = in.verifier.verify(ctx, token, exp)
	}
	return token, result
}

func expectedTokenHost(cfg models.Config) string {
	expectedHost := tokenHost(cfg.APIBaseURL)
	if expectedHost == "" {
		expectedHost = tokenHost(cfg.APIHost)
	}
	return expectedHost
}

func userTokenErrorMessage(result string) string {
	if result == "missing" {
		return "user token required: send a Last9 access token in _meta.last9_user_token or an Authorization: Bearer header"
	}
	return "user token rejected: " + result
}

// userTokenRejection is a tool error rather than a JSON-RPC error, so the
// agent reads why the call was refused instead of a bare code 0.
func userTokenRejection(result string) *mcp.CallToolResult {
	return utils.ToolErrorResult(userTokenErrorMessage(result))
}

func safeToolName(name string) string {
	if name == "" || len(name) > 128 {
		return "unknown"
	}
	for _, r := range name {
		if r != '_' && r != '-' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') {
			return "unknown"
		}
	}
	return name
}

func extractUserToken(meta map[string]any, headerMap http.Header) (string, bool, bool) {
	if meta != nil {
		if value, ok := meta["last9_user_token"]; ok {
			token, ok := value.(string)
			return token, true, !ok || token == ""
		}
	}
	if headerMap == nil {
		return "", false, false
	}
	header := headerMap.Get("Authorization")
	if header == "" {
		return "", false, false
	}
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) != token || token == "" {
		return "", true, true
	}
	return token, true, false
}

func requestUserToken(req *mcp.CallToolRequest) (string, bool, bool) {
	if req == nil || req.Params == nil {
		return "", false, false
	}
	var header http.Header
	if req.Extra != nil {
		header = req.Extra.Header
	}
	return extractUserToken(req.Params.Meta, header)
}

// validateUserToken checks the token's claims (shape, exp, aud host) and
// returns its expiry with the result. It cannot check the signature.
func validateUserToken(token, expectedHost string) (string, time.Time) {
	claims, err := auth.ExtractClaimsFromToken(token)
	if err != nil {
		return "malformed", time.Time{}
	}
	exp, ok := claims["exp"].(float64)
	if !ok || exp <= 0 {
		return "malformed", time.Time{}
	}
	if exp <= float64(time.Now().Unix()) {
		return "expired", time.Time{}
	}
	expiry := time.Unix(int64(exp), 0)
	if expectedHost == "" {
		return "ok", expiry
	}
	switch aud := claims["aud"].(type) {
	case string:
		if strings.EqualFold(tokenHost(aud), expectedHost) {
			return "ok", expiry
		}
	case []any:
		for _, value := range aud {
			if audience, ok := value.(string); ok && strings.EqualFold(tokenHost(audience), expectedHost) {
				return "ok", expiry
			}
		}
	}
	return "audience_mismatch", time.Time{}
}

func tokenHost(value string) string {
	if value == "" {
		return ""
	}
	if !strings.Contains(value, "://") {
		value = "//" + value
	}
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
