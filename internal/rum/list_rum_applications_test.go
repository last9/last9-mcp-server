package rum

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestListRUMApplicationsPartialTotalsPreservesVersions(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T22:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/prom_query_instant" {
			_, _ = io.WriteString(w, `[
				{"metric":{"service_name":"storefront","env":"prod","telemetry_sdk_language":"javascript"},"value":[1700000000,"25"]},
				{"metric":{"service_name":"storefront","env":"staging","telemetry_sdk_language":"javascript"},"value":[1700000000,"5"]}
			]`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, `"views"`) {
			http.Error(w, "timeout", http.StatusGatewayTimeout)
			return
		}
		if strings.Contains(body, `"error_views"`) {
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"app": "storefront", "env": "prod", "error_views": 2}}))
			return
		}
		_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
			{"app": "storefront", "env": "prod", "sdk": "1.14.0", "version": "abc123", "n": 10},
		}))
	})

	res, _, err := NewListRUMApplicationsHandler(client, cfg)(context.Background(), nil, ListRUMApplicationsArgs{Env: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Applications []applicationSummary `json:"applications"`
		Count        int                  `json:"count"`
		Warnings     []string             `json:"_warnings"`
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, text)
	}
	if out.Count != 1 || len(out.Applications) != 1 {
		t.Fatalf("count = %d, want 1", out.Count)
	}
	app := out.Applications[0]
	if app.SetupState != "no_spans" || app.ErrorViews != 2 {
		t.Fatalf("unexpected app summary: %+v", app)
	}
	if len(app.SDKVersions) != 1 || app.SDKVersions[0] != "1.14.0" || len(app.AppVersions) != 1 || app.AppVersions[0] != "abc123" {
		t.Fatalf("expected versions preserved despite totals failure, got %+v", app)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "views, sessions, users, last_seen") {
		t.Fatalf("warnings = %v", out.Warnings)
	}
}

func TestListRUMApplicationsReturnsGoErrorOnUpstreamFailure(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	if _, _, err := NewListRUMApplicationsHandler(client, cfg)(context.Background(), nil, ListRUMApplicationsArgs{}); err == nil {
		t.Fatal("expected Go error so system_error telemetry triggers")
	}
}

func TestListRUMApplicationsMobileVersionFallback(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T22:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/prom_query_instant" {
			_, _ = io.WriteString(w, `[
				{"metric":{"service_name":"shop-ios","env":"Release","telemetry_sdk_language":"swift"},"value":[1700000000,"10"]}
			]`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"views"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"app": "shop-ios", "env": "Release", "views": 50, "sessions": 12, "users": 9, "last": 1700000000.0}}))
		case strings.Contains(body, `"error_views"`):
			_, _ = io.WriteString(w, traceResultJSON(t, nil))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"app": "shop-ios", "env": "Release", "sdk": "", "sdk_ver": "1.6.9", "version": "", "svc_ver": "5.0.1", "n": 10},
			}))
		}
	})

	res, _, err := NewListRUMApplicationsHandler(client, cfg)(context.Background(), nil, ListRUMApplicationsArgs{})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Applications []applicationSummary `json:"applications"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Applications) != 1 || out.Applications[0].SDKVersions[0] != "1.6.9" || out.Applications[0].AppVersions[0] != "5.0.1" {
		t.Fatalf("apps = %+v", out.Applications)
	}
}
