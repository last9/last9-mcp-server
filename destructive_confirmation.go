package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/alerting"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const destructiveConfirmationRequest = "confirm"

const (
	destructiveConfirmationTTL  = 15 * time.Minute
	maxDestructiveConfirmations = 4096
)

type destructiveConfirmationStore struct {
	mu     sync.Mutex
	issued map[string]time.Time
}

type destructiveTargetResolver func(context.Context, json.RawMessage) (*mcp.CallToolResult, string, error)

func deleteNotificationChannelTargetResolver(client *http.Client, cfg models.Config) destructiveTargetResolver {
	return func(ctx context.Context, arguments json.RawMessage) (*mcp.CallToolResult, string, error) {
		var args alerting.DeleteNotificationChannelArgs
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, "", err
		}
		return alerting.ResolveDeleteNotificationChannelTarget(ctx, client, cfg, args.ChannelID)
	}
}

func confirmDestructiveWrite[In, Out any](toolName string, key []byte, next mcp.ToolHandlerFor[In, Out], resolvers ...destructiveTargetResolver) mcp.ToolHandlerFor[In, Out] {
	states := &destructiveConfirmationStore{issued: make(map[string]time.Time)}
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if !supportsFormElicitation(req) {
			return next(ctx, req, in)
		}
		if req.Params.RequestState == "" {
			state, err := newDestructiveState(toolName, req.Params.Arguments, key)
			if err != nil {
				return nil, *new(Out), fmt.Errorf("create destructive-write confirmation state: %w", err)
			}
			target := ""
			if len(resolvers) != 0 {
				result, resolved, err := resolvers[0](ctx, req.Params.Arguments)
				if result != nil || err != nil {
					return result, *new(Out), err
				}
				target = resolved
			}
			states.issue(state, utils.Now())
			return destructiveConfirmationResult(toolName, req.Params.Arguments, state, target), *new(Out), nil
		}
		if !validDestructiveState(req.Params.RequestState, toolName, req.Params.Arguments, key) || !states.consume(req.Params.RequestState, utils.Now()) {
			return nil, *new(Out), errors.New("invalid destructive-write confirmation state")
		}
		response, ok := req.Params.InputResponses[destructiveConfirmationRequest].(*mcp.ElicitResult)
		if !ok {
			return nil, *new(Out), errors.New("missing destructive-write confirmation response")
		}
		confirmed, _ := response.Content[destructiveConfirmationRequest].(bool)
		if response.Action != "accept" || !confirmed {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Deletion declined; nothing was changed."}}}, *new(Out), nil
		}
		return next(ctx, req, in)
	}
}

func supportsFormElicitation(req *mcp.CallToolRequest) bool {
	if req == nil || req.Session == nil {
		return false
	}
	params := req.Session.InitializeParams()
	return params != nil && params.Capabilities != nil && params.Capabilities.Elicitation != nil &&
		(params.Capabilities.Elicitation.Form != nil || params.Capabilities.Elicitation.URL == nil)
}

func newDestructiveState(toolName string, arguments json.RawMessage, key []byte) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	encodedNonce := base64.RawURLEncoding.EncodeToString(nonce)
	return encodedNonce + "." + destructiveStateMAC(toolName, arguments, encodedNonce, key), nil
}

func validDestructiveState(state, toolName string, arguments json.RawMessage, key []byte) bool {
	nonce, mac, ok := strings.Cut(state, ".")
	if !ok || nonce == "" || mac == "" {
		return false
	}
	want := destructiveStateMAC(toolName, arguments, nonce, key)
	return hmac.Equal([]byte(mac), []byte(want))
}

func destructiveStateMAC(toolName string, arguments json.RawMessage, nonce string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(toolName))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(arguments)
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *destructiveConfirmationStore) issue(state string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for candidate, expires := range s.issued {
		if !expires.After(now) {
			delete(s.issued, candidate)
		}
	}
	if len(s.issued) >= maxDestructiveConfirmations {
		var oldestState string
		var oldestExpiry time.Time
		for candidate, expires := range s.issued {
			if oldestState == "" || expires.Before(oldestExpiry) {
				oldestState, oldestExpiry = candidate, expires
			}
		}
		delete(s.issued, oldestState)
	}
	s.issued[state] = now.Add(destructiveConfirmationTTL)
}

func (s *destructiveConfirmationStore) consume(state string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, ok := s.issued[state]
	delete(s.issued, state)
	return ok && expires.After(now)
}

func destructiveConfirmationResult(toolName string, arguments json.RawMessage, state, resolvedTarget string) *mcp.CallToolResult {
	var fields map[string]any
	_ = json.Unmarshal(arguments, &fields)
	target := toolName
	if resolvedTarget != "" {
		target += " " + resolvedTarget
	}
	if name, ok := fields["name"].(string); ok && name != "" {
		target += fmt.Sprintf(" named %q", name)
	}
	if id, ok := fields["id"].(string); ok && id != "" {
		target += fmt.Sprintf(" (ID %s)", id)
	}
	if entityID, ok := fields["entity_id"].(string); ok && entityID != "" {
		target += fmt.Sprintf(" (entity_id %s)", entityID)
	}
	if channelID, ok := fields["channel_id"].(float64); ok && channelID > 0 {
		target += fmt.Sprintf(" (channel_id %.0f)", channelID)
	}
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{destructiveConfirmationRequest: &mcp.ElicitParams{
			Mode:    "form",
			Message: "Permanently delete " + target + "?",
			RequestedSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{destructiveConfirmationRequest: map[string]any{"type": "boolean", "title": "Confirm permanent deletion"}},
				"required":   []string{destructiveConfirmationRequest},
			},
		}},
		RequestState: state,
	}
}
