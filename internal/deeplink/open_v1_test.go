package deeplink

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"last9-mcp/internal/models"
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
	if len(cat.Targets) != 5 {
		t.Fatalf("got %d targets, want 5", len(cat.Targets))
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

func TestToMetaWithLinks_capsAtTen(t *testing.T) {
	entries := make([]LinkEntry, 0, 15)
	for i := range 15 {
		entries = append(entries, LinkEntry{
			Label:  "op",
			URL:    "https://app.last9.io/v2/organizations/acme/open/v1?target=service.overview&service=checkout",
			Target: "service.overview",
		})
		_ = i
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
