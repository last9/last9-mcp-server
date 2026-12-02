package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/alerting"
	"last9-mcp/internal/models"
)

const destructiveConfirmationRequest = "confirm"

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
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if !supportsFormElicitation(req) {
			return next(ctx, req, in)
		}
		state := destructiveState(toolName, req.Params.Arguments, key)
		if req.Params.RequestState == "" {
			target := ""
			if len(resolvers) != 0 {
				result, resolved, err := resolvers[0](ctx, req.Params.Arguments)
				if result != nil || err != nil {
					return result, *new(Out), err
				}
				target = resolved
			}
			return destructiveConfirmationResult(toolName, req.Params.Arguments, state, target), *new(Out), nil
		}
		if !hmac.Equal([]byte(req.Params.RequestState), []byte(state)) {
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

func destructiveState(toolName string, arguments json.RawMessage, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(toolName))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(arguments)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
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
