package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type RunLoopRunbookArgs struct {
	Runbook string         `json:"runbook" jsonschema:"(Required) Runbook slug or loop id from list_loop_runbooks"`
	Inputs  map[string]any `json:"inputs,omitempty" jsonschema:"Optional input values declared by the runbook's schema"`
	DryRun  *bool          `json:"dry_run,omitempty" jsonschema:"true (default) simulates the run; false runs live only when the runbook allows live runs"`
}

func NewRunLoopRunbookHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, RunLoopRunbookArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args RunLoopRunbookArgs) (*mcp.CallToolResult, any, error) {
		target := strings.TrimSpace(args.Runbook)
		if target == "" {
			return utils.ToolErrorResult("runbook is required (use list_loop_runbooks to discover opted-in published Loops)"), nil, nil
		}

		apiClient := last9api.NewClient(client, cfg)
		runbooks, err := apiloops.ListRunbooks(ctx, apiClient, "")
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			return nil, nil, err
		}

		matched := findRunbook(runbooks, target)
		if matched == nil || !matched.IsRunbook() {
			return utils.ToolErrorResult(fmt.Sprintf(
				"Runbook %q not found. Only published, enabled Loops with runbook.enabled=true can be invoked. Call list_loop_runbooks to see available runbooks.",
				target,
			)), nil, nil
		}

		if validationErr := validateRunbookInputs(matched.Runbook.Inputs, args.Inputs); validationErr != "" {
			return utils.ToolErrorResult(fmt.Sprintf("Invalid inputs for runbook %q: %s", target, validationErr)), nil, nil
		}

		dryRun := true
		if args.DryRun != nil {
			dryRun = *args.DryRun
		}
		if !dryRun && !matched.Runbook.AllowLiveRun {
			return utils.ToolErrorResult(fmt.Sprintf(
				"Live execution is disabled for runbook %q (allowLiveRun=false). Re-run with dry_run=true or ask an editor to enable live runbook invocation.",
				target,
			)), nil, nil
		}

		run, err := apiloops.RunLoop(ctx, apiClient, matched.ID, apiloops.RunLoopInput{
			DryRun: dryRun,
			Event:  args.Inputs,
		})
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			if isUpstreamStatus(err, http.StatusNotFound) {
				return loopNotFoundResult(matched.ID), nil, nil
			}
			if rejection, ok := apiloops.RejectionOf(err); ok {
				switch rejection.StatusCode {
				case http.StatusForbidden:
					return roleRefusedResult("run", "run", rejection.Message), nil, nil
				case http.StatusConflict:
					return runConflictResult(matched.ID, rejection), nil, nil
				}
			}
			return nil, nil, err
		}
		return jsonResult(run, loopsDetailLink(cfg, matched.ID)), nil, nil
	}
}

// findRunbook resolves exact IDs before slugs: a slug may equal another Loop's
// ID, and matching it first would run the wrong Loop under the wrong policy.
func findRunbook(items []apiloops.Summary, target string) *apiloops.Summary {
	for i := range items {
		if items[i].ID == target {
			return &items[i]
		}
	}
	for i := range items {
		if items[i].Runbook != nil && items[i].Runbook.Slug != "" && strings.EqualFold(items[i].Runbook.Slug, target) {
			return &items[i]
		}
	}
	return nil
}

func validateRunbookInputs(defs []apiloops.RunbookInput, inputs map[string]any) string {
	var problems []string
	declared := make(map[string]bool, len(defs))
	for _, def := range defs {
		declared[def.Name] = true
	}
	// Undeclared keys would reach the run event unvalidated, bypassing the runbook's schema.
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		if !declared[name] {
			problems = append(problems, fmt.Sprintf("undeclared input %q", name))
		}
	}
	for _, def := range defs {
		val, exists := inputs[def.Name]
		if !exists || val == nil {
			if def.Required {
				problems = append(problems, fmt.Sprintf("missing required input %q", def.Name))
			}
			continue
		}
		if s, ok := val.(string); ok && strings.TrimSpace(s) == "" && def.Required {
			problems = append(problems, fmt.Sprintf("required input %q cannot be empty", def.Name))
			continue
		}
		switch def.Type {
		case "string":
			if _, ok := val.(string); !ok {
				problems = append(problems, fmt.Sprintf("input %q must be a string", def.Name))
			}
		case "number":
			switch val.(type) {
			case float64, float32, int, int64, int32, json.Number:
			default:
				problems = append(problems, fmt.Sprintf("input %q must be a number", def.Name))
			}
		case "boolean":
			if _, ok := val.(bool); !ok {
				problems = append(problems, fmt.Sprintf("input %q must be a boolean", def.Name))
			}
		}
	}
	return strings.Join(problems, "; ")
}
