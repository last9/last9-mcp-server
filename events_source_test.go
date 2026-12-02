package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	eventspkg "last9-mcp/internal/events"
	"last9-mcp/internal/models"
)

func TestExceptionEventsAfterFractionalCursorKeepSameTimestampRows(t *testing.T) {
	cursor := time.Date(2026, 12, 2, 14, 0, 0, 500*int(time.Millisecond), time.UTC)
	seen := cursor.Truncate(time.Second).Add(time.Second)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case constants.EndpointPromQueryInstant:
			_, _ = io.WriteString(w, `[`+
				`{"metric":{"exception_type":"TypeError","service_name":"api","span_name":"GET /a","span_kind":"SPAN_KIND_SERVER","env":"prod"},"value":[1796220002,"1"]},`+
				`{"metric":{"exception_type":"RangeError","service_name":"api","span_name":"GET /b","span_kind":"SPAN_KIND_SERVER","env":"prod"},"value":[1796220002,"1"]}`+
				`]`)
		case constants.EndpointPromQuery:
			_, _ = io.WriteString(w, `[`+
				`{"metric":{"exception_type":"TypeError","service_name":"api","span_name":"GET /a","span_kind":"SPAN_KIND_SERVER","env":"prod"},"values":[[`+formatUnixSeconds(seen)+`,"1"]]},`+
				`{"metric":{"exception_type":"RangeError","service_name":"api","span_name":"GET /b","span_kind":"SPAN_KIND_SERVER","env":"prod"},"values":[[`+formatUnixSeconds(seen)+`,"1"]]}`+
				`]`)
		default:
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	cfg := eventSourceTestConfig(upstream.URL)

	events, err := exceptionOccurrences(t.Context(), eventSourceInput{
		client: upstream.Client(), cfg: cfg, since: cursor, until: cursor.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %#v, want both rows at %s", events, seen)
	}
}

func formatUnixSeconds(at time.Time) string {
	return strconv.FormatInt(at.Unix(), 10)
}

func eventSourceTestConfig(apiURL string) models.Config {
	return models.Config{
		APIBaseURL:         apiURL,
		PrometheusReadURL:  "https://prom.example.com",
		PrometheusUsername: "prom-user",
		PrometheusPassword: "prom-pass",
		OrgSlug:            "acme",
		ClusterID:          "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestChangeEventsWithSameTimestampResumeAcrossPages(t *testing.T) {
	timestamp := time.Unix(1764684001, 0).UTC()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[`+
			`{"metric":{"event_name":"deployment","service_name":"api"},"values":[[`+"1764684001"+`,"1"]]},`+
			`{"metric":{"event_name":"deployment","service_name":"worker"},"values":[[`+"1764684001"+`,"1"]]}`+
			`]`)
	}))
	defer upstream.Close()
	cfg := models.Config{
		APIBaseURL: upstream.URL,
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
	now := timestamp.Add(-time.Second)
	service := eventspkg.New(eventSource(upstream.Client(), cfg), func() time.Time { return now })

	initial, err := service.Poll(t.Context(), eventspkg.PollParams{Name: eventspkg.ChangeEventCreated})
	if err != nil {
		t.Fatal(err)
	}
	now = timestamp.Add(time.Second)
	first, err := service.Poll(t.Context(), eventspkg.PollParams{Name: eventspkg.ChangeEventCreated, Cursor: &initial.Cursor, MaxEvents: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 1 || !first.HasMore {
		t.Fatalf("first page = %#v", first)
	}
	second, err := service.Poll(t.Context(), eventspkg.PollParams{Name: eventspkg.ChangeEventCreated, Cursor: &first.Cursor, MaxEvents: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 1 || second.Events[0].Data["service_name"] == first.Events[0].Data["service_name"] {
		t.Fatalf("second page = %#v after first %#v", second, first)
	}
}
