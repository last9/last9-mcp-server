package grafana

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ListFoldersArgs struct{}

type folderList struct {
	Folders []Folder `json:"folders"`
}

func NewListFoldersHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListFoldersArgs) (*mcp.CallToolResult, folderList, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, _ ListFoldersArgs) (*mcp.CallToolResult, folderList, error) {
		body, err := doJSONRequest(ctx, client, cfg, cfg.GrafanaAPIBaseURL+"/api/folders")
		if err != nil {
			return nil, folderList{}, err
		}
		var folders []Folder
		if err := json.Unmarshal(body, &folders); err != nil {
			return nil, folderList{}, fmt.Errorf("failed to parse folders response: %w", err)
		}
		out, err := json.MarshalIndent(folders, "", "  ")
		if err != nil {
			return nil, folderList{}, err
		}
		if folders == nil {
			folders = []Folder{}
		}
		return &mcp.CallToolResult{
			Meta:    grafanaLinkMeta(cfg, "/dashboards"),
			Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
		}, folderList{Folders: folders}, nil
	}
}
