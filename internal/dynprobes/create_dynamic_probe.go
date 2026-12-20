package dynprobes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type CreateDynamicProbeArgs struct {
	ServiceName   string  `json:"service_name,omitempty" jsonschema:"Optional service name filter"`
	PathPrefix    string  `json:"path_prefix,omitempty" jsonschema:"Optional HTTP path prefix filter (e.g. /v1/orders)"`
	Method        string  `json:"method,omitempty" jsonschema:"Optional HTTP method filter (e.g. GET, POST)"`
	MinStatus     int     `json:"min_status,omitempty" jsonschema:"Optional minimum HTTP status code filter (e.g. 500)"`
	MinDurationMs float64 `json:"min_duration_ms,omitempty" jsonschema:"Optional minimum latency filter in milliseconds"`
	MaxCaptures   int     `json:"max_captures,omitempty" jsonschema:"Maximum exchanges to capture before auto-disarm (default 25, server max 100)"`
	TTLSeconds    int     `json:"ttl_seconds,omitempty" jsonschema:"Probe lifetime in seconds (default 120, server max 600)"`
	CaptureBodies bool    `json:"capture_bodies,omitempty" jsonschema:"Opt-in redacted request/response body prefix capture (default false)"`
}

func NewCreateDynamicProbeHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[CreateDynamicProbeArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateDynamicProbeArgs) (*mcp.CallToolResult, any, error) {
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		data, _, err := api.do(ctx, http.MethodPost, "/debug/probes", args)
		if err != nil {
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &unknown) {
				return nil, nil, err
			}
			return errResult(err), nil, nil
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(data, &created); err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("invalid create dynamic probe response: %w", err))
		}
		if strings.TrimSpace(created.ID) == "" {
			return nil, nil, utils.MarkUnusableWriteResponse(errors.New("invalid create dynamic probe response: API response is missing id"))
		}
		return jsonTextResult(data), nil, nil
	}
}
