package loops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const (
	pathLoopConnectors = "/loops/connectors"
	pathSlackChannels  = "/slack/channels"
	pathGitHubRepos    = "/github/installation/repositories"
)

// ProbeEnabled calls GET /loops/loops.
func ProbeEnabled(ctx context.Context, c *last9api.Client) (bool, error) {
	var raw json.RawMessage
	err := c.Do(ctx, "get loops status", last9api.Request{Method: http.MethodGet, Path: pathLoops}, &raw, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes))
	if err == nil {
		return true, nil
	}
	if IsNotEnabled(mapError(err)) {
		return false, &NotEnabledError{}
	}
	return false, mapError(err)
}

// FetchReadiness calls GET /loops/connectors, GET /slack/channels, and
// GET /github/installation/repositories on a best-effort basis.
func FetchReadiness(ctx context.Context, c *last9api.Client) Readiness {
	var r Readiness
	r.ConnectedConnectors = fetchConnectedConnectors(ctx, c)
	r.SlackChannelsCount = fetchSlackChannelsCount(ctx, c)
	r.GitHubReposCount = fetchGitHubReposCount(ctx, c)
	return r
}

func fetchConnectedConnectors(ctx context.Context, c *last9api.Client) []string {
	var payload struct {
		Connectors []struct {
			Slug      string `json:"slug"`
			Connected bool   `json:"connected"`
		} `json:"connectors"`
	}
	if err := c.Do(ctx, "list loop connectors", last9api.Request{Method: http.MethodGet, Path: pathLoopConnectors}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil
	}
	out := make([]string, 0, len(payload.Connectors))
	for _, conn := range payload.Connectors {
		if conn.Connected && conn.Slug != "" {
			out = append(out, conn.Slug)
		}
	}
	sort.Strings(out)
	return out
}

func fetchSlackChannelsCount(ctx context.Context, c *last9api.Client) *int {
	var payload struct {
		Channels []json.RawMessage `json:"channels"`
	}
	err := c.Do(ctx, "list slack channels", last9api.Request{Method: http.MethodGet, Path: pathSlackChannels}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes))
	if err != nil {
		return zeroIfNotFound(err)
	}
	n := len(payload.Channels)
	return &n
}

func fetchGitHubReposCount(ctx context.Context, c *last9api.Client) *int {
	var payload struct {
		Repositories []json.RawMessage `json:"repositories"`
		TotalCount   int               `json:"total_count"`
	}
	err := c.Do(ctx, "list github repositories", last9api.Request{Method: http.MethodGet, Path: pathGitHubRepos}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes))
	if err != nil {
		return zeroIfNotFound(err)
	}
	n := payload.TotalCount
	if n == 0 {
		n = len(payload.Repositories)
	}
	return &n
}

func zeroIfNotFound(err error) *int {
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		zero := 0
		return &zero
	}
	return nil
}
