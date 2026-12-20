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

// CreateDynamicProbeArgs defines filters and bounds for arming one probe.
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

// ListDynamicProbesArgs takes no parameters.
type ListDynamicProbesArgs struct{}

// ProbeIDArgs selects one dynamic probe by ID.
type ProbeIDArgs struct {
	ProbeID string `json:"probe_id" jsonschema:"(Required) Dynamic probe ID returned by create_dynamic_probe or list_dynamic_probes"`
}

func jsonTextResult(raw []byte) *mcp.CallToolResult {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		text = "{}"
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}

// NewCreateDynamicProbeHandler returns the create_dynamic_probe MCP handler.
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
		return jsonTextResult(data), nil, nil
	}
}

// NewListDynamicProbesHandler returns the list_dynamic_probes MCP handler.
func NewListDynamicProbesHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[ListDynamicProbesArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, _ ListDynamicProbesArgs) (*mcp.CallToolResult, any, error) {
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		data, _, err := api.do(ctx, http.MethodGet, "/debug/probes", nil)
		if err != nil {
			return errResult(err), nil, nil
		}
		return jsonTextResult(data), nil, nil
	}
}

// NewGetDynamicProbeHandler returns the get_dynamic_probe MCP handler.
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
		data, _, err := api.do(ctx, http.MethodGet, "/debug/probes/"+url.PathEscape(id), nil)
		if err != nil {
			return errResult(err), nil, nil
		}
		return jsonTextResult(data), nil, nil
	}
}

// NewDeleteDynamicProbeHandler returns the delete_dynamic_probe MCP handler.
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
		if _, _, err := api.do(ctx, http.MethodDelete, "/debug/probes/"+url.PathEscape(id), nil); err != nil {
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &unknown) {
				return nil, nil, err
			}
			return errResult(err), nil, nil
		}
		out, _ := json.Marshal(map[string]any{"deleted": true, "probe_id": id})
		return jsonTextResult(out), nil, nil
	}
}
