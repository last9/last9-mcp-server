package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/alerting"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/loops"
	"last9-mcp/internal/models"
)

const destructiveConfirmationRequest = "confirm"

var errInvalidDestructiveWriteState = errors.New("invalid destructive-write confirmation state")

type destructiveConfirmer struct {
	tickets             ticketSigner
	disableElicitation  bool
	noElicitationRefuse map[string]func(json.RawMessage) *mcp.CallToolResult
}

// promptConfirmable is implemented by arguments that carry their own
// confirmation flag for clients without elicitation; an accepted prompt sets
// it, so the user is not asked a second time.
type promptConfirmable interface {
	ConfirmedByPrompt()
}

// promptedWrite is implemented by arguments of a non-delete tool that asks the
// user first; an empty message means this call needs no prompt.
type promptedWrite interface {
	ConfirmationMessage() string
}

// versionedWrite is implemented by arguments of a write the API refuses once
// the target has moved past the version the user was asked about.
type versionedWrite interface {
	ApplyToVersion(version int64)
}

type confirmationTarget struct {
	Description string
	Version     *int64
}

type destructiveTargetResolver func(context.Context, json.RawMessage) (*mcp.CallToolResult, confirmationTarget, error)

func deleteNotificationChannelTargetResolver(client *http.Client, cfg models.Config) destructiveTargetResolver {
	return func(ctx context.Context, arguments json.RawMessage) (*mcp.CallToolResult, confirmationTarget, error) {
		var args alerting.DeleteNotificationChannelArgs
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, confirmationTarget{}, err
		}
		result, description, err := alerting.ResolveDeleteNotificationChannelTarget(ctx, client, cfg, args.ChannelID)
		return result, confirmationTarget{Description: description}, err
	}
}

func loopVersionResolver(client *http.Client, cfg models.Config) destructiveTargetResolver {
	return func(ctx context.Context, arguments json.RawMessage) (*mcp.CallToolResult, confirmationTarget, error) {
		var args loops.SetLoopLifecycleArgs
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, confirmationTarget{}, err
		}
		result, version, err := loops.ResolveLoopVersion(ctx, last9api.NewClient(client, cfg), args)
		return result, confirmationTarget{Version: &version}, err
	}
}

func newDestructiveConfirmer(key []byte) *destructiveConfirmer {
	return &destructiveConfirmer{tickets: newTicketSigner(key)}
}

func confirmDestructiveWrite[In, Out any](confirmer *destructiveConfirmer, toolName string, next mcp.ToolHandlerFor[In, Out], resolvers ...destructiveTargetResolver) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		// A retry carrying confirmation state is never a legacy call, whatever
		// capabilities it now claims; otherwise a declined delete could run.
		retry := req.Params.RequestState != "" || req.Params.InputResponses != nil
		prompted, isPrompted := any(&in).(promptedWrite)
		if !retry && isPrompted && prompted.ConfirmationMessage() == "" {
			return next(ctx, req, in)
		}
		// Sign the validated arguments rather than the wire bytes, so member
		// order and number spelling cannot invalidate a confirmation.
		arguments, err := json.Marshal(in)
		if err != nil {
			return nil, *new(Out), fmt.Errorf("encode destructive-write arguments: %w", err)
		}
		if !retry && (confirmer.disableElicitation || !supportsFormElicitation(req)) {
			if refuse := confirmer.noElicitationRefuse[toolName]; refuse != nil {
				return refuse(arguments), *new(Out), nil
			}
			return next(ctx, req, in)
		}
		action := ticketAction{Tool: toolName, Arguments: arguments}
		if !retry {
			if _, err := ticketOwner(ctx, toolName); err != nil {
				return nil, *new(Out), err
			}
			var target confirmationTarget
			if len(resolvers) != 0 {
				result, resolved, err := resolvers[0](ctx, req.Params.Arguments)
				if result != nil || err != nil {
					return result, *new(Out), err
				}
				target = resolved
			}
			state, err := confirmer.tickets.issue(ctx, action, ticketDetails{Version: target.Version})
			if err != nil {
				return nil, *new(Out), err
			}
			if isPrompted {
				return confirmationResult(prompted.ConfirmationMessage(), "Confirm", state), *new(Out), nil
			}
			return destructiveConfirmationResult(toolName, arguments, state, target.Description), *new(Out), nil
		}
		ticket, err := confirmer.tickets.verify(ctx, req.Params.RequestState, action)
		if err != nil {
			return nil, *new(Out), ticketErrorForCaller(ctx, toolName, err, errInvalidDestructiveWriteState)
		}
		response, ok := req.Params.InputResponses[destructiveConfirmationRequest].(*mcp.ElicitResult)
		if !ok {
			return nil, *new(Out), errors.New("missing destructive-write confirmation response")
		}
		confirmed, _ := response.Content[destructiveConfirmationRequest].(bool)
		if response.Action != "accept" || !confirmed {
			declined := "Deletion declined; nothing was changed."
			if isPrompted {
				declined = "The user declined; nothing was changed."
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: declined}}}, *new(Out), nil
		}
		if confirmable, ok := any(&in).(promptConfirmable); ok {
			confirmable.ConfirmedByPrompt()
		}
		if versioned, ok := any(&in).(versionedWrite); ok && ticket.Version != nil {
			versioned.ApplyToVersion(*ticket.Version)
		}
		return next(ctx, req, in)
	}
}

// supportsFormElicitation reads the capabilities sent with the request, as
// 2026-07-28 clients do; the SDK falls back to initialize for older clients.
// An empty elicitation capability means form, per the earlier spec.
func supportsFormElicitation(req *mcp.CallToolRequest) bool {
	if req == nil {
		return false
	}
	capabilities := req.ClientCapabilities()
	return capabilities != nil && capabilities.Elicitation != nil &&
		(capabilities.Elicitation.Form != nil || capabilities.Elicitation.URL == nil)
}

func destructiveConfirmationResult(toolName string, arguments json.RawMessage, state, resolvedTarget string) *mcp.CallToolResult {
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber() // float64 would round IDs above 2^53
	_ = decoder.Decode(&fields)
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
	if loopID, ok := fields["loop_id"].(string); ok && loopID != "" {
		target += fmt.Sprintf(" (loop_id %s)", loopID)
	}
	if entityID, ok := fields["entity_id"].(string); ok && entityID != "" {
		target += fmt.Sprintf(" (entity_id %s)", entityID)
	}
	if channelID, ok := fields["channel_id"].(json.Number); ok && channelID != "0" {
		target += fmt.Sprintf(" (channel_id %s)", channelID)
	}
	return confirmationResult("Permanently delete "+target+"?", "Confirm permanent deletion", state)
}

func confirmationResult(message, title, state string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{destructiveConfirmationRequest: &mcp.ElicitParams{
			Mode:    "form",
			Message: message,
			RequestedSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{destructiveConfirmationRequest: map[string]any{"type": "boolean", "title": title}},
				"required":   []string{destructiveConfirmationRequest},
			},
		}},
		RequestState: state,
	}
}
