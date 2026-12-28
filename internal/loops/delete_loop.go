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

type DeleteLoopArgs struct {
	LoopID  string `json:"loop_id" jsonschema:"(Required) Loop id from list_loops"`
	Confirm bool   `json:"confirm,omitempty" jsonschema:"Must be true, and only after the user confirmed the deletion. Default false"`
}

// ConfirmedByPrompt records that the user accepted the server's deletion
// prompt, which stands in for confirm=true.
func (a *DeleteLoopArgs) ConfirmedByPrompt() { a.Confirm = true }

func NewDeleteLoopHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, DeleteLoopArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args DeleteLoopArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.LoopID)
		if id == "" {
			return utils.ToolErrorResult("loop_id is required"), nil, nil
		}
		if !args.Confirm {
			return utils.ToolErrorResult(fmt.Sprintf("Not deleted: delete_loop permanently removes loop %q, its graph and its run history. "+
				"Ask the user to confirm, then call delete_loop again with loop_id=%q and confirm=true.", id, id)), nil, nil
		}
		err := apiloops.DeleteLoop(ctx, last9api.NewClient(client, cfg), id)
		switch {
		case err == nil:
		case apiloops.IsNotEnabled(err):
			return utils.ToolErrorResult(err.Error()), nil, nil
		case isUpstreamStatus(err, http.StatusNotFound):
			return utils.ToolErrorResult(fmt.Sprintf("loop %q not found; it may already be deleted. list_loops lists loop ids", id)), nil, nil
		case isUpstreamStatus(err, http.StatusForbidden):
			return utils.ToolErrorResult("deleting a loop requires a delete-scope token; a write-scope token cannot delete, and nothing was deleted"), nil, nil
		default:
			return nil, nil, err
		}
		return jsonResult(struct {
			ID      string `json:"id"`
			Deleted bool   `json:"deleted"`
		}{id, true}, loopsIndexLink(cfg)), nil, nil
	}
}
