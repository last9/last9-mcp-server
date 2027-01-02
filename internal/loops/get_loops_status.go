package loops

import (
	"context"
	"net/http"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type emptyArgs struct{}

func NewGetLoopsStatusHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, emptyArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		apiClient := last9api.NewClient(client, cfg)
		enabled, err := apiloops.ProbeEnabled(ctx, apiClient)
		if err != nil && !apiloops.IsNotEnabled(err) {
			return nil, nil, err
		}
		status := apiloops.StatusResponse(enabled, err)
		if enabled {
			readiness := apiloops.FetchReadiness(ctx, apiClient)
			links := deeplink.NewBuilderForConfig(cfg)
			status.ConnectedConnectors = readiness.ConnectedConnectors
			status.SlackChannelsCount = readiness.SlackChannelsCount
			status.GitHubReposCount = readiness.GitHubReposCount
			status.SampleSlackChannels = readiness.SampleSlackChannels
			status.SampleGitHubRepos = readiness.SampleGitHubRepos
			status.ReadinessUnavailable = readiness.Unavailable
			status.ConnectURLs = map[string]string{
				"connectors": links.BuildLoopsConnectorsLink(""),
				"slack":      links.BuildLoopsConnectorsLink("slack"),
				"github":     links.BuildLoopsConnectorsLink("github"),
			}
		}
		return jsonResult(status, loopsIndexLink(cfg)), nil, nil
	}
}
