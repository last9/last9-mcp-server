package loops

import (
	"context"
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

type PreviewLoopArgs struct {
	TemplateSlug string         `json:"template_slug,omitempty" jsonschema:"Starter template slug from list_loop_templates (send either template_slug or graph, not both)"`
	Inputs       map[string]any `json:"inputs,omitempty" jsonschema:"Inputs for template_slug (only valid with template_slug)"`
	Graph        map[string]any `json:"graph,omitempty" jsonschema:"Unsaved Loop graph (send either graph or template_slug, not both)"`
	Event        map[string]any `json:"event,omitempty" jsonschema:"Optional trigger payload to preview with; omit to use the default sample event"`
	Name         string         `json:"name,omitempty" jsonschema:"Optional display name for the preview"`
}

// PreviewLoopInputSchema marks graph writeOnly, since its HTTP steps and config can carry the same
// credentials as update_loop params.
func PreviewLoopInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[PreviewLoopArgs](nil)
	if err != nil {
		panic(fmt.Sprintf("preview_loop input schema: %v", err))
	}
	schema.Properties["graph"].WriteOnly = true
	return schema
}

func NewPreviewLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, PreviewLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args PreviewLoopArgs) (*mcp.CallToolResult, any, error) {
		slug := strings.TrimSpace(args.TemplateSlug)
		hasGraph := len(args.Graph) > 0
		if slug != "" && hasGraph {
			return utils.ToolErrorResult("send template_slug or graph, not both"), nil, nil
		}
		if slug == "" && !hasGraph {
			return utils.ToolErrorResult("template_slug or graph is required"), nil, nil
		}
		if len(args.Inputs) > 0 && slug == "" {
			return utils.ToolErrorResult("inputs requires template_slug"), nil, nil
		}
		in := apiloops.PreviewLoopInput{
			TemplateSlug: slug,
			Inputs:       args.Inputs,
			Graph:        args.Graph,
			Event:        args.Event,
			Name:         strings.TrimSpace(args.Name),
		}
		run, err := apiloops.PreviewLoop(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			// A backend that predates the preview route answers 405; the arguments are not at fault.
			if isUpstreamStatus(err, http.StatusMethodNotAllowed) {
				return utils.ToolErrorResult("Loop previews are not available on this Last9 backend yet; nothing was previewed. To test it now, save a draft with create_loop and run it with run_loop dry_run=true."), nil, nil
			}
			if slug != "" && isUpstreamStatus(err, http.StatusNotFound) {
				return utils.ToolErrorResult(fmt.Sprintf("Starter template %q was not found; nothing was previewed. Pick a slug from list_loop_templates.", slug)), nil, nil
			}
			if rejection, ok := apiloops.RejectionOf(err); ok {
				switch rejection.StatusCode {
				case http.StatusForbidden:
					return roleRefusedResult("preview", "previewed", rejection.Message), nil, nil
				case http.StatusConflict, http.StatusUnprocessableEntity:
					return utils.ToolErrorResult(fmt.Sprintf("Preview failed: %s", rejection.Message)), nil, nil
				case http.StatusNotFound:
					// A graph 404 is either something the graph references or a route this backend does not serve.
					return utils.ToolErrorResult(fmt.Sprintf("Preview failed with HTTP 404: %s; nothing was previewed. Check the ids the graph references, or save a draft with create_loop and run it with run_loop dry_run=true.", rejection.Message)), nil, nil
				}
			}
			return nil, nil, err
		}
		return jsonResult(run, ""), nil, nil
	}
}
