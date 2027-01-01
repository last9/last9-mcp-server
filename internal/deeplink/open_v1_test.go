package deeplink

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed v1/fixtures.json
var fixturesV1JSON []byte

type fixtureV1File struct {
	Version string          `json:"version"`
	Cases   []fixtureV1Case `json:"cases"`
}

type fixtureV1Case struct {
	Name         string              `json:"name"`
	Version      string              `json:"version"`
	Target       string              `json:"target"`
	Params       map[string][]string `json:"params"`
	ExpectValid  bool                `json:"expect_valid"`
	ExpectReason string              `json:"expect_reason,omitempty"`
}

func TestLoadCatalogV1_validSyntheticExamples(t *testing.T) {
	cat, err := LoadCatalogV1()
	if err != nil {
		t.Fatalf("LoadCatalogV1() error = %v", err)
	}
	if cat.Version != OpenV1Version {
		t.Fatalf("got version %q, want %q", cat.Version, OpenV1Version)
	}
	if len(cat.Targets) != 15 {
		t.Fatalf("got %d targets, want 15", len(cat.Targets))
	}
}

func TestBuildOpenV1Link_fixtures(t *testing.T) {
	var file fixtureV1File
	if err := json.Unmarshal(fixturesV1JSON, &file); err != nil {
		t.Fatalf("unmarshal fixtures: %v", err)
	}
	builder := NewBuilder("acme", "")
	for _, tc := range file.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			if tc.Version != OpenV1Version {
				t.Skipf("reader-only case: the encoder only emits %s links, so version %q never reaches it", OpenV1Version, tc.Version)
			}
			params := map[string]string{}
			var series []string
			for k, vals := range tc.Params {
				if k == "series" {
					series = vals
					continue
				}
				if len(vals) > 0 {
					params[k] = vals[0]
				}
			}
			got, err := builder.BuildOpenV1Link(OpenV1Request{
				Target: tc.Target,
				Params: params,
				Series: series,
			})
			if tc.ExpectValid {
				if err != nil {
					t.Fatalf("expected valid, got error: %v", err)
				}
				if !strings.HasPrefix(got, "https://app.last9.io/v2/organizations/acme/open/v1?") {
					t.Fatalf("unexpected URL prefix: %s", got)
				}
				if strings.Contains(got, "live=true") {
					t.Fatalf("URL must not contain live=true: %s", got)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error (%s), got URL: %s", tc.ExpectReason, got)
			}
			if gotReason := ValidationReasonOf(err); gotReason != tc.ExpectReason {
				t.Fatalf("got reason %q, want %q (err=%v)", gotReason, tc.ExpectReason, err)
			}
		})
	}
}

func TestBuildOpenV1Link_specialCharsAndDisambiguation(t *testing.T) {
	builder := NewBuilderWithHost("alpha.last9.io", "acme", "c1")
	opA, err := builder.BuildOpenV1Link(OpenV1Request{
		Target: "operation.detail",
		Params: map[string]string{
			"service":         "checkout",
			"operation":       "GET /api/v1/users/{id}/orders + items",
			"operation_type":  "database",
			"operation_name":  "SELECT",
			"operation_value": "postgresql",
			"net_peer_name":   "orders-db.internal",
			"env":             "prod",
		},
		FromMs: 1797244800_000,
		ToMs:   1798454400_000,
	})
	if err != nil {
		t.Fatalf("BuildOpenV1Link() error = %v", err)
	}
	parsed, err := url.Parse(opA)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	q := parsed.Query()
	if q.Get("operation") != "GET /api/v1/users/{id}/orders + items" {
		t.Fatalf("operation round-trip mismatch: %q", q.Get("operation"))
	}
	if q.Get("cluster") != "c1" {
		t.Fatalf("expected cluster c1, got %q", q.Get("cluster"))
	}
	if q.Get("from") != "1797244800" || q.Get("to") != "1798454400" {
		t.Fatalf("unexpected time window: from=%q to=%q", q.Get("from"), q.Get("to"))
	}
	if q.Get("live") != "" {
		t.Fatalf("unexpected live param: %q", q.Get("live"))
	}
}

func TestGetResourceLink_targetModeAndLegacyMode(t *testing.T) {
	handler := NewGetResourceLinkHandler(models.Config{
		OrgSlug:   "acme",
		ClusterID: "c1",
	})
	res, _, err := handler(context.Background(), nil, GetResourceLinkArgs{
		Target:  "service.chart",
		Service: "checkout",
		Env:     "prod",
		Params: map[string]string{
			"chart":  "response_time",
			"signal": "response_time_p95",
		},
		StartTimeISO: "2026-12-20T00:00:00Z",
		EndTimeISO:   "2026-12-21T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("handler error = %v", err)
	}
	refURL, _ := res.Meta["reference_url"].(string)
	if !strings.Contains(refURL, "/v2/organizations/acme/open/v1?") || !strings.Contains(refURL, "target=service.chart") {
		t.Fatalf("unexpected target reference_url: %q", refURL)
	}
}

func TestBuildOpenV1Link_rejectsAbsoluteURLParamValues(t *testing.T) {
	builder := NewBuilderWithHost("alpha.last9.io", "acme", "c1")
	for _, tc := range []struct{ key, value string }{
		{"operation", "https://example.invalid/mcp-qa"},
		{"operation", "  HTTP://example.invalid"},
		{"operation_name", "//example.invalid/path"},
		{"operation_name", "ftp://example.invalid"},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			params := map[string]string{"service": "checkout", "operation": "GET /orders"}
			params[tc.key] = tc.value
			link, err := builder.BuildOpenV1Link(OpenV1Request{
				Target: "operation.detail",
				Params: params,
				FromMs: 1797244800_000,
				ToMs:   1798454400_000,
			})
			if err == nil {
				t.Fatalf("BuildOpenV1Link() = %q, want invalid_value error", link)
			}
			if got := ValidationReasonOf(err); got != "invalid_value" {
				t.Fatalf("reason = %q, want invalid_value (err %v)", got, err)
			}
		})
	}
}

func TestBuildOpenV1Link_rejectsURLSeriesAndLiveParam(t *testing.T) {
	builder := NewBuilderWithHost("alpha.last9.io", "acme", "c1")
	for _, tc := range []struct {
		name   string
		params map[string]string
		series []string
		reason string
	}{
		{"https series", nil, []string{"https://example.invalid/x"}, "invalid_value"},
		{"scheme-relative series", nil, []string{"//example.invalid"}, "invalid_value"},
		{"live param", map[string]string{"live": "true"}, nil, "unknown_param"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]string{"service": "checkout", "chart": "response_time"}
			for k, v := range tc.params {
				params[k] = v
			}
			link, err := builder.BuildOpenV1Link(OpenV1Request{
				Target: "service.chart",
				Params: params,
				Series: tc.series,
			})
			if err == nil {
				t.Fatalf("BuildOpenV1Link() = %q, want %s error", link, tc.reason)
			}
			if got := ValidationReasonOf(err); got != tc.reason {
				t.Fatalf("reason = %q, want %s (err %v)", got, tc.reason, err)
			}
		})
	}
}

func TestToMetaWithLinks_capsAtTen(t *testing.T) {
	entries := make([]LinkEntry, 0, 15)
	for i := range 15 {
		entries = append(entries, LinkEntry{
			Label:  "op",
			URL:    fmt.Sprintf("https://app.last9.io/v2/organizations/acme/open/v1?target=operation.detail&operation=op%d", i),
			Target: "operation.detail",
		})
	}
	meta := ToMetaWithLinks("https://app.last9.io/primary", entries)
	links, ok := meta["links"].([]map[string]string)
	if !ok {
		t.Fatalf("expected []map[string]string in meta[links]")
	}
	if len(links) != MaxAttachedLinks {
		t.Fatalf("got %d links, want %d", len(links), MaxAttachedLinks)
	}
}

// An operation that ranks in both the response-time and error-rate lists must
// be linked once, and duplicates or blanks must not use up the cap.
func TestToMetaWithLinks_dropsDuplicateAndBlankURLsBeforeCap(t *testing.T) {
	linkURL := func(i int) string {
		return fmt.Sprintf("https://app.last9.io/v2/organizations/acme/open/v1?target=operation.detail&operation=op%d", i)
	}
	entries := []LinkEntry{
		{Label: "op0", URL: linkURL(0)},
		{Label: "op0 again", URL: linkURL(0)},
		{Label: "blank", URL: "  "},
	}
	for i := 1; i <= MaxAttachedLinks; i++ {
		entries = append(entries, LinkEntry{Label: fmt.Sprintf("op%d", i), URL: linkURL(i)})
	}
	meta := ToMetaWithLinks("https://app.last9.io/primary", entries)
	links, _ := meta["links"].([]map[string]string)
	if len(links) != MaxAttachedLinks {
		t.Fatalf("got %d links, want %d", len(links), MaxAttachedLinks)
	}
	for i, link := range links {
		if link["url"] != linkURL(i) {
			t.Fatalf("links[%d].url = %q, want %q", i, link["url"], linkURL(i))
		}
	}
}

// Each mode accepts only the params keys it reads, so a key meant for the
// other mode is refused instead of silently dropped from the URL.
func TestGetResourceLink_paramsKeysScopedToMode(t *testing.T) {
	handler := NewGetResourceLinkHandler(models.Config{OrgSlug: "acme", ClusterID: "c1"})
	for _, tc := range []struct {
		name string
		args GetResourceLinkArgs
		key  string
	}{
		{"legacy service rejects v1 operation", GetResourceLinkArgs{ResourceType: "service", Service: "checkout", Params: map[string]string{"operation": "GET /orders"}}, "operation"},
		{"legacy profile rejects v1 chart", GetResourceLinkArgs{ResourceType: "profile", Params: map[string]string{"chart": "response_time"}}, "chart"},
		{"target rejects legacy tab", GetResourceLinkArgs{Target: "service.overview", Service: "checkout", Params: map[string]string{"tab": "operations"}}, "tab"},
		{"target rejects legacy severity", GetResourceLinkArgs{Target: "service.overview", Service: "checkout", Params: map[string]string{"severity": "breach"}}, "severity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected transport error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("handler() meta = %v, want unsupported params key error", res.Meta)
			}
			want := fmt.Sprintf("unsupported params key %q", tc.key)
			if got := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(got, want) {
				t.Fatalf("error text = %q, want %q", got, want)
			}
		})
	}
	// A top-level argument passed in params gets a pointer to the right place.
	for _, args := range []GetResourceLinkArgs{
		{Target: "service.overview", Service: "checkout", Params: map[string]string{"env": "prod"}},
		{ResourceType: "service", Service: "checkout", Params: map[string]string{"env": "prod"}},
	} {
		res, _, err := handler(context.Background(), nil, args)
		if err != nil || !res.IsError {
			t.Fatalf("handler(%+v) = %+v, %v; want unsupported params key error", args, res, err)
		}
		want := `unsupported params key "env"; pass env as a top-level argument`
		if got := res.Content[0].(*mcp.TextContent).Text; got != want {
			t.Fatalf("error text = %q, want %q", got, want)
		}
	}
	// cluster is read by both modes.
	for _, args := range []GetResourceLinkArgs{
		{ResourceType: "profile", Params: map[string]string{"cluster": "c1"}},
		{Target: "service.overview", Service: "checkout", Params: map[string]string{"cluster": "c1"}},
	} {
		res, _, err := handler(context.Background(), nil, args)
		if err != nil || res.IsError {
			t.Fatalf("handler(%+v) = %+v, %v; want a link", args, res, err)
		}
	}
}

func TestGetResourceLink_phase4Targets(t *testing.T) {
	handler := NewGetResourceLinkHandler(models.Config{OrgSlug: "acme", ClusterID: "c1"})
	cases := []struct {
		name       string
		args       GetResourceLinkArgs
		wantTarget string
		wantParams map[string]string
	}{
		{
			name: "exceptions_chart",
			args: GetResourceLinkArgs{
				Target:  "exceptions.chart",
				Service: "checkout",
				Env:     "prod",
				Params: map[string]string{
					"operation":      "GET /orders",
					"operation_type": "SPAN_KIND_SERVER",
					"exception_type": "TypeError",
					"chart":          "exception_count",
					"signal":         "exception_count_operation",
				},
			},
			wantTarget: "exceptions.chart",
			wantParams: map[string]string{"exception_type": "TypeError", "signal": "exception_count_operation"},
		},
		{
			name: "database_chart",
			args: GetResourceLinkArgs{
				Target: "database.chart",
				Params: map[string]string{
					"db_system": "dynamodb",
					"host":      "orders-prod",
					"source":    "cloudwatch",
					"chart":     "read_throttles",
					"signal":    "read_throttles",
				},
			},
			wantTarget: "database.chart",
			wantParams: map[string]string{"db_system": "dynamodb", "host": "orders-prod", "source": "cloudwatch"},
		},
		{
			name: "synthetic_chart",
			args: GetResourceLinkArgs{
				Target: "synthetic.chart",
				Params: map[string]string{"check_id": "check-123", "chart": "uptime", "signal": "uptime"},
			},
			wantTarget: "synthetic.chart",
			wantParams: map[string]string{"check_id": "check-123", "chart": "uptime"},
		},
		{
			name: "llm_chart",
			args: GetResourceLinkArgs{
				Target: "llm.chart",
				Env:    "prod",
				Params: map[string]string{"chart": "templates", "signal": "llm-daily-spend"},
			},
			wantTarget: "llm.chart",
			wantParams: map[string]string{"env": "prod", "signal": "llm-daily-spend"},
		},
		{
			name: "coding_agents_chart",
			args: GetResourceLinkArgs{
				Target: "coding_agents.chart",
				Params: map[string]string{"agent": "claude-code", "chart": "templates", "signal": "claude-daily-spend"},
			},
			wantTarget: "coding_agents.chart",
			wantParams: map[string]string{"agent": "claude-code", "signal": "claude-daily-spend"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("handler error = %v", err)
			}
			refURL, _ := res.Meta["reference_url"].(string)
			parsed, err := url.Parse(refURL)
			if err != nil {
				t.Fatalf("parse URL %q: %v", refURL, err)
			}
			q := parsed.Query()
			if q.Get("target") != tc.wantTarget {
				t.Fatalf("got target %q, want %q (url=%s)", q.Get("target"), tc.wantTarget, refURL)
			}
			for key, want := range tc.wantParams {
				if got := q.Get(key); got != want {
					t.Fatalf("param %s=%q, want %q (url=%s)", key, got, want, refURL)
				}
			}
		})
	}
}
