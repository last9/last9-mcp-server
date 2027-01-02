package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestFetchReadinessIncludesCappedSamples(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, orgPrefix) {
		case "/loops/connectors":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"connectors": []map[string]any{
					{"slug": "slack", "connected": true},
					{"slug": "github", "connected": true},
				},
			})
		case "/slack/channels":
			channels := make([]map[string]any, 0, 12)
			for i := 12; i >= 1; i-- {
				channels = append(channels, map[string]any{"name": fmt.Sprintf("ch-%02d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"channels": channels})
		case "/github/installation/repositories":
			repos := make([]map[string]any, 0, 12)
			for i := 12; i >= 1; i-- {
				repos = append(repos, map[string]any{"full_name": fmt.Sprintf("last9/repo-%02d", i)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"repositories": repos, "total_count": 12})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})

	r := FetchReadiness(context.Background(), client)
	if len(r.Unavailable) != 0 {
		t.Fatalf("unexpected unavailable fields: %v", r.Unavailable)
	}
	if len(r.SampleSlackChannels) != maxReadinessSamples || r.SampleSlackChannels[0] != "#ch-01" {
		t.Fatalf("unexpected sample slack channels: %v", r.SampleSlackChannels)
	}
	if len(r.SampleGitHubRepos) != maxReadinessSamples || r.SampleGitHubRepos[0] != "last9/repo-01" {
		t.Fatalf("unexpected sample github repos: %v", r.SampleGitHubRepos)
	}
}
