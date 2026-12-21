package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type SetLoopLifecycleArgs struct {
	LoopID      string `json:"loop_id" jsonschema:"(Required) Loop id from list_loops or create_loop"`
	Status      string `json:"status,omitempty" jsonschema:"draft or published; omit to keep the current status"`
	Enabled     *bool  `json:"enabled,omitempty" jsonschema:"true lets triggers start runs; false stops them; omit to keep"`
	ActionMode  string `json:"action_mode,omitempty" jsonschema:"simulated (actions are recorded, not sent) or live (actions are sent); omit to keep"`
	ConfirmLive bool   `json:"confirm_live,omitempty" jsonschema:"Must be true to set action_mode=live, and only after the user confirmed. Default false"`
	Version     *int64 `json:"version,omitempty" jsonschema:"Loop version you last read; omit to use the current version from get_loop"`
}

func NewSetLoopLifecycleHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SetLoopLifecycleArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SetLoopLifecycleArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.LoopID)
		in, refusal := lifecycleInput(id, args)
		if refusal != "" {
			return utils.ToolErrorResult(refusal), nil, nil
		}
		api := last9api.NewClient(client, cfg)
		if args.Version != nil {
			in.ExpectedVersion = *args.Version
		} else {
			current, err := apiloops.GetLoop(ctx, api, id)
			if err != nil {
				return lifecycleErrorResult(id, err)
			}
			if current.Version == nil {
				return utils.ToolErrorResult(fmt.Sprintf("get_loop for %q returned no version; pass version explicitly", id)), nil, nil
			}
			in.ExpectedVersion = *current.Version
		}
		updated, err := apiloops.UpdateLoopLifecycle(ctx, api, id, in)
		if err != nil {
			return lifecycleErrorResult(id, err)
		}
		return jsonResult(updated, loopsDetailLink(cfg, id)), nil, nil
	}
}

func lifecycleInput(id string, args SetLoopLifecycleArgs) (apiloops.UpdateLifecycleInput, string) {
	var in apiloops.UpdateLifecycleInput
	if id == "" {
		return in, "loop_id is required"
	}
	if args.Version != nil && *args.Version < 0 {
		return in, fmt.Sprintf("version %d is not valid; pass the version get_loop returned, or omit it", *args.Version)
	}
	status := strings.ToLower(strings.TrimSpace(args.Status))
	mode := strings.ToLower(strings.TrimSpace(args.ActionMode))
	switch status {
	case "":
	case "draft", "published":
		in.Status = &status
	default:
		return in, fmt.Sprintf("status %q is not valid; use draft or published", args.Status)
	}
	switch mode {
	case "":
	case "simulated":
		in.ActionMode = &mode
	case "live":
		if !args.ConfirmLive {
			return in, "Not changed: action_mode=live makes this loop send real actions (messages, tickets, API calls) every time it runs. " +
				"Ask the user to confirm, then call set_loop_lifecycle again with the same arguments plus confirm_live=true."
		}
		in.ActionMode = &mode
	default:
		return in, fmt.Sprintf("action_mode %q is not valid; use simulated or live", args.ActionMode)
	}
	in.Enabled = args.Enabled
	if in.Status == nil && in.ActionMode == nil && in.Enabled == nil {
		return in, "nothing to change: pass at least one of status, enabled or action_mode"
	}
	return in, ""
}

func lifecycleErrorResult(id string, err error) (*mcp.CallToolResult, any, error) {
	var unknown *utils.WriteOutcomeUnknownError
	var upstream *utils.UpstreamHTTPError
	switch {
	case apiloops.IsNotEnabled(err):
		return utils.ToolErrorResult(err.Error()), nil, nil
	case errors.As(err, &unknown) || !errors.As(err, &upstream):
		return nil, nil, err
	case upstream.StatusCode == http.StatusNotFound:
		return loopNotFoundResult(id), nil, nil
	case upstream.StatusCode == http.StatusConflict:
		return utils.ToolErrorResult(fmt.Sprintf("Not changed: loop %q was modified since the version you sent. "+
			"Run get_loop to see its current state, then retry set_loop_lifecycle without version (or with the new one).", id)), nil, nil
	case upstream.StatusCode == http.StatusUnprocessableEntity:
		return utils.ToolErrorResult(graphValidationMessage(upstream.Body)), nil, nil
	default:
		return nil, nil, err
	}
}

type graphIssue struct {
	NodeID      string `json:"node_id"`
	NodeIDCamel string `json:"nodeId"`
	Node        string `json:"node"`
	Field       string `json:"field"`
	Message     string `json:"message"`
}

// graphValidationMessage lists node-level issues from a 422 body Do has already sanitized.
func graphValidationMessage(body string) string {
	var envelope struct {
		Message string `json:"message"`
		Errors  []graphIssue
		Error   struct {
			Message string       `json:"message"`
			Issues  []graphIssue `json:"issues"`
			Node    string       `json:"node"`
			Field   string       `json:"field"`
		} `json:"error"`
		ErrorDetails struct {
			Message string       `json:"message"`
			Errors  []graphIssue `json:"errors"`
		} `json:"error_details"`
	}
	_ = json.Unmarshal([]byte(body), &envelope)
	issues := append(envelope.Errors, envelope.ErrorDetails.Errors...)
	issues = append(issues, envelope.Error.Issues...)
	if envelope.Error.Node != "" || envelope.Error.Field != "" {
		issues = append(issues, graphIssue{Node: envelope.Error.Node, Field: envelope.Error.Field, Message: envelope.Error.Message})
	}
	var b strings.Builder
	b.WriteString("Not changed: the loop graph failed validation. Fix these nodes (get_loop shows the graph), then retry.")
	for _, issue := range issues {
		node := firstNonEmpty(issue.NodeID, issue.NodeIDCamel, issue.Node)
		b.WriteString("\n- ")
		if node != "" {
			b.WriteString("node " + node)
			if issue.Field != "" {
				b.WriteString(" field " + issue.Field)
			}
			b.WriteString(": ")
		} else if issue.Field != "" {
			b.WriteString("field " + issue.Field + ": ")
		}
		if apiloops.IsSecretKey(issue.Field) {
			b.WriteString("value rejected (message redacted)")
		} else {
			b.WriteString(utils.SanitizeUpstreamBody(issue.Message))
		}
	}
	if len(issues) == 0 {
		if msg := firstNonEmpty(envelope.Error.Message, envelope.ErrorDetails.Message, envelope.Message); msg != "" {
			b.WriteString("\n- " + utils.SanitizeUpstreamBody(msg))
		}
	}
	return b.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
