package utils

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Stateless --http forgets initialize, so the session ID it hands out carries the client's
// name and version itself: any replica can read them back from the ID the client echoes.
// The ID is unsigned, so like clientInfo itself the identity it carries is self-reported.
const (
	clientSessionPrefix = "l9c1-"
	maxClientInfoRunes  = 100
)

type clientSessionKey struct{}

type clientSession struct {
	mcp.Implementation
	Apps  bool `json:"apps,omitempty"`
	Tasks bool `json:"tasks,omitempty"`
	id    string
}

// NewClientSessionID returns a unique session ID carrying bounded initialize metadata.
func NewClientSessionID(info mcp.Implementation, apps bool) string {
	return NewClientSessionIDWithCapabilities(info, apps, false)
}

// NewClientSessionIDWithCapabilities returns a session ID carrying initialize capabilities.
func NewClientSessionIDWithCapabilities(info mcp.Implementation, apps, tasks bool) string {
	payload, _ := json.Marshal(clientSession{
		Implementation: mcp.Implementation{Name: truncateRunes(info.Name, maxClientInfoRunes), Version: truncateRunes(info.Version, maxClientInfoRunes)},
		Apps:           apps,
		Tasks:          tasks,
	})
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	return clientSessionPrefix + hex.EncodeToString(nonce) + "." + base64.RawURLEncoding.EncodeToString(payload)
}

// WithClientSession attaches the client identity encoded in sessionID to ctx. It checks the
// format only: a malformed ID leaves ctx unchanged, a well-formed one is trusted as given.
func WithClientSession(ctx context.Context, sessionID string) context.Context {
	rest, ok := strings.CutPrefix(sessionID, clientSessionPrefix)
	if !ok {
		return ctx
	}
	_, encoded, ok := strings.Cut(rest, ".")
	if !ok {
		return ctx
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ctx
	}
	var session clientSession
	if json.Unmarshal(payload, &session) != nil || session.Name == "" {
		return ctx
	}
	session.Name, session.Version = truncateRunes(session.Name, maxClientInfoRunes), truncateRunes(session.Version, maxClientInfoRunes)
	digest := sha256.Sum256([]byte(sessionID))
	session.id = hex.EncodeToString(digest[:])
	return context.WithValue(ctx, clientSessionKey{}, &session)
}

// RequestSessionID returns the isolated HTTP MCP session ID, if one was supplied.
func RequestSessionID(ctx context.Context) string {
	session, _ := ctx.Value(clientSessionKey{}).(*clientSession)
	if session == nil {
		return ""
	}
	return session.id
}

// RequestClientInfo returns the calling client's identity: the request's own clientInfo
// (stdio session or per-request _meta), else the one its --http session ID carries.
func RequestClientInfo(ctx context.Context, req *mcp.CallToolRequest) *mcp.Implementation {
	if req != nil {
		if info := req.ClientInfo(); info != nil {
			return info
		}
	}
	session, _ := ctx.Value(clientSessionKey{}).(*clientSession)
	if session == nil {
		return nil
	}
	return &session.Implementation
}

// RequestSupportsApps reports the Apps capability restored from stateless HTTP metadata.
func RequestSupportsApps(ctx context.Context) bool {
	session, _ := ctx.Value(clientSessionKey{}).(*clientSession)
	return session != nil && session.Apps
}

// RequestSupportsTasks reports the Tasks capability restored from stateless HTTP metadata.
func RequestSupportsTasks(ctx context.Context) bool {
	session, _ := ctx.Value(clientSessionKey{}).(*clientSession)
	return session != nil && session.Tasks
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
