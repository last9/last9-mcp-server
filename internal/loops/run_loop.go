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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type RunLoopArgs struct {
	LoopID string         `json:"loop_id" jsonschema:"(Required) Loop id from list_loops or create_loop"`
	DryRun *bool          `json:"dry_run,omitempty" jsonschema:"true (default) walks the graph without sending actions; false runs it in the loop's action_mode"`
	Event  map[string]any `json:"event,omitempty" jsonschema:"Trigger payload the run starts from, e.g. a sample alert; omit to use the loop's default"`
}

func NewRunLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, RunLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args RunLoopArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.LoopID)
		if id == "" {
			return utils.ToolErrorResult("loop_id is required"), nil, nil
		}
		in := apiloops.RunLoopInput{DryRun: true, Event: args.Event}
		if args.DryRun != nil {
			in.DryRun = *args.DryRun
		}
		run, err := apiloops.RunLoop(ctx, last9api.NewClient(client, cfg), id, in)
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			if isUpstreamStatus(err, http.StatusNotFound) {
				return loopNotFoundResult(id), nil, nil
			}
			if rejection, ok := apiloops.RejectionOf(err); ok && rejection.StatusCode == http.StatusForbidden {
				return roleRefusedResult("run", "run", rejection.Message), nil, nil
			}
			if rejection, ok := apiloops.RejectionOf(err); ok && rejection.StatusCode == http.StatusConflict {
				return runConflictResult(id, rejection), nil, nil
			}
			return nil, nil, err
		}
		return jsonResult(run, loopsDetailLink(cfg, id)), nil, nil
	}
}

func runConflictResult(id string, rejection apiloops.Rejection) *mcp.CallToolResult {
	if rejection.Code == "draft" {
		return utils.ToolErrorResult(fmt.Sprintf("Not run: loop %q is a draft, and only a published loop can do a real run. "+
			"If the user agrees, publish it with set_loop_lifecycle (status=published) and retry, or use dry_run=true, which works on drafts.", id))
	}
	return utils.ToolErrorResult(fmt.Sprintf("Not run: %s", rejection.Message))
}
