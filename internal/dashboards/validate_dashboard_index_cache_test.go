package dashboards

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const cacheTestIndexUUID = "11111111-2222-3333-4444-555555555555"

// indexListServer answers the first physical-index lookup with first, then with
// a list containing cacheTestIndexUUID; log queries always return one row.
func indexListServer(t *testing.T, first http.HandlerFunc) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var lookups, queries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/logs_settings/physical_indexes":
			if lookups.Add(1) == 1 && first != nil {
				first(w, r)
				return
			}
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + cacheTestIndexUUID + `","name":"app_logs"}]}`))
		case r.Method == http.MethodPost:
			queries.Add(1)
			_, _ = w.Write([]byte(`{"data":{"result":[{"metric":{},"values":[[1,"2"]]}]}}`))
		default:
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &lookups, &queries
}

func TestLogIndexCache_CachesOnlyStableOutcomes(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "upstream", code) }
	}
	body := func(raw string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(raw)) }
	}
	cases := []struct {
		name       string
		first      http.HandlerFunc
		wantCached bool
	}{
		{"http 500", status(http.StatusInternalServerError), false},
		{"http 429", status(http.StatusTooManyRequests), false},
		{"http 403", status(http.StatusForbidden), false},
		{"malformed body", body(`{"properties":`), false},
		{"index absent from list", body(`{"properties":[{"id":"99999999-2222-3333-4444-555555555555","name":"other"}]}`), true},
		{"region without index settings", status(http.StatusNotFound), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, lookups, _ := indexListServer(t, tc.first)
			cache := newLogIndexCache()
			exec := &validateExecutor{client: srv.Client(), cfg: testDashboardConfig(srv.URL)}
			index := "physical_index:" + cacheTestIndexUUID

			_, firstErr := cache.resolve(context.Background(), exec, index)
			if firstErr == nil {
				t.Fatal("first resolve succeeded, want an error")
			}
			resolved, err := cache.resolve(context.Background(), exec, index)
			if tc.wantCached {
				if err == nil || err.Error() != firstErr.Error() || lookups.Load() != 1 {
					t.Fatalf("want cached error %q with 1 lookup, got err=%v lookups=%d", firstErr, err, lookups.Load())
				}
				return
			}
			if err != nil || resolved.QueryParam != "physical_index:app_logs" || lookups.Load() != 2 {
				t.Fatalf("want retry to resolve with 2 lookups, got resolved=%+v err=%v lookups=%d", resolved, err, lookups.Load())
			}
		})
	}

	t.Run("canceled lookup", func(t *testing.T) {
		srv, lookups, _ := indexListServer(t, nil)
		cache := newLogIndexCache()
		exec := &validateExecutor{client: srv.Client(), cfg: testDashboardConfig(srv.URL)}
		index := "physical_index:" + cacheTestIndexUUID

		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := cache.resolve(canceled, exec, index); err == nil {
			t.Fatal("canceled resolve succeeded, want an error")
		}
		resolved, err := cache.resolve(context.Background(), exec, index)
		if err != nil || resolved.QueryParam != "physical_index:app_logs" || lookups.Load() != 1 {
			t.Fatalf("want fresh lookup after cancellation, got resolved=%+v err=%v lookups=%d", resolved, err, lookups.Load())
		}
	})
}

// One rate-limited lookup must fail only the target that made it, not every
// target sharing the index.
func TestValidateDashboard_IndexLookupRateLimitFailsOneTarget(t *testing.T) {
	srv, _, queries := indexListServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "brief rate limit", http.StatusTooManyRequests)
	})
	handler := NewValidateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ValidateDashboardArgs{
		DashboardDefinition: benchLogUUIDDashboard(10, cacheTestIndexUUID),
		StartTimeISO:        "2026-09-10T08:00:00Z",
		EndTimeISO:          "2026-09-10T09:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatal(err)
	}
	withData := 0
	for _, raw := range report["panels"].([]any) {
		if raw.(map[string]any)["targets"].([]any)[0].(map[string]any)["status"] == "valid_with_data" {
			withData++
		}
	}
	if withData != 9 || queries.Load() != 9 {
		t.Fatalf("valid_with_data=%d queries=%d want 9 each: %s", withData, queries.Load(), res.Content[0].(*mcp.TextContent).Text)
	}
}
