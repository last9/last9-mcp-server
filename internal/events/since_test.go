package events

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// sinceSourceFixture serves one occurrence dated before the since boundary
// ("old") and one after it ("new") for each event whose timestamp comes from
// upstream data.
func sinceSourceFixture(t *testing.T, now time.Time) *Manager {
	t.Helper()
	old, fresh := now.Add(-30*time.Minute), now.Add(-5*time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/loops/loops"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": "old", "name": "old", "last_run": map[string]any{"id": "r-old", "status": "completed", "started_at": old.Format(time.RFC3339)}},
				{"id": "new", "name": "new", "last_run": map[string]any{"id": "r-new", "status": "completed", "started_at": fresh.Format(time.RFC3339)}},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900, "alert_rules": []map[string]any{
				{"rule_id": "old", "rule_name": "old", "state": "firing", "last_fired_at": old.Unix(), "alerts": []any{}},
				{"rule_id": "new", "rule_name": "new", "state": "firing", "last_fired_at": fresh.Unix(), "alerts": []any{}},
			}})
		}
	}))
	t.Cleanup(srv.Close)
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	mgr.changelog.url = changelogFeedServer(t, now)
	return mgr
}

func changelogFeedServer(t *testing.T, now time.Time) string {
	t.Helper()
	feed := `<?xml version="1.0"?><rss version="2.0"><channel>` +
		changelogItem("changelog/old", "old", now.Add(-30*time.Minute)) +
		changelogItem("changelog/new", "new", now.Add(-5*time.Minute)) +
		`</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(feed))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func occurrenceNames(t *testing.T, occurrences []EventOccurrence) []string {
	t.Helper()
	names := make([]string, 0, len(occurrences))
	for _, occurrence := range occurrences {
		switch {
		case occurrence.Data["title"] != nil:
			names = append(names, occurrence.Data["title"].(string))
		case occurrence.Data["rule_id"] != nil:
			names = append(names, occurrence.Data["rule_id"].(string))
		default:
			names = append(names, occurrence.Data["loop_id"].(string))
		}
	}
	return names
}

func TestSinceExcludesOccurrencesBeforeTheBoundary(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	since := now.Add(-10 * time.Minute).Format(time.RFC3339)
	for _, event := range []string{EventChangelogPublished, EventAlertStateChanged, EventLoopRunCompleted} {
		t.Run(event, func(t *testing.T) {
			mgr := sinceSourceFixture(t, now)

			cursorless, err := mgr.Poll(context.Background(), &PollEventsParams{Name: event})
			if err != nil {
				t.Fatal(err)
			}
			if got := occurrenceNames(t, cursorless.Events); len(got) != 0 {
				t.Fatalf("cursorless poll = %v, want a silent watermark", got)
			}

			polled, err := mgr.Poll(context.Background(), &PollEventsParams{Name: event, Since: since})
			if err != nil {
				t.Fatal(err)
			}
			if got := occurrenceNames(t, polled.Events); strings.Join(got, ",") != "new" {
				t.Fatalf("poll since %s = %v, want only [new]", since, got)
			}

			seeded, err := mgr.startingCursor(context.Background(), mustLookupDescriptor(t, event), since, &SubscribeEventsParams{Name: event})
			if err != nil {
				t.Fatal(err)
			}
			dispatched, err := mgr.Poll(context.Background(), &PollEventsParams{Name: event, Cursor: &seeded})
			if err != nil {
				t.Fatal(err)
			}
			if got := occurrenceNames(t, dispatched.Events); strings.Join(got, ",") != "new" {
				t.Fatalf("first poll of a subscription seeded since %s = %v, want only [new]", since, got)
			}

			again, err := mgr.Poll(context.Background(), &PollEventsParams{Name: event, Cursor: polled.Cursor})
			if err != nil {
				t.Fatal(err)
			}
			if got := occurrenceNames(t, again.Events); len(got) != 0 {
				t.Fatalf("poll after since = %v, want the pre-boundary occurrence absorbed, not re-announced", got)
			}
		})
	}
}

func TestSinceBoundEndsWithTheFirstCompletedPoll(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	f := newChangelogFixture(t, start)
	f.items = []string{changelogItem("changelog/old", "Old", start.Add(-30*time.Minute))}
	first, err := f.mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangelogPublished, Since: start.Add(-10 * time.Minute).Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 {
		t.Fatalf("since poll = %+v, want none", first.Events)
	}

	// A post deployed after its date is dated before since but is news to this cursor.
	f.now = start.Add(changelogRefresh)
	f.items = append(f.items, changelogItem("changelog/late", "Late", start.Add(-20*time.Minute)))
	if got := occurrenceNames(t, f.poll(t, first.Cursor).Events); strings.Join(got, ",") != "Late" {
		t.Fatalf("poll after since = %v, want [Late]", got)
	}
}

func mustLookupDescriptor(t *testing.T, name string) EventDescriptor {
	t.Helper()
	descriptor, ok := LookupDescriptor(nil, false, name)
	if !ok {
		t.Fatalf("no descriptor for %s", name)
	}
	return descriptor
}

func TestSinceRejectsAnyFutureTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		offset  time.Duration
		wantErr bool
	}{
		{offset: -time.Second},
		{offset: 0},
		{offset: time.Second, wantErr: true},
		{offset: 30 * time.Second, wantErr: true},
	} {
		since := now.Add(tc.offset).Format(time.RFC3339)
		t.Run("poll "+tc.offset.String(), func(t *testing.T) {
			mgr := sinceSourceFixture(t, now)
			_, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangelogPublished, Since: since})
			assertSinceAccepted(t, err, !tc.wantErr)
		})
		t.Run("subscribe "+tc.offset.String(), func(t *testing.T) {
			mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
			mgr.SetClockForTests(func() time.Time { return now })
			mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1})
			_, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
				Name:     EventInvestigationCompleted,
				Since:    since,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook", Secret: "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
			})
			assertSinceAccepted(t, err, !tc.wantErr)
		})
	}
}

func assertSinceAccepted(t *testing.T, err error, want bool) {
	t.Helper()
	if want {
		if err != nil {
			t.Fatalf("since at or before now: %v", err)
		}
		return
	}
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
		t.Fatalf("future since: err = %v, want code %d", err, CodeInvalidParams)
	}
}
