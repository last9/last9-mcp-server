package traces

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

func TestTraceHandlersRejectMissingAndAmbiguousRegionBeforeIO(t *testing.T) {
	cases := []struct {
		name        string
		datasources []models.DatasourceInfo
		wantErr     string
	}{
		{name: "missing", wantErr: "no datasource found"},
		{name: "ambiguous", datasources: []models.DatasourceInfo{{Name: "eu-a", Region: "eu-west-1"}, {Name: "eu-b", Region: "eu-west-1"}}, wantErr: "multiple datasources found"},
	}
	tools := []string{"get_traces", "get_service_traces", "get_trace_waterfall", "get_trace_attribute_deviations"}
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
				case "get_traces":
					_, _, err = NewGetTracesHandler(srv.Client(), cfg)(context.Background(), nil, GetTracesArgs{
						TracejsonQuery: []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []string{"ServiceName", "api"}}}},
						Region:         "eu-west-1",
					})
				case "get_service_traces":
					_, _, err = GetServiceTracesHandler(srv.Client(), cfg)(context.Background(), nil, GetServiceTracesArgs{
						ServiceName: "api",
						Region:      "eu-west-1",
					})
				case "get_trace_waterfall":
					_, _, err = NewGetTraceWaterfallHandler(srv.Client(), cfg)(context.Background(), nil, GetTraceWaterfallArgs{
						TraceID: "0123456789abcdef0123456789abcdef",
						Region:  "eu-west-1",
					})
				case "get_trace_attribute_deviations":
					_, _, err = NewGetTraceAttributeDeviationsHandler(srv.Client(), cfg)(context.Background(), nil, GetTraceAttributeDeviationsArgs{
						ServiceName:    "api",
						Environment:    "prod",
						ComparisonMode: "errors",
						Region:         "eu-west-1",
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

func TestGetServiceTracesCrossRegionUsesTargetClusterLink(t *testing.T) {
	var seenRegion string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRegion = r.URL.Query().Get("region")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"result":[{"TraceId":"0123456789abcdef0123456789abcdef","SpanId":"0123456789abcdef","SpanName":"GET /ok","ServiceName":"api","Duration":1000,"StatusCode":"STATUS_CODE_OK","Timestamp":"2026-12-20T00:00:00Z"}]}}`))
	}))
	defer srv.Close()

	cfg := regionTestConfig(srv.URL, []models.DatasourceInfo{{
		Name:      "eu-ds",
		Region:    "eu-west-1",
		ClusterID: "cluster-eu",
	}})
	res, _, err := GetServiceTracesHandler(srv.Client(), cfg)(context.Background(), nil, GetServiceTracesArgs{
		ServiceName: "api",
		Region:      " eu-west-1 ",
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
	var payload struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) > 0 && !strings.Contains(payload.Data[0].URL, "cluster-eu") {
		t.Fatalf("span url = %q, want target cluster-eu", payload.Data[0].URL)
	}
}
