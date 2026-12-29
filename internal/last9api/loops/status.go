package loops

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"sync"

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

// FetchReadiness calls GET /loops/connectors, GET /slack/channels and
// GET /github/installation/repositories on a best-effort basis: a failed
// lookup is logged and named in Readiness.Unavailable, never fatal.
func FetchReadiness(ctx context.Context, c *last9api.Client) Readiness {
	var (
		connectors    []string
		connErr       error
		slackCount    *int
		slackSamples  []string
		slackErr      error
		githubCount   *int
		githubSamples []string
		githubErr     error
		wg            sync.WaitGroup
	)
	wg.Go(func() {
		connectors, connErr = fetchConnectedConnectors(ctx, c)
	})
	wg.Go(func() {
		slackCount, slackSamples, slackErr = fetchSlackChannelsInfo(ctx, c)
	})
	wg.Go(func() {
		githubCount, githubSamples, githubErr = fetchGitHubReposInfo(ctx, c)
	})
	wg.Wait()

	var r Readiness
	unavailable := func(field string, err error) {
		slog.WarnContext(ctx, "loops readiness lookup failed", "field", field, "error", err)
		r.Unavailable = append(r.Unavailable, field)
	}
	if connErr != nil {
		unavailable("connected_connectors", connErr)
	} else {
		r.ConnectedConnectors = connectors
	}
	if slackErr != nil {
		unavailable("slack_channels_count", slackErr)
	} else {
		r.SlackChannelsCount = slackCount
		r.SampleSlackChannels = slackSamples
	}
	if githubErr != nil {
		unavailable("github_repos_count", githubErr)
	} else {
		r.GitHubReposCount = githubCount
		r.SampleGitHubRepos = githubSamples
	}
	return r
}

const maxReadinessSamples = 10

func fetchConnectedConnectors(ctx context.Context, c *last9api.Client) ([]string, error) {
	var payload struct {
		Connectors []struct {
			Slug      string `json:"slug"`
			Connected bool   `json:"connected"`
		} `json:"connectors"`
	}
	if err := c.Do(ctx, "list loop connectors", last9api.Request{Method: http.MethodGet, Path: pathLoopConnectors}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(payload.Connectors))
	for _, conn := range payload.Connectors {
		if conn.Connected && conn.Slug != "" {
			out = append(out, conn.Slug)
		}
	}
	sort.Strings(out)
	return out, nil
}

func fetchSlackChannelsInfo(ctx context.Context, c *last9api.Client) (*int, []string, error) {
	var payload struct {
		Channels []struct {
			Name string `json:"name"`
		} `json:"channels"`
	}
	err := c.Do(ctx, "list slack channels", last9api.Request{Method: http.MethodGet, Path: pathSlackChannels}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes))
	if err != nil {
		n, zerr := zeroIfNotFound(err)
		return n, nil, zerr
	}
	n := len(payload.Channels)
	names := make([]string, 0, min(n, maxReadinessSamples))
	for _, ch := range payload.Channels {
		if ch.Name != "" {
			names = append(names, "#"+ch.Name)
		}
	}
	sort.Strings(names)
	if len(names) > maxReadinessSamples {
		names = names[:maxReadinessSamples]
	}
	return &n, names, nil
}

func fetchGitHubReposInfo(ctx context.Context, c *last9api.Client) (*int, []string, error) {
	var payload struct {
		Repositories []struct {
			FullName string `json:"full_name"`
			Name     string `json:"name"`
		} `json:"repositories"`
		TotalCount int `json:"total_count"`
	}
	err := c.Do(ctx, "list github repositories", last9api.Request{Method: http.MethodGet, Path: pathGitHubRepos}, &payload, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes))
	if err != nil {
		n, zerr := zeroIfNotFound(err)
		return n, nil, zerr
	}
	n := payload.TotalCount
	if n == 0 {
		n = len(payload.Repositories)
	}
	names := make([]string, 0, min(len(payload.Repositories), maxReadinessSamples))
	for _, repo := range payload.Repositories {
		if repo.FullName != "" {
			names = append(names, repo.FullName)
		} else if repo.Name != "" {
			names = append(names, repo.Name)
		}
	}
	sort.Strings(names)
	if len(names) > maxReadinessSamples {
		names = names[:maxReadinessSamples]
	}
	return &n, names, nil
}

// zeroIfNotFound treats a 404 as "no integration installed" (count 0) and
// returns every other error.
func zeroIfNotFound(err error) (*int, error) {
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		zero := 0
		return &zero, nil
	}
	return nil, err
}
