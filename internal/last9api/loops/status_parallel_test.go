package loops

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestFetchReadiness_ParallelBestEffortAndDeterministicOrder(t *testing.T) {
	t.Run("runs all 3 GETs concurrently and failure does not cancel siblings", func(t *testing.T) {
		var inFlight, peak atomic.Int64
		allStarted := make(chan struct{})
		connFailed := make(chan struct{})
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cur := inFlight.Add(1)
				for {
					p := peak.Load()
					if cur <= p || peak.CompareAndSwap(p, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if cur == 3 {
					close(allStarted)
				}
				select {
				case <-allStarted:
				case <-time.After(time.Second):
					t.Errorf("expected 3 concurrent GETs")
				}
				switch {
				case strings.HasSuffix(req.URL.Path, pathLoopConnectors):
					defer close(connFailed)
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
						Request:    req,
					}, nil
				case strings.HasSuffix(req.URL.Path, pathSlackChannels):
					<-connFailed
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"channels":[{"id":"C1"}]}`)),
						Request:    req,
					}, nil
				default:
					<-connFailed
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"repositories":[{"id":1}]}`)),
						Request:    req,
					}, nil
				}
			}),
		}
		apiClient := last9api.NewClient(client, models.Config{
			APIBaseURL: "https://bench.invalid/api/v4/organizations/acme",
			TokenManager: &auth.TokenManager{
				AccessToken: "tok",
				ExpiresAt:   time.Now().Add(time.Hour),
			},
		})

		r := FetchReadiness(context.Background(), apiClient)
		if peak.Load() != 3 {
			t.Fatalf("peak concurrency = %d, want 3", peak.Load())
		}
		if r.ConnectedConnectors != nil {
			t.Fatalf("connected_connectors = %v, want nil", r.ConnectedConnectors)
		}
		if r.SlackChannelsCount == nil || *r.SlackChannelsCount != 1 {
			t.Fatalf("slack_channels_count = %v, want 1", r.SlackChannelsCount)
		}
		if r.GitHubReposCount == nil || *r.GitHubReposCount != 1 {
			t.Fatalf("github_repos_count = %v, want 1", r.GitHubReposCount)
		}
		if got := strings.Join(r.Unavailable, ","); got != "connected_connectors" {
			t.Fatalf("unavailable = %q, want connected_connectors", got)
		}
	})

	t.Run("unavailable order stays deterministic regardless of completion order", func(t *testing.T) {
		ghFailed := make(chan struct{})
		slackFailed := make(chan struct{})
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, pathGitHubRepos):
					defer close(ghFailed)
				case strings.HasSuffix(req.URL.Path, pathSlackChannels):
					<-ghFailed
					defer close(slackFailed)
				default:
					<-slackFailed
				}
				return &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
					Request:    req,
				}, nil
			}),
		}
		apiClient := last9api.NewClient(client, models.Config{
			APIBaseURL: "https://bench.invalid/api/v4/organizations/acme",
			TokenManager: &auth.TokenManager{
				AccessToken: "tok",
				ExpiresAt:   time.Now().Add(time.Hour),
			},
		})

		r := FetchReadiness(context.Background(), apiClient)
		want := "connected_connectors,slack_channels_count,github_repos_count"
		if got := strings.Join(r.Unavailable, ","); got != want {
			t.Fatalf("unavailable = %q, want %q", got, want)
		}
	})
}
