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

		matches := findRunbooks(runbooks, target)
		if len(matches) > 1 {
			return ambiguousRunbookResult(target, matches), nil, nil
		}
		if len(matches) == 0 || !matches[0].IsRunbook() {
			return utils.ToolErrorResult(fmt.Sprintf(
				"Runbook %q not found. Only published, enabled Loops with runbook.enabled=true can be invoked. Call list_loop_runbooks to see available runbooks.",
				target,
			)), nil, nil
		}
		matched := matches[0]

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

// findRunbooks resolves exact IDs before slugs, since a slug may equal another
// Loop's ID. Slugs are not unique upstream, so every slug match is returned and
// the caller refuses more than one instead of running whichever came first.
func findRunbooks(items []apiloops.Summary, target string) []apiloops.Summary {
	for _, item := range items {
		if item.ID == target {
			return []apiloops.Summary{item}
		}
	}
	var matches []apiloops.Summary
	for _, item := range items {
		if item.Runbook != nil && item.Runbook.Slug != "" && strings.EqualFold(item.Runbook.Slug, target) {
			matches = append(matches, item)
		}
	}
	return matches
}

func ambiguousRunbookResult(target string, matches []apiloops.Summary) *mcp.CallToolResult {
	ids := make([]string, len(matches))
	for i, m := range matches {
		ids[i] = m.ID
	}
	return utils.ToolErrorResult(fmt.Sprintf(
		"Runbook %q is ambiguous: %d runbooks share that slug (loop ids: %s). Re-run with the loop id of the one you mean.",
		target, len(matches), strings.Join(ids, ", "),
	))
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
