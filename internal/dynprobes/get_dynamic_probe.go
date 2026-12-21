package dynprobes

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ProbeIDArgs struct {
	ProbeID string `json:"probe_id" jsonschema:"(Required) Dynamic probe ID"`
}

func NewGetDynamicProbeHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[ProbeIDArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ProbeIDArgs) (*mcp.CallToolResult, any, error) {
		id := strings.TrimSpace(args.ProbeID)
		if id == "" {
			return errResult(fmt.Errorf("probe_id is required")), nil, nil
		}
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		data, status, err := api.do(ctx, http.MethodGet, "/debug/probes/"+url.PathEscape(id), nil)
		if err != nil {
			return errResult(api.probeLookupError(ctx, id, status, err)), nil, nil
		}
		return jsonTextResult(data), nil, nil
	}
}
