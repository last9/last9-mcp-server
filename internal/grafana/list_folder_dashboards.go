package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListFolderDashboardsArgs struct {
	FolderUID string `json:"folder_uid" jsonschema:"(Required) Grafana folder UID from grafana_list_folders"`
}

func NewListFolderDashboardsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListFolderDashboardsArgs) (*mcp.CallToolResult, SearchResults, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ListFolderDashboardsArgs) (*mcp.CallToolResult, SearchResults, error) {
		if strings.TrimSpace(args.FolderUID) == "" {
			return nil, SearchResults{}, fmt.Errorf("folder_uid is required")
		}

		// The Grafana API proxy 404s /api/folders/{uid}/dashboards, so resolve
		// the folder's numeric id first and list via /api/search?folderIds=.
		folderBody, err := doJSONRequest(ctx, client, cfg, cfg.GrafanaAPIBaseURL+"/api/folders/"+url.PathEscape(args.FolderUID))
		if err != nil {
			return nil, SearchResults{}, fmt.Errorf("failed to fetch folder %q: %w", args.FolderUID, err)
		}
		var folder Folder
		if err := json.Unmarshal(folderBody, &folder); err != nil {
			return nil, SearchResults{}, fmt.Errorf("failed to parse folder response: %w", err)
		}
		if folder.ID == 0 {
			return nil, SearchResults{}, fmt.Errorf("folder %q not found", args.FolderUID)
		}

		u := cfg.GrafanaAPIBaseURL + "/api/search"
		params := url.Values{
			"folderIds": {strconv.Itoa(folder.ID)},
			"type":      {"dash-db"},
		}
		res, err := collectSearchHits(ctx, client, cfg, u, params)
		if err != nil {
			return nil, SearchResults{}, err
		}
		out, err := json.MarshalIndent(res, "", "  ")
		if err != nil {
			return nil, SearchResults{}, err
		}
		return &mcp.CallToolResult{
			Meta:    grafanaLinkMeta(cfg, "/dashboards/f/"+url.PathEscape(args.FolderUID)),
			Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
		}, res, nil
	}
}
