package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	eventspkg "last9-mcp/internal/events"
	"last9-mcp/internal/models"
)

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
	service := eventspkg.New(eventSource(upstream.Client(), cfg, func() time.Time { return now }), func() time.Time { return now })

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
