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

type GetLoopRunArgs struct {
	RunID  string `json:"run_id" jsonschema:"(Required) Run id returned by a loop run or by get_loop"`
	StepID string `json:"step_id,omitempty" jsonschema:"Optional step id or node_id to fetch full input/output for one step"`
}

func NewGetLoopRunHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetLoopRunArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetLoopRunArgs) (*mcp.CallToolResult, any, error) {
		runID := strings.TrimSpace(args.RunID)
		if runID == "" {
			return utils.ToolErrorResult("run_id is required"), nil, nil
		}
		detail, err := apiloops.GetLoopRun(ctx, last9api.NewClient(client, cfg), runID, strings.TrimSpace(args.StepID))
		if err != nil {
			if apiloops.IsNotEnabled(err) {
				return utils.ToolErrorResult(err.Error()), nil, nil
			}
			if isUpstreamStatus(err, http.StatusNotFound) {
				return utils.ToolErrorResult(fmt.Sprintf("Run or step not found for run_id %q.", runID)), nil, nil
			}
			return nil, nil, err
		}
		return jsonResult(detail, ""), nil, nil
	}
}
