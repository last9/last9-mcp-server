package dashboards

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/models"
)

func TestDashboardRegionRoutesPromQLDatasource(t *testing.T) {
	for _, tool := range []string{"validate", "preview"} {
		for _, tc := range []struct {
			name        string
			region      string
			datasources []models.DatasourceInfo
			wantURL     string
			wantErr     string
		}{
			{name: "configured", region: "us-east-1", wantURL: "https://us.example/prom"},
			{name: "cross-region", region: "eu-west-1", datasources: []models.DatasourceInfo{{Name: "eu", Region: "eu-west-1", ReadURL: "https://eu.example/prom", Username: "eu-user", Password: "eu-pass"}}, wantURL: "https://eu.example/prom"},
			{name: "missing", region: "eu-west-1", wantErr: "no datasource found"},
			{name: "ambiguous", region: "eu-west-1", datasources: []models.DatasourceInfo{{Name: "eu-a", Region: "eu-west-1"}, {Name: "eu-b", Region: "eu-west-1"}}, wantErr: "multiple datasources found"},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				var requestBody map[string]any
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					if err := json.Unmarshal(body, &requestBody); err != nil {
						t.Errorf("decode request: %v", err)
					}
					_, _ = io.WriteString(w, `{"status":"success","data":{"result":[]}}`)
				}))
				defer srv.Close()

				cfg := testDashboardConfig(srv.URL)
				cfg.PrometheusReadURL = "https://us.example/prom"
				cfg.PrometheusUsername = "us-user"
				cfg.PrometheusPassword = "us-pass"
				cfg.Datasources = tc.datasources
				dashboard := map[string]any{"name": "Region", "panels": []any{previewTestPanel("p1", "up")}}
				var err error
				if tool == "validate" {
					_, _, err = NewValidateDashboardHandler(srv.Client(), cfg)(context.Background(), nil, ValidateDashboardArgs{DashboardDefinition: dashboard, StartTimeISO: "2026-09-10T08:00:00Z", EndTimeISO: "2026-09-10T09:00:00Z", Region: tc.region})
				} else {
					_, _, err = NewPreviewDashboardHandler(srv.Client(), cfg)(context.Background(), nil, PreviewDashboardArgs{Dashboard: dashboard, StartTimeISO: "2026-09-10T08:00:00Z", EndTimeISO: "2026-09-10T09:00:00Z", Region: tc.region})
				}
				if tc.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("error = %v, want %q", err, tc.wantErr)
					}
					if requestBody != nil {
						t.Fatalf("request made before region rejection: %v", requestBody)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if requestBody["read_url"] != tc.wantURL {
					t.Fatalf("read_url = %v, want %s", requestBody["read_url"], tc.wantURL)
				}
				wantPrefix := "us"
				if tc.region == "eu-west-1" {
					wantPrefix = "eu"
				}
				if requestBody["username"] != wantPrefix+"-user" || requestBody["password"] != wantPrefix+"-pass" {
					t.Fatalf("credentials = %v/%v, want %s credentials", requestBody["username"], requestBody["password"], wantPrefix)
				}
			})
		}
	}
}
