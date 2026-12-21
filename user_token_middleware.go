package main

import (
	"context"
	"errors"
	"log"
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
	"run_loop":                        true,
	"delete_loop":                     true,
}

func userTokenMiddleware(cfg models.Config, verifier *userTokenVerifier) mcp.Middleware {
	expectedHost := tokenHost(cfg.APIBaseURL)
	if expectedHost == "" {
		expectedHost = tokenHost(cfg.APIHost)
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			taskMethod := isTaskMethod(method)
			if method != "tools/call" && !taskMethod {
				return next(ctx, method, req)
			}
			target := method
			if !taskMethod {
				call, ok := req.(*mcp.CallToolRequest)
				if !ok || call.Params == nil {
					return nil, errors.New("malformed user token request")
				}
				target = safeToolName(call.Params.Name)
			}
			token, present, malformed := requestUserTokenFromRequest(req)
			result := "missing"
			var exp time.Time
			switch {
			case malformed:
				result = "malformed"
			case present:
				result, exp = validateUserToken(token, expectedHost)
			}
			requiresCaller := false
			if !taskMethod {
				if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
					requiresCaller = callerAttributedTools[call.Params.Name]
				}
			}
			if cfg.UserTokenFallback && !requiresCaller {
				log.Printf("user_token_shadow result=%s method=%s tool=%s", result, method, target)
				if result == "ok" {
					ctx = auth.WithCallerIdentity(ctx, token)
				}
				return next(ctx, method, req)
			}
			// Claims are unsigned: only the API can prove the token is genuine.
			if result == "ok" {
				result = verifier.verify(ctx, token, exp)
			}
			if result != "ok" {
				log.Printf("user_token_rejected result=%s method=%s tool=%s", result, method, target)
				if taskMethod {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: userTokenRejectionMessage(result)}
				}
				return userTokenRejection(result), nil
			}
			ctx = auth.WithCallerIdentity(ctx, token)
			return next(auth.WithRequestToken(ctx, token), method, req)
		}
	}
}

func isTaskMethod(method string) bool {
	return method == "tasks/get" || method == "tasks/update" || method == "tasks/cancel"
}

func userTokenRejectionMessage(result string) string {
	if result == "missing" {
		return "user token required: send a Last9 access token in _meta.last9_user_token or an Authorization: Bearer header"
	}
	return "user token rejected: " + result
}

// userTokenRejection is a tool error rather than a JSON-RPC error, so the
// agent reads why the call was refused instead of a bare code 0.
func userTokenRejection(result string) *mcp.CallToolResult {
	return utils.ToolErrorResult(userTokenRejectionMessage(result))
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

func requestUserTokenFromRequest(req mcp.Request) (string, bool, bool) {
	if req == nil {
		return "", false, false
	}
	if params := req.GetParams(); params != nil {
		if meta := params.GetMeta(); meta != nil {
			if value, ok := meta["last9_user_token"]; ok {
				token, ok := value.(string)
				return token, true, !ok || token == ""
			}
		}
	}
	extra := req.GetExtra()
	if extra == nil {
		return "", false, false
	}
	header := extra.Header.Get("Authorization")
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
	return requestUserTokenFromRequest(req)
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
