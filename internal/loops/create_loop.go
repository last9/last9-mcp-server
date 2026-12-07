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

const createNextStep = "Call run_loop with this loop_id and dry_run: true to test it. Switch it live with set_loop_lifecycle only after the user confirms."

type CreateLoopArgs struct {
	TemplateSlug    string         `json:"template_slug,omitempty" jsonschema:"Template slug from list_loop_templates (preferred)"`
	Inputs          map[string]any `json:"inputs,omitempty" jsonschema:"Template inputs keyed by the exact input names list_loop_templates returns; requires template_slug"`
	Name            string         `json:"name,omitempty" jsonschema:"Loop display name; required when template_slug is omitted"`
	ClientRequestID string         `json:"client_request_id,omitempty" jsonschema:"Caller-chosen id, reused on retries of the same create so it is applied once"`
}

// CreatedLoop is create_loop's compact, decision-ready result.
type CreatedLoop struct {
	LoopID     string   `json:"loop_id"`
	Name       string   `json:"name"`
	Status     string   `json:"status,omitempty"`
	Enabled    bool     `json:"enabled"`
	ActionMode string   `json:"action_mode,omitempty"`
	SetupGaps  []string `json:"setup_gaps,omitempty"`
	NextStep   string   `json:"next_step"`
}

func NewCreateLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateLoopArgs) (*mcp.CallToolResult, any, error) {
		in := apiloops.CreateLoopInput{
			Name:            strings.TrimSpace(args.Name),
			TemplateSlug:    strings.TrimSpace(args.TemplateSlug),
			Inputs:          args.Inputs,
			ClientRequestID: strings.TrimSpace(args.ClientRequestID),
		}
		if in.TemplateSlug == "" && in.Name == "" {
			return utils.ToolErrorResult("Pass template_slug (call list_loop_templates to find one) or, for a blank loop, name."), nil, nil
		}
		if in.TemplateSlug == "" && len(in.Inputs) > 0 {
			return utils.ToolErrorResult("inputs require template_slug; call list_loop_templates for the template and its input names."), nil, nil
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
			NextStep:   createNextStep,
		}
		if created.Enabled || created.ActionMode == "live" || created.Status == "published" {
			return utils.ToolErrorResult(fmt.Sprintf("Loop %s was created but the API reports status=%q enabled=%t action_mode=%q instead of a disabled, simulated draft. Do not run it; check it with get_loop and set_loop_lifecycle before anything else.",
				created.LoopID, created.Status, created.Enabled, created.ActionMode)), nil, nil
		}
		return jsonResult(created, loopsDetailLink(cfg, created.LoopID)), nil, nil
	}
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
	reason := rejectionReason(rejection)
	switch rejection.StatusCode {
	case http.StatusUnprocessableEntity, http.StatusBadRequest:
		return utils.ToolErrorResult(fmt.Sprintf("The Loops API rejected the create%s. Call list_loop_templates and use its exact slug and input names.", reason)), nil, nil
	case http.StatusConflict:
		return utils.ToolErrorResult(fmt.Sprintf("The Loops API refused the create%s. Call list_loop_templates to check availability, finish setup under Connectors in the Loops app, or call list_loops if a retry with the same client_request_id may already have created it.", reason)), nil, nil
	case http.StatusForbidden:
		return utils.ToolErrorResult(fmt.Sprintf("Your Last9 role lacks permission to create this loop%s. Ask an org admin to create it or grant access.", reason)), nil, nil
	}
	return nil, nil, err
}

// rejectionReason renders the API's reason as a ": ..." suffix, or "" when the refusal
// has no Loops error envelope (a viewer token refused before the Loops API, say).
func rejectionReason(r apiloops.Rejection) string {
	if r.Message == "" {
		return ""
	}
	if r.Field != "" {
		return fmt.Sprintf(": %s (field %s)", r.Message, r.Field)
	}
	return ": " + r.Message
}
