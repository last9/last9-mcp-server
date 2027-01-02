package rum

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apitraces "last9-mcp/internal/last9api/traces"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func rumTestConfig(t *testing.T, handler http.HandlerFunc) (*http.Client, models.Config) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.Client(), models.Config{
		APIBaseURL:        srv.URL,
		PrometheusReadURL: srv.URL,
		Region:            "ap-south-1",
		OrgSlug:           "demo-org",
		ClusterID:         "cluster-1",
		TokenManager:      &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
}

func readTracePipeline(t *testing.T, r *http.Request) []map[string]any {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var payload struct {
		Pipeline []map[string]any `json:"pipeline"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal pipeline: %v", err)
	}
	return payload.Pipeline
}

func traceResultJSON(t *testing.T, metrics []map[string]any) string {
	t.Helper()
	type row struct {
		Metric map[string]any `json:"metric"`
	}
	rows := make([]row, len(metrics))
	for i, m := range metrics {
		rows[i] = row{Metric: m}
	}
	raw, err := json.Marshal(map[string]any{"data": map[string]any{"result": rows}})
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	return string(raw)
}

// selectResultJSON mirrors the endpoint's select-stage shape: each selected
// span is a plain object, not wrapped in "metric" like aggregate rows.
func selectResultJSON(t *testing.T, spans []map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"data": map[string]any{"result": spans}})
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	return string(raw)
}

func TestResolveWindow(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2026-05-01T12:00:00Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	w, err := resolveWindow(windowArgs{startISO: "2026-05-01T10:00:00Z", defaultLookback: 60})
	if err != nil {
		t.Fatalf("start only: %v", err)
	}
	if !w.start.Equal(fixedNow.Add(-2*time.Hour)) || !w.end.Equal(fixedNow) {
		t.Fatalf("start only = (%v, %v), want (-2h, now)", w.start, w.end)
	}

	if _, err := resolveWindow(windowArgs{startISO: "2026-05-01T10:00:00Z", endISO: "2026-05-01T10:00:00Z", defaultLookback: 60}); err == nil {
		t.Fatal("expected error for zero-width window")
	}
	if _, err := resolveWindow(windowArgs{lookbackMinutes: 8 * 24 * 60, defaultLookback: 60}); err == nil || !strings.Contains(err.Error(), "7 days") {
		t.Fatalf("expected 7-day cap error, got %v", err)
	}
}

func TestTemplateRouteAndHelpers(t *testing.T) {
	cases := []struct{ in, want string }{
		{"/orgs/acme/users/42", "/orgs/:id/users/:id"},
		{"/orders/12345?tab=items", "/orders/:id?tab=items"},
		{"/items/550e8400-e29b-41d4-a716-446655440000#details", "/items/:id#details"},
		{"/sessions/0123456789abcdef0123456789abcdef/spans", "/sessions/:id/spans"},
	}
	for _, tc := range cases {
		if got := templateRoute(tc.in); got != tc.want {
			t.Errorf("templateRoute(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if _, ok := num(map[string]any{"x": "NaN"}, "x"); ok {
		t.Fatal("expected NaN string to be non-finite")
	}
	if got := changePct(120, 100); got == nil || *got != 20 {
		t.Fatalf("changePct(120, 100) = %v, want 20", got)
	}
	if got := changePct(120, 0); got != nil {
		t.Fatalf("changePct(120, 0) = %v, want nil", got)
	}
	if got := regexp.MustCompile(sampleValue).MatchString("1.2e-05"); !got {
		t.Fatal("expected sampleValue regex to accept scientific-notation CLS")
	}
}

func TestSelectedRowsUnwrapsMetricAndPlainRows(t *testing.T) {
	var rows []apitraces.QueryRangeRow
	payload := `[{"metric":{"name":"View","trace":"tr-df"},"values":[]},{"name":"Click","trace":"tr-raw"}]`
	if err := json.Unmarshal([]byte(payload), &rows); err != nil {
		t.Fatal(err)
	}
	got, err := selectedRows(rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0]["trace"] != "tr-df" || got[1]["trace"] != "tr-raw" {
		t.Fatalf("selectedRows = %#v", got)
	}
}
