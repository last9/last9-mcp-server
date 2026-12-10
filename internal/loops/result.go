package loops

import (
	"encoding/json"
	"errors"
	"fmt"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func jsonResult(v any, link string) *mcp.CallToolResult {
	body, err := json.Marshal(v)
	if err != nil {
		return utils.ToolErrorResult(fmt.Sprintf("encode response: %v", err))
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}
	if link != "" {
		result.Meta = deeplink.ToMeta(link)
	}
	return result
}

func loopsIndexLink(cfg models.Config) string {
	return deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildLoopsLink()
}

func loopsDetailLink(cfg models.Config, id string) string {
	return deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildLoopLink(id)
}

// loopNotFoundResult is the one wording every Loops tool uses for a 404, so
// delete_loop's write-fault guidance can rely on get_loop saying "not found".
func loopNotFoundResult(id string) *mcp.CallToolResult {
	return utils.ToolErrorResult(fmt.Sprintf("loop %q not found; list_loops lists loop ids", id))
}

func isUpstreamStatus(err error, status int) bool {
	var upstream *utils.UpstreamHTTPError
	return errors.As(err, &upstream) && upstream.StatusCode == status
}

