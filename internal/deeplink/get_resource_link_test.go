package deeplink

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetResourceLinkAllTypes(t *testing.T) {
	cfg := models.Config{
		APIHost:   "custom.last9.io",
		OrgSlug:   "acme",
		ClusterID: "cls-1",
	}
	handler := NewGetResourceLinkHandler(cfg)

	cases := []struct {
		name      string
		args      GetResourceLinkArgs
		wantPath  string
		wantQuery map[string]string
	}{
		{
			name: "trace with span and window",
			args: GetResourceLinkArgs{
				ResourceType: "trace",
				TraceID:      "0123456789ABCDEF0123456789ABCDEF",
				SpanID:       "0123456789ABCDEF",
				StartTimeISO: "2026-12-08T08:15:00Z",
				EndTimeISO:   "2026-12-08T08:30:00Z",
			},
			wantPath: "/v2/organizations/acme/traces",
			wantQuery: map[string]string{
				"trace":     "0123456789abcdef0123456789abcdef",
				"span":      "0123456789abcdef",
				"queryMode": "trace",
				"cluster":   "cls-1",
				"from":      "1796717700",
				"to":        "1796718600",
			},
		},
		{
			name: "trace with id fallback",
			args: GetResourceLinkArgs{
				ResourceType: "trace",
				ID:           "0123456789abcdef0123456789abcdef",
			},
			wantPath:  "/v2/organizations/acme/traces",
			wantQuery: map[string]string{"trace": "0123456789abcdef0123456789abcdef", "queryMode": "trace"},
		},
		{
			name: "logs with index and pipeline",
			args: GetResourceLinkArgs{
				ResourceType:    "logs",
				Index:           "prod-logs",
				PipelineJSON:    `[{"type":"filter"}]`,
				LookbackMinutes: 30,
			},
			wantPath:  "/v2/organizations/acme/logs",
			wantQuery: map[string]string{"index": "prod-logs", "cluster": "cls-1"},
		},
		{
			name: "exception",
			args: GetResourceLinkArgs{
				ResourceType: "exception",
				ID:           "exc-123",
				Env:          "prod",
			},
			wantPath:  "/v2/organizations/acme/exceptions",
			wantQuery: map[string]string{"exception_id": "exc-123", "cluster": "cls-1"},
		},
		{
			name: "exceptions",
			args: GetResourceLinkArgs{
				ResourceType: "exceptions",
				Service:      "api",
				Env:          "prod",
			},
			wantPath:  "/v2/organizations/acme/exceptions",
			wantQuery: map[string]string{"cluster": "cls-1"},
		},
		{
			name: "metrics",
			args: GetResourceLinkArgs{
				ResourceType: "metrics",
				Query:        "up{job=\"api\"}",
			},
			wantPath:  "/v2/organizations/acme/metrics",
			wantQuery: map[string]string{"mode": "code", "query": "up{job=\"api\"}"},
		},
		{
			name: "service",
			args: GetResourceLinkArgs{
				ResourceType: "service",
				Service:      "checkout",
				Env:          "prod",
				Params:       map[string]string{"tab": "traces"},
			},
			wantPath:  "/v2/organizations/acme/service-catalog/checkout",
			wantQuery: map[string]string{"activeServicePanelTab": "traces", "live": "true"},
		},
		{
			name:      "database",
			args:      GetResourceLinkArgs{ResourceType: "database", ID: "db-42"},
			wantPath:  "/v2/organizations/acme/databases/db-42",
			wantQuery: map[string]string{"cluster": "cls-1"},
		},
		{
			name:     "databases",
			args:     GetResourceLinkArgs{ResourceType: "databases"},
			wantPath: "/v2/organizations/acme/databases",
		},
		{
			name: "alert_monitor",
			args: GetResourceLinkArgs{
				ResourceType: "alert_monitor",
				ID:           "rule-1",
				Params:       map[string]string{"severity": "breach"},
			},
			wantPath:  "/v2/organizations/acme/alerting/monitor",
			wantQuery: map[string]string{"severity": "breach", "rule_id": "rule-1"},
		},
		{
			name: "alert_rule",
			args: GetResourceLinkArgs{
				ResourceType: "alert_rule",
				ID:           "rule-1",
				Params:       map[string]string{"group_id": "grp-1"},
			},
			wantPath:  "/v2/organizations/acme/alerting/groups",
			wantQuery: map[string]string{"rule": "rule-1", "group_id": "grp-1"},
		},
		{
			name: "alert_group",
			args: GetResourceLinkArgs{
				ResourceType: "alert_group",
				Params:       map[string]string{"group_name": "payments"},
			},
			wantPath:  "/v2/organizations/acme/alerting/groups",
			wantQuery: map[string]string{"alertGroupNames": "payments"},
		},
		{
			name:     "alert_groups",
			args:     GetResourceLinkArgs{ResourceType: "alert_groups"},
			wantPath: "/v2/organizations/acme/alerting/groups",
		},
		{
			name:     "notification_channels",
			args:     GetResourceLinkArgs{ResourceType: "notification_channels"},
			wantPath: "/v2/organizations/acme/alerting/notification-channels",
		},
		{
			name:     "drop_rules",
			args:     GetResourceLinkArgs{ResourceType: "drop_rules"},
			wantPath: "/v2/organizations/acme/control-plane/cls-1/drop",
		},
		{
			name:     "remapping_rules",
			args:     GetResourceLinkArgs{ResourceType: "remapping_rules"},
			wantPath: "/v2/organizations/acme/control-plane/cls-1/remapping",
		},
		{
			name:     "dashboard",
			args:     GetResourceLinkArgs{ResourceType: "dashboard", ID: "dash-1"},
			wantPath: "/v2/organizations/acme/dashboards/dash-1",
		},
		{
			name:     "dashboards",
			args:     GetResourceLinkArgs{ResourceType: "dashboards"},
			wantPath: "/v2/organizations/acme/dashboards",
		},
		{
			name:     "dashboard_snapshot",
			args:     GetResourceLinkArgs{ResourceType: "dashboard_snapshot", ID: "snap-1"},
			wantPath: "/v2/organizations/acme/dashboards/snapshots/snap-1",
		},
		{
			name:     "loop",
			args:     GetResourceLinkArgs{ResourceType: "loop", ID: "loop-1"},
			wantPath: "/v2/organizations/acme/loops/loop-1",
		},
		{
			name:     "loops",
			args:     GetResourceLinkArgs{ResourceType: "loops"},
			wantPath: "/v2/organizations/acme/loops",
		},
		{
			name: "profile",
			args: GetResourceLinkArgs{
				ResourceType: "profile",
				Service:      "worker",
				Env:          "prod",
				Params:       map[string]string{"profile_type": "cpu"},
			},
			wantPath:  "/v2/organizations/acme/profiles",
			wantQuery: map[string]string{"service": "worker", "env": "prod", "profileType": "cpu"},
		},
		{
			name:      "grafana default path",
			args:      GetResourceLinkArgs{ResourceType: "grafana"},
			wantPath:  "/v2/organizations/acme/grafana",
			wantQuery: map[string]string{"url": "/api/gp/dashboards"},
		},
		{
			name:      "grafana explicit path",
			args:      GetResourceLinkArgs{ResourceType: "grafana", Params: map[string]string{"grafana_path": "/d/uid-1"}},
			wantPath:  "/v2/organizations/acme/grafana",
			wantQuery: map[string]string{"url": "/api/gp/d/uid-1"},
		},
		{
			name:     "overview",
			args:     GetResourceLinkArgs{ResourceType: "overview"},
			wantPath: "/v2/organizations/acme/overview",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res == nil || res.IsError {
				t.Fatalf("expected non-error result, got %+v", res)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			var out ResourceLinkResult
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatalf("invalid json response %q: %v", text, err)
			}
			parsed, err := url.Parse(out.URL)
			if err != nil {
				t.Fatalf("invalid URL %q: %v", out.URL, err)
			}
			if parsed.Scheme != "https" || parsed.Host != "custom.last9.io" {
				t.Fatalf("got scheme=%q host=%q, want https://custom.last9.io", parsed.Scheme, parsed.Host)
			}
			if parsed.Path != tc.wantPath {
				t.Fatalf("got path=%q, want %q", parsed.Path, tc.wantPath)
			}
			for k, wantV := range tc.wantQuery {
				if gotV := parsed.Query().Get(k); gotV != wantV {
					t.Errorf("query param %q = %q, want %q", k, gotV, wantV)
				}
			}
			if metaURL, ok := res.Meta["reference_url"].(string); !ok || metaURL != out.URL {
				t.Errorf("_meta.reference_url = %#v, want %q", res.Meta["reference_url"], out.URL)
			}
		})
	}
}

func TestGetResourceLinkValidationErrors(t *testing.T) {
	handler := NewGetResourceLinkHandler(models.Config{OrgSlug: "acme"})

	badCases := []struct {
		name string
		args GetResourceLinkArgs
	}{
		{name: "empty resource type", args: GetResourceLinkArgs{}},
		{name: "unknown resource type", args: GetResourceLinkArgs{ResourceType: "unknown"}},
		{name: "trace missing trace_id", args: GetResourceLinkArgs{ResourceType: "trace"}},
		{name: "trace bad trace_id", args: GetResourceLinkArgs{ResourceType: "trace", TraceID: "not-hex"}},
		{name: "trace span_id as trace_id", args: GetResourceLinkArgs{ResourceType: "trace", TraceID: "0123456789abcdef"}},
		{name: "trace bad span_id", args: GetResourceLinkArgs{ResourceType: "trace", TraceID: "0123456789abcdef0123456789abcdef", SpanID: "short"}},
		{name: "exception missing id", args: GetResourceLinkArgs{ResourceType: "exception"}},
		{name: "database missing id", args: GetResourceLinkArgs{ResourceType: "database"}},
		{name: "alert_rule missing ids", args: GetResourceLinkArgs{ResourceType: "alert_rule"}},
		{name: "alert_group missing name", args: GetResourceLinkArgs{ResourceType: "alert_group"}},
		{name: "dashboard missing id", args: GetResourceLinkArgs{ResourceType: "dashboard"}},
		{name: "snapshot missing id", args: GetResourceLinkArgs{ResourceType: "dashboard_snapshot"}},
		{name: "loop missing id", args: GetResourceLinkArgs{ResourceType: "loop"}},
		{name: "grafana path missing slash", args: GetResourceLinkArgs{ResourceType: "grafana", Params: map[string]string{"grafana_path": "dashboards"}}},
		{name: "unknown params key", args: GetResourceLinkArgs{ResourceType: "logs", Params: map[string]string{"unknown_key": "x"}}},
		{name: "bad pipeline json", args: GetResourceLinkArgs{ResourceType: "logs", PipelineJSON: "{not-array}"}},
		{name: "bad timestamp", args: GetResourceLinkArgs{ResourceType: "logs", StartTimeISO: "not-a-time"}},
		{name: "unsafe service filter", args: GetResourceLinkArgs{ResourceType: "exceptions", Service: `bad"svc`}},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if res == nil || !res.IsError {
				t.Fatalf("expected tool error for %s, got %+v", tc.name, res)
			}
			if len(res.Meta) > 0 {
				t.Errorf("error result should omit _meta, got %+v", res.Meta)
			}
			if len(res.Content) == 0 || !strings.Contains(strings.ToLower(res.Content[0].(*mcp.TextContent).Text), " ") {
				t.Errorf("expected non-empty error text, got %+v", res.Content)
			}
		})
	}
}

// Callers learn which arguments each resource_type reads only from the
// description; the schema keeps short per-field text to fit the token budget.
func TestGetResourceLinkDescriptionNamesEveryArgument(t *testing.T) {
	var names []string
	argsType := reflect.TypeOf(GetResourceLinkArgs{})
	for i := 0; i < argsType.NumField(); i++ {
		name, _, _ := strings.Cut(argsType.Field(i).Tag.Get("json"), ",")
		if name != "params" {
			names = append(names, name)
		}
	}
	for key := range allowedResourceLinkParams {
		names = append(names, "params."+key)
	}

	for _, name := range names {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(prompts.GetResourceLinkDescription) {
			t.Errorf("description does not document argument %q", name)
		}
	}
}

// Each mode's line must name the exact values and params keys that mode
// accepts; shorthand such as "alert_monitor/rule/group" reads as invalid
// resource_type values.
func TestGetResourceLinkDescriptionNamesExactValuesPerMode(t *testing.T) {
	lines := map[string]string{}
	for line := range strings.SplitSeq(prompts.GetResourceLinkDescription, "\n") {
		if mode, _, ok := strings.Cut(line, ":"); ok && strings.HasPrefix(mode, "`") {
			lines[strings.Trim(mode, "`")] = line
		}
	}
	mentions := func(line, word string) bool {
		return regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(word) + `\b`).MatchString(line)
	}

	resourceTypes := []string{
		"trace", "logs", "exception", "exceptions", "metrics", "service", "database", "databases",
		"alert_monitor", "alert_rule", "alert_group", "alert_groups", "notification_channels",
		"drop_rules", "remapping_rules", "dashboard", "dashboards", "dashboard_snapshot", "loop",
		"loops", "profile", "grafana", "overview",
	}
	handler := NewGetResourceLinkHandler(models.Config{OrgSlug: "acme", ClusterID: "c1"})
	for _, resourceType := range resourceTypes {
		res, _, _ := handler(context.Background(), nil, GetResourceLinkArgs{ResourceType: resourceType})
		if res != nil && res.IsError && strings.Contains(res.Content[0].(*mcp.TextContent).Text, "unsupported resource_type") {
			t.Errorf("resource_type %q listed here is not handled", resourceType)
		}
		if !mentions(lines["resource_type"], resourceType) {
			t.Errorf("resource_type line does not name %q: %q", resourceType, lines["resource_type"])
		}
	}
	if mentions(lines["resource_type"], "none") {
		t.Errorf("resource_type line presents none as a value: %q", lines["resource_type"])
	}
	for key := range targetResourceLinkParams {
		if !mentions(lines["target"], "params."+key) {
			t.Errorf("target line does not name params.%s: %q", key, lines["target"])
		}
	}
}
