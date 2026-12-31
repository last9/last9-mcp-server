package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/deeplink"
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
	ConfirmLive bool   `json:"confirm_live,omitempty" jsonschema:"True only after the user confirmed; the server still asks the user itself. Default false"`
	Version     *int64 `json:"version,omitempty" jsonschema:"Loop version you last read; omit to use the current version from get_loop"`
}

// ConfirmedByPrompt records that the user accepted the server's go-live prompt.
func (a *SetLoopLifecycleArgs) ConfirmedByPrompt() { a.ConfirmLive = true }

// ApplyToVersion limits the change to the loop version the user was asked about.
func (a *SetLoopLifecycleArgs) ApplyToVersion(version int64) { a.Version = &version }

// ConfirmationMessage is the question to ask before a loop goes live. It is
// empty for other changes, and for invalid calls, which keep their own error.
func (a *SetLoopLifecycleArgs) ConfirmationMessage() string {
	confirmed := *a
	confirmed.ConfirmLive = true
	id := strings.TrimSpace(a.LoopID)
	in, refusal := lifecycleInput(id, confirmed)
	if refusal != "" || in.ActionMode == nil || *in.ActionMode != "live" {
		return ""
	}
	return fmt.Sprintf("Make loop %s live? It will send real messages, tickets and API calls every time it runs.", id)
}

// NoElicitationLiveRefusal refuses action_mode=live when the server cannot ask
// the user directly, pointing them to the Last9 UI instead of trusting confirm_live.
func NoElicitationLiveRefusal(cfg models.Config) func(json.RawMessage) *mcp.CallToolResult {
	return func(arguments json.RawMessage) *mcp.CallToolResult {
		var args SetLoopLifecycleArgs
		_ = json.Unmarshal(arguments, &args)
		id := strings.TrimSpace(args.LoopID)
		link := loopsDetailLink(cfg, id)
		msg := fmt.Sprintf("Not changed: switching loop %q to action_mode=live requires direct user confirmation, which is not available in this session.", id)
		if link != "" {
			msg += " Ask the user to switch it to live in the Last9 UI: " + link + " (you can still publish or enable it in simulated mode here)."
		} else {
			msg += " Ask the user to switch it to live in the Last9 UI (you can still publish or enable it in simulated mode here)."
		}
		result := utils.ToolErrorResult(msg)
		if link != "" {
			result.Meta = deeplink.ToMeta(link)
		}
		return result
	}
}

func NewSetLoopLifecycleHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SetLoopLifecycleArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SetLoopLifecycleArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.LoopID)
		in, refusal := lifecycleInput(id, args)
		if refusal != "" {
			return utils.ToolErrorResult(refusal), nil, nil
		}
		api := last9api.NewClient(client, cfg)
		unresolved, version, err := ResolveLoopVersion(ctx, api, args)
		if unresolved != nil || err != nil {
			return unresolved, nil, err
		}
		in.ExpectedVersion = version
		updated, err := apiloops.UpdateLoopLifecycle(ctx, api, id, in)
		if err != nil {
			return lifecycleErrorResult(id, err)
		}
		return jsonResult(updated, loopsDetailLink(cfg, id)), nil, nil
	}
}

// ResolveLoopVersion returns the version in args, or the loop's current one when omitted.
func ResolveLoopVersion(ctx context.Context, api *last9api.Client, args SetLoopLifecycleArgs) (*mcp.CallToolResult, int64, error) {
	if args.Version != nil {
		return nil, *args.Version, nil
	}
	id := strings.TrimSpace(args.LoopID)
	current, err := apiloops.GetLoop(ctx, api, id)
	if err != nil {
		result, _, err := lifecycleErrorResult(id, err)
		return result, 0, err
	}
	if current.Version == nil {
		return utils.ToolErrorResult(fmt.Sprintf("get_loop for %q returned no version; pass version explicitly", id)), 0, nil
	}
	return nil, *current.Version, nil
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
	case upstream.StatusCode == http.StatusForbidden:
		rejection, _ := apiloops.RejectionOf(err)
		return roleRefusedResult("change", "changed", rejection.Message), nil, nil
	case upstream.StatusCode == http.StatusConflict:
		return utils.ToolErrorResult(fmt.Sprintf("Not changed: loop %q was modified since the version you sent. "+
			"Run get_loop to see its current state, then retry set_loop_lifecycle without version (or with the new one).", id)), nil, nil
	case upstream.StatusCode == http.StatusUnprocessableEntity:
		return utils.ToolErrorResult(graphValidationMessage(upstream.Body)), nil, nil
	default:
		return nil, nil, err
	}
}

func formatGraphValidationError(v *apiloops.GraphValidationError) string {
	var b strings.Builder
	b.WriteString("Not changed: the loop graph failed validation. Fix these nodes (get_loop shows the graph), then retry.")
	for _, issue := range v.Issues {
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
	if len(v.Issues) == 0 {
		if v.Message != "" {
			b.WriteString("\n- " + utils.SanitizeUpstreamBody(v.Message))
		} else {
			b.WriteString("\n- Validation details were truncated or could not be parsed; call get_loop to inspect the graph.")
		}
	}
	return b.String()
}

// graphValidationMessage formats node-level issues from a 422 body string.
func graphValidationMessage(body string) string {
	return formatGraphValidationError(apiloops.ParseGraphValidationError([]byte(body)))
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
