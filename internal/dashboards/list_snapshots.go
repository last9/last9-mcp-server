package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListDashboardSnapshotsArgs struct {
	DashboardID string `json:"dashboard_id" jsonschema:"(Required) Dashboard UUID whose snapshots to list"`
}

func NewListDashboardSnapshotsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListDashboardSnapshotsArgs) (*mcp.CallToolResult, any, error) {
	dlBuilder := deeplink.NewBuilderForConfig(cfg)
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ListDashboardSnapshotsArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.DashboardID) == "" {
			return nil, nil, errors.New("dashboard_id is required")
		}

		u := cfg.APIBaseURL + constants.EndpointDashboardSnapshots + "?" + url.Values{
			"dashboard_id": {args.DashboardID},
		}.Encode()

		body, _, err := doJSONRequest(ctx, client, cfg, http.MethodGet, u, nil)
		if err != nil {
			return nil, nil, mapSnapshotAPIError(err)
		}

		body = attachSnapshotLinks(dlBuilder, body)
		return jsonTextResult(body, dlBuilder.BuildDashboardLink(args.DashboardID)), nil, nil
	}
}

func attachSnapshotLinks(dlBuilder *deeplink.Builder, body []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		return body
	}
	items, ok := payload["snapshots"].([]any)
	if !ok {
		return body
	}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, ok := row["id"].(string); ok && strings.TrimSpace(id) != "" {
			row["url"] = dlBuilder.BuildDashboardSnapshotLink(id)
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return body
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}
