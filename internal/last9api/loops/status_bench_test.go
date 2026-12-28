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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func BenchmarkFetchReadiness(b *testing.B) {
	var inFlight, peak atomic.Int64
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

			t := time.NewTimer(50 * time.Millisecond)
			defer t.Stop()
			select {
			case <-t.C:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
			var body string
			switch {
			case strings.HasSuffix(req.URL.Path, pathLoopConnectors):
				body = `{"connectors":[{"slug":"slack","connected":true},{"slug":"last9","connected":true}]}`
			case strings.HasSuffix(req.URL.Path, pathSlackChannels):
				body = `{"channels":[{"id":"C1"},{"id":"C2"}]}`
			case strings.HasSuffix(req.URL.Path, pathGitHubRepos):
				body = `{"repositories":[{"id":1}],"total_count":3}`
			default:
				body = `{}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}, nil
		}),
	}
	apiClient := last9api.NewClient(client, models.Config{
		APIBaseURL: "https://bench.invalid/api/v4/organizations/acme",
		TokenManager: &auth.TokenManager{
			AccessToken: "bench-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	})

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := FetchReadiness(context.Background(), apiClient)
		if len(r.Unavailable) != 0 || len(r.ConnectedConnectors) != 2 || r.SlackChannelsCount == nil || *r.SlackChannelsCount != 2 || r.GitHubReposCount == nil || *r.GitHubReposCount != 3 {
			b.Fatalf("unexpected readiness: %+v", r)
		}
	}
	b.ReportMetric(float64(peak.Load()), "peak_concurrency")
}
