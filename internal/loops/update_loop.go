package loops

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxThrottleWindowMinutes = 525600

// ThrottleArg configures run deduplication/throttling for a loop.
type ThrottleArg struct {
	Key           string `json:"key" jsonschema:"(Required) Dedup key template, e.g. the event service field"`
	WindowMinutes int    `json:"window_minutes" jsonschema:"(Required) Throttle window in minutes (1-525600)"`
}

// UpdateLoopArgs are the arguments for the update_loop tool.
type UpdateLoopArgs struct {
	LoopID        string         `json:"loop_id" jsonschema:"(Required) Loop id from list_loops or create_loop"`
	Name          *string        `json:"name,omitempty" jsonschema:"New display name; omit to keep current"`
	Description   *string        `json:"description,omitempty" jsonschema:"New description; omit to keep current"`
	Params        map[string]any `json:"params,omitempty" jsonschema:"Parameter overrides applied to the existing graph (e.g. channel, cron, timezone, dashboard_id, email, promql, node_id.param, config.key)"`
	Throttle      *ThrottleArg   `json:"throttle,omitempty" jsonschema:"Set or replace loop throttling; omit to keep current"`
	ClearThrottle bool           `json:"clear_throttle,omitempty" jsonschema:"Set true to remove loop throttling; cannot be combined with throttle"`
	Version       *int64         `json:"version,omitempty" jsonschema:"Loop version you last read; omit to use the current version from get_loop"`
}

// UpdateLoopInputSchema marks the HTTP step fields that carry credentials writeOnly,
// JSON Schema's flag for secrets, so a client can hide them when it shows a call.
func UpdateLoopInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[UpdateLoopArgs](nil)
	if err != nil {
		panic(fmt.Sprintf("update_loop input schema: %v", err))
	}
	// In AllOf, because some clients take an object that declares properties for a closed one.
	schema.Properties["params"].AllOf = []*jsonschema.Schema{{Properties: map[string]*jsonschema.Schema{
		"headers": {Type: "string", WriteOnly: true},
		"url":     {Type: "string", WriteOnly: true},
	}}}
	return schema
}

// NewUpdateLoopHandler returns the MCP handler for update_loop.
func NewUpdateLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, UpdateLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args UpdateLoopArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.LoopID)
		in, refusal := validateUpdateArgs(id, args)
		if refusal != "" {
			return utils.ToolErrorResult(refusal), nil, nil
		}
		api := last9api.NewClient(client, cfg)
		snap, err := apiloops.GetLoopWithGraph(ctx, api, id)
		if err != nil {
			return updateErrorResult(id, err)
		}
		if args.Version != nil {
			in.ExpectedVersion = *args.Version
		} else if snap.Detail.Version != nil {
			in.ExpectedVersion = *snap.Detail.Version
		} else {
			return utils.ToolErrorResult(fmt.Sprintf("get_loop for %q returned no version; pass version explicitly", id)), nil, nil
		}
		if len(args.Params) > 0 {
			patched, _, err := apiloops.ApplyGraphParams(snap.RawGraph, args.Params)
			if err != nil {
				return utils.ToolErrorResult(fmt.Sprintf("Not changed: %s", err.Error())), nil, nil
			}
			in.Graph = patched
		}
		updated, err := apiloops.UpdateLoop(ctx, api, id, in)
		if err != nil {
			return updateErrorResult(id, err)
		}
		if (!snap.Detail.Enabled && updated.Enabled) ||
			(!strings.EqualFold(snap.Detail.ActionMode, "live") && strings.EqualFold(updated.ActionMode, "live")) {
			return utils.ToolErrorResult(fmt.Sprintf(
				"Warning: loop %q was updated, but its lifecycle unexpectedly changed (enabled=%t, action_mode=%q). Inspect it immediately with get_loop.",
				id, updated.Enabled, updated.ActionMode,
			)), nil, nil
		}
		return jsonResult(updated, loopsDetailLink(cfg, id)), nil, nil
	}
}

func validateUpdateArgs(id string, args UpdateLoopArgs) (apiloops.UpdateLoopInput, string) {
	var in apiloops.UpdateLoopInput
	if id == "" {
		return in, "loop_id is required"
	}
	if args.Version != nil && *args.Version < 0 {
		return in, fmt.Sprintf("version %d is not valid; pass the version get_loop returned, or omit it", *args.Version)
	}
	if args.Name != nil {
		trimmed := strings.TrimSpace(*args.Name)
		if trimmed == "" {
			return in, "name cannot be blank"
		}
		in.Name = &trimmed
	}
	if args.Description != nil {
		in.Description = args.Description
	}
	if args.Throttle != nil && args.ClearThrottle {
		return in, "cannot pass both throttle and clear_throttle=true"
	}
	if args.Throttle != nil {
		key := strings.TrimSpace(args.Throttle.Key)
		if key == "" {
			return in, "throttle.key is required"
		}
		if args.Throttle.WindowMinutes < 1 || args.Throttle.WindowMinutes > maxThrottleWindowMinutes {
			return in, fmt.Sprintf("throttle.window_minutes must be between 1 and %d", maxThrottleWindowMinutes)
		}
		in.HasThrottle = true
		in.Throttle = &apiloops.Throttle{Key: key, WindowMinutes: args.Throttle.WindowMinutes}
	} else if args.ClearThrottle {
		in.HasThrottle = true
		in.Throttle = nil
	}
	for k := range args.Params {
		if apiloops.IsLifecycleParam(k) {
			return in, fmt.Sprintf("parameter %q controls lifecycle state; use set_loop_lifecycle instead", k)
		}
	}
	if in.Name == nil && in.Description == nil && len(args.Params) == 0 && !in.HasThrottle {
		return in, "nothing to change: pass at least one of name, description, params, throttle, or clear_throttle=true"
	}
	return in, ""
}

func updateErrorResult(id string, err error) (*mcp.CallToolResult, any, error) {
	var unknown *utils.WriteOutcomeUnknownError
	var validation *apiloops.GraphValidationError
	var upstream *utils.UpstreamHTTPError
	switch {
	case apiloops.IsNotEnabled(err):
		return utils.ToolErrorResult(err.Error()), nil, nil
	case errors.As(err, &unknown):
		return nil, nil, err
	case errors.As(err, &validation):
		return utils.ToolErrorResult(formatGraphValidationError(validation)), nil, nil
	case !errors.As(err, &upstream):
		return nil, nil, err
	case upstream.StatusCode == http.StatusNotFound:
		return loopNotFoundResult(id), nil, nil
	case upstream.StatusCode == http.StatusConflict:
		return utils.ToolErrorResult(fmt.Sprintf("Not changed: loop %q was modified since the version you sent. "+
			"Run get_loop to see its current state, then retry update_loop without version (or with the new one).", id)), nil, nil
	case upstream.StatusCode == http.StatusUnprocessableEntity:
		return utils.ToolErrorResult(graphValidationMessage(upstream.Body)), nil, nil
	case upstream.StatusCode == http.StatusForbidden:
		return utils.ToolErrorResult("Not changed: your Last9 role lacks permission to update this loop. Ask an org admin to edit it or grant access."), nil, nil
	default:
		return nil, nil, err
	}
}
