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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var createNextSteps = []string{
	"Review the loop with get_loop using this loop_id.",
	"Dry-run with run_loop (dry_run defaults to true) using this loop_id.",
	"Publish or enable only through set_loop_lifecycle after the user confirms; this create never goes live.",
}

type CreateLoopArgs struct {
	TemplateSlug    string         `json:"template_slug,omitempty" jsonschema:"Template slug from list_loop_templates (preferred)"`
	Params          map[string]any `json:"params,omitempty" jsonschema:"Template field overrides; mapped to API inputs. Requires template_slug. Use exact names from list_loop_templates; never invent Slack channels or recipients"`
	Name            string         `json:"name,omitempty" jsonschema:"Loop display name; required when template_slug is omitted"`
	ClientRequestID string         `json:"client_request_id,omitempty" jsonschema:"Optional idempotency key; reuse only to retry this create. Omit if the API rejects it"`
}

// CreatedLoop is create_loop's compact, decision-ready result.
type CreatedLoop struct {
	LoopID     string   `json:"loop_id"`
	Name       string   `json:"name"`
	Status     string   `json:"status,omitempty"`
	Enabled    bool     `json:"enabled"`
	ActionMode string   `json:"action_mode,omitempty"`
	SetupGaps  []string `json:"setup_gaps,omitempty"`
	NextSteps  []string `json:"next_steps"`
}

func NewCreateLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateLoopArgs) (*mcp.CallToolResult, any, error) {
		return createLoop(ctx, client, cfg, args)
	}
}

func createLoop(ctx context.Context, client *http.Client, cfg models.Config, args CreateLoopArgs) (*mcp.CallToolResult, any, error) {
	in := apiloops.CreateLoopInput{
		Name:            strings.TrimSpace(args.Name),
		TemplateSlug:    strings.TrimSpace(args.TemplateSlug),
		Inputs:          args.Params,
		ClientRequestID: strings.TrimSpace(args.ClientRequestID),
	}
	if in.TemplateSlug == "" && in.Name == "" {
		return utils.ToolErrorResult("Pass template_slug (call list_loop_templates to find one) or, for a blank loop, name."), nil, nil
	}
	if in.TemplateSlug == "" && len(in.Inputs) > 0 {
		return utils.ToolErrorResult("params require template_slug; call list_loop_templates for the template and its required_params."), nil, nil
	}
	detail, err := apiloops.CreateLoop(ctx, last9api.NewClient(client, cfg), in)
	if err != nil {
		return createLoopError(err)
	}
	created := CreatedLoop{
		LoopID:     detail.ID,
		Name:       detail.Name,
		Status:     detail.Status,
		Enabled:    detail.Enabled,
		ActionMode: detail.ActionMode,
		SetupGaps:  detail.SetupGaps,
		NextSteps:  append([]string(nil), createNextSteps...),
	}
	if created.Enabled || strings.EqualFold(created.ActionMode, "live") || strings.EqualFold(created.Status, "published") {
		return utils.ToolErrorResult(fmt.Sprintf("Loop %s was created but the API reports status=%q enabled=%t action_mode=%q instead of a disabled, simulated draft. Do not run it; check it with get_loop before anything else.",
			created.LoopID, created.Status, created.Enabled, created.ActionMode)), nil, nil
	}
	return jsonResult(created, loopsDetailLink(cfg, created.LoopID)), nil, nil
}

func createLoopError(err error) (*mcp.CallToolResult, any, error) {
	var unknown *utils.WriteOutcomeUnknownError
	if errors.As(err, &unknown) {
		return nil, nil, err
	}
	if apiloops.IsNotEnabled(err) {
		return utils.ToolErrorResult(err.Error()), nil, nil
	}
	rejection, ok := apiloops.RejectionOf(err)
	if !ok {
		return nil, nil, err
	}
	reason := rejection.Message
	if rejection.Field != "" {
		reason = fmt.Sprintf("%s (field %s)", reason, rejection.Field)
	}
	switch rejection.StatusCode {
	case http.StatusUnprocessableEntity, http.StatusBadRequest:
		if rejection.Field == apiloops.ClientRequestIDField {
			return utils.ToolErrorResult(fmt.Sprintf("The Loops API does not accept client_request_id yet: %s. Retry this create without client_request_id; nothing was created.", reason)), nil, nil
		}
		return utils.ToolErrorResult(fmt.Sprintf("The Loops API rejected the create: %s. Call list_loop_templates and use its exact slug and required_params as params keys.", reason)), nil, nil
	case http.StatusConflict:
		return utils.ToolErrorResult(fmt.Sprintf("The Loops API refused the create: %s. Call list_loop_templates to check availability, finish setup under Connectors in the Loops app, or call list_loops / get_loop if an earlier attempt may already have created it.", reason)), nil, nil
	case http.StatusForbidden:
		return utils.ToolErrorResult(fmt.Sprintf("Your Last9 role lacks permission to create this loop: %s. Ask an org admin to create it or grant access.", reason)), nil, nil
	}
	return nil, nil, err
}
