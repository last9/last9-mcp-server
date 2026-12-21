package dynprobes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func NewDeleteDynamicProbeHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[ProbeIDArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ProbeIDArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.ProbeID)
		if id == "" {
			return errResult(fmt.Errorf("probe_id is required")), nil, nil
		}
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		if _, status, err := api.do(ctx, http.MethodDelete, "/debug/probes/"+url.PathEscape(id), nil); err != nil {
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &unknown) {
				return nil, nil, err
			}
			return errResult(api.probeLookupError(ctx, id, status, err)), nil, nil
		}
		out, _ := json.Marshal(map[string]any{"deleted": true, "probe_id": id})
		return jsonTextResult(out), nil, nil
	}
}
