package rum

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"
)

const hourApplicationsQuery = `sum by (service_name, env, telemetry_sdk_language)(sum_over_time(domain_attributes_count{domain="rum"}[3600s]))`

func TestListApplicationsSortAndPlatform(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/prom_query_instant" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Query != hourApplicationsQuery {
			t.Errorf("query = %q (decode error %v), want %q", body.Query, err, hourApplicationsQuery)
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

func TestApplicationsQueryCoversAtLeastAMinute(t *testing.T) {
	if got := ApplicationsQuery(time.Hour); got != hourApplicationsQuery {
		t.Errorf("ApplicationsQuery(1h) = %q, want %q", got, hourApplicationsQuery)
	}
	want := `sum by (service_name, env, telemetry_sdk_language)(sum_over_time(domain_attributes_count{domain="rum"}[60s]))`
	if got := ApplicationsQuery(10 * time.Second); got != want {
		t.Errorf("ApplicationsQuery(10s) = %q, want %q", got, want)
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
