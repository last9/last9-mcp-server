package logs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
)

func regionTestConfig(baseURL string, datasources []models.DatasourceInfo) models.Config {
	return models.Config{
		APIBaseURL:   baseURL,
		APIHost:      "app.last9.io",
		OrgSlug:      "test-org",
		ClusterID:    "cluster-us",
		Region:       "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)},
		Datasources:  datasources,
	}
}

func TestLogHandlersRejectMissingAndAmbiguousRegionBeforeIO(t *testing.T) {
	cases := []struct {
		name        string
		datasources []models.DatasourceInfo
		wantErr     string
	}{
		{name: "missing", wantErr: "no datasource found"},
		{name: "ambiguous", datasources: []models.DatasourceInfo{{Name: "eu-a", Region: "eu-west-1"}, {Name: "eu-b", Region: "eu-west-1"}}, wantErr: "multiple datasources found"},
	}
	tools := []string{"get_logs", "get_service_logs", "get_log_patterns", "get_emerging_log_patterns"}
	for _, tool := range tools {
		for _, tc := range cases {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				defer srv.Close()

				cfg := regionTestConfig(srv.URL, tc.datasources)
				var err error
				switch tool {
				case "get_logs":
					_, _, err = NewGetLogsHandler(srv.Client(), cfg)(context.Background(), nil, GetLogsArgs{
						LogjsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"SeverityText", "ERROR"}}}},
						Region:       "eu-west-1",
					})
				case "get_service_logs":
					_, _, err = NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), nil, GetServiceLogsArgs{
						ServiceName: "api",
						Region:      "eu-west-1",
					})
				case "get_log_patterns":
					_, _, err = NewGetLogPatternsHandler(srv.Client(), cfg)(context.Background(), nil, GetLogPatternsArgs{
						LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "api", Region: "eu-west-1"},
					})
				case "get_emerging_log_patterns":
					_, _, err = NewGetEmergingLogPatternsHandler(srv.Client(), cfg)(context.Background(), nil, GetEmergingLogPatternsArgs{
						LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "api", Region: "eu-west-1"},
					})
				}
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if got := requests.Load(); got != 0 {
					t.Fatalf("upstream requests = %d, want 0", got)
				}
			})
		}
	}
}

func TestGetLogsCrossRegionUsesTargetClusterLink(t *testing.T) {
	var seenRegion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRegion = r.URL.Query().Get("region")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"resultType":"streams","result":[]}}`))
	}))
	defer srv.Close()

	cfg := regionTestConfig(srv.URL, []models.DatasourceInfo{{
		Name:      "eu-ds",
		Region:    "eu-west-1",
		ClusterID: "cluster-eu",
	}})
	res, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), nil, GetLogsArgs{
		LogjsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"SeverityText", "ERROR"}}}},
		Region:       " eu-west-1 ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenRegion != "eu-west-1" {
		t.Fatalf("query region = %q, want eu-west-1", seenRegion)
	}
	link, _ := res.Meta["reference_url"].(string)
	if !strings.Contains(link, "cluster-eu") {
		t.Fatalf("reference_url = %q, want target cluster-eu", link)
	}
}
