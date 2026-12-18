package rum

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestListApplicationsSortAndPlatform(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prom_query_instant" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `[
			{"metric":{"service_name":"web-app","env":"staging","telemetry_sdk_language":"webjs"},"value":[1700000000,"10"]},
			{"metric":{"service_name":"mobile-app","env":"prod","telemetry_sdk_language":"swift"},"value":[1700000000,"5"]},
			{"metric":{"service_name":"mobile-app","env":"prod","telemetry_sdk_language":"kotlin"},"value":[1700000000,"3"]},
			{"metric":{"service_name":"","env":"prod"},"value":[1700000000,"1"]}
		]`)
	})

	end := time.Unix(1700000000, 0).UTC()
	apps, err := ListApplications(context.Background(), client, cfg, window{start: end.Add(-time.Hour), end: end})
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 3 {
		t.Fatalf("len(apps) = %d, want 3: %+v", len(apps), apps)
	}
	if apps[0] != (Application{Name: "mobile-app", Env: "prod", Platform: "android"}) ||
		apps[1] != (Application{Name: "mobile-app", Env: "prod", Platform: "ios"}) ||
		apps[2] != (Application{Name: "web-app", Env: "staging", Platform: "web"}) {
		t.Fatalf("unexpected apps order/mapping: %+v", apps)
	}
}

func TestListApplicationsUpstreamError(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusServiceUnavailable)
	})
	end := time.Unix(1700000000, 0).UTC()
	if _, err := ListApplications(context.Background(), client, cfg, window{start: end.Add(-time.Hour), end: end}); err == nil {
		t.Fatal("expected error on 503")
	}
}
