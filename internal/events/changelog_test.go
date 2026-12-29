package events

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
)

func changelogItem(path, title string, publishedAt time.Time) string {
	return fmt.Sprintf(
		"<item><title>%s</title><link>https://last9.io/%s/</link><description>About &lt;b&gt;%s&lt;/b&gt;</description><pubDate>%s</pubDate></item>",
		title, path, title, publishedAt.UTC().Format(http.TimeFormat),
	)
}

type changelogFixture struct {
	mgr     *Manager
	now     time.Time
	items   []string
	status  int
	fetches atomic.Int32
}

func newChangelogFixture(t *testing.T, now time.Time) *changelogFixture {
	t.Helper()
	f := &changelogFixture{now: now, status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.fetches.Add(1)
		for name := range r.Header {
			if strings.Contains(strings.ToLower(name), "auth") || strings.Contains(strings.ToLower(name), "token") {
				t.Errorf("public changelog feed received credential header %s", name)
			}
		}
		w.WriteHeader(f.status)
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel>%s</channel></rss>`, strings.Join(f.items, ""))
	}))
	t.Cleanup(srv.Close)
	f.mgr = NewManager(srv.Client(), testConfig("http://unused.test"), nil)
	f.mgr.changelog.url = srv.URL
	f.mgr.SetClockForTests(func() time.Time { return f.now })
	return f
}

func (f *changelogFixture) poll(t *testing.T, cursor *string) *PollEventsResult {
	t.Helper()
	result, err := f.mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangelogPublished, Cursor: cursor})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestChangelogPollAnnouncesOnlyNewEntriesAcrossSlowPolls(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	f := newChangelogFixture(t, start)
	f.items = []string{
		changelogItem("changelog/current", "Current", start.Add(-time.Hour)),
		changelogItem("changelog/ancient", "Ancient", start.Add(-200*24*time.Hour)),
	}

	boot := f.poll(t, nil)
	if len(boot.Events) != 0 || boot.Truncated {
		t.Fatalf("bootstrap = %d events, truncated %v; want a silent watermark", len(boot.Events), boot.Truncated)
	}

	// The late entry is dated before one already seen, as when a post deploys after its date.
	f.now = start.Add(7 * 24 * time.Hour)
	f.items = append([]string{
		changelogItem("changelog/next", "Next", f.now.Add(-time.Hour)),
		changelogItem("blog/not-a-release", "Blog", f.now.Add(-time.Hour)),
		changelogItem("changelog/late", "Late", start.Add(-2*time.Hour)),
	}, f.items...)
	weekly := f.poll(t, boot.Cursor)
	if weekly.Truncated {
		t.Fatalf("weekly poll truncated: %v", weekly.Meta)
	}
	var titles []string
	for _, occurrence := range weekly.Events {
		titles = append(titles, occurrence.Data["title"].(string))
	}
	if strings.Join(titles, ",") != "Late,Next" {
		t.Fatalf("weekly titles = %v, want [Late Next]", titles)
	}
	next := weekly.Events[1]
	if next.Data["url"] != "https://last9.io/changelog/next/" || next.Data["excerpt"] != "About Next" || next.Timestamp != "2026-12-28T11:00:00Z" {
		t.Fatalf("occurrence = %+v", next)
	}

	if resumed := f.poll(t, weekly.Events[0].Cursor); len(resumed.Events) != 1 || resumed.Events[0].EventID != next.EventID {
		t.Fatalf("resume after first occurrence = %+v, want only Next", resumed.Events)
	}
	if again := f.poll(t, weekly.Cursor); len(again.Events) != 0 {
		t.Fatalf("repeated poll re-announced %+v", again.Events)
	}
	if got := f.fetches.Load(); got != 2 {
		t.Fatalf("feed fetches = %d, want 2 (one per clock window)", got)
	}

	f.now = f.now.Add(31 * 24 * time.Hour)
	expired := f.poll(t, weekly.Cursor)
	hint, _ := expired.Meta["hint"].(string)
	if _, named := expired.Meta["backfillTool"]; !expired.Truncated || named || !strings.Contains(hint, "read https://last9.io/changelog/") {
		t.Fatalf("expired cursor meta = %v, want the changelog page as backfill", expired.Meta)
	}
}

func TestFetchChangelogSkipsLinksThatLeaveTheChangelog(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	f := newChangelogFixture(t, start)
	for _, path := range []string{
		"changelog/real-entry",
		"changelog/a/../b",
		"changelog/../blog",
		"changelog/%2e%2e/blog",
		"changelog/x/../../blog/post",
		`changelog/..\blog`,
	} {
		// The helper appends a slash; only the two entries that must be kept have one here.
		item := changelogItem(path, "Entry", start)
		if path != "changelog/real-entry" && path != "changelog/a/../b" {
			item = strings.Replace(item, "/</link>", "</link>", 1)
		}
		f.items = append(f.items, item)
	}

	entries, err := fetchChangelog(context.Background(), http.DefaultClient, f.mgr.changelog.url)
	if err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, entry := range entries {
		urls = append(urls, entry.url)
	}
	want := "https://last9.io/changelog/real-entry/ https://last9.io/changelog/a/../b/"
	if got := strings.Join(urls, " "); got != want {
		t.Fatalf("entry urls = %q, want %q", got, want)
	}
}

func TestIsChangelogLinkEdgeCases(t *testing.T) {
	for _, tc := range []struct {
		link string
		want bool
	}{
		{"https://last9.io/changelog/%2E%2E/blog", false},
		{"https://last9.io/changelog/.%2e/blog", false},
		{"https://last9.io/changelog/%2e%2e%2fblog", false},
		{"https://last9.io/changelog/..", false},
		{"https://last9.io/changelog/..?x=1", false},
		{"https://last9.io/changelog/..%2fblog", false},
		{`https://last9.io/changelog/a\b`, false},
		{"https://last9.io/changelog/..%5cblog", false},
		{"https://last9.io/changelog/..%5Cblog", false},
		{"https://last9.io.example.invalid/changelog/x", false},
		{"https://last9.io@example.invalid/changelog/x", false},
		// Kept: the path decodes to a literal "%2e%2e" segment, not a dot segment.
		{"https://last9.io/changelog/%252e%252e/blog", true},
		{"https://last9.io/changelog/entry/?next=../../blog", true},
		{"https://last9.io/changelog/entry/#../../blog", true},
		{"https://last9.io/changelog/@x", true},
		{"https://last9.io/changelog/./", true},
		// Boundaries: the exact prefix and one segment below it are kept; a look-alike sibling is not.
		{"https://last9.io/changelog/", true},
		{"https://last9.io/changelog/x", true},
		{"https://last9.io/changelog-evil/", false},
		// The prefix check is literal, so these spellings of the changelog are skipped.
		{"https://last9.io/changelog", false},
		{"https://last9.io:443/changelog/entry/", false},
		{"https://LAST9.io/changelog/entry/", false},
	} {
		if got := isChangelogLink(tc.link); got != tc.want {
			t.Errorf("isChangelogLink(%q) = %v, want %v", tc.link, got, tc.want)
		}
	}
}

func TestChangelogBootstrapHintSaysPublishedEntriesAreNotAnnounced(t *testing.T) {
	changelog, ok := LookupDescriptor(nil, false, EventChangelogPublished)
	if !ok {
		t.Fatal("changelog event missing from catalog")
	}
	hint, _ := changelog.Meta["bootstrapBehavior"].(string)
	if !strings.Contains(hint, "already published") || !strings.Contains(hint, changelogPageURL) {
		t.Fatalf("changelog bootstrapBehavior = %q, want it to say published entries are skipped and name the page", hint)
	}

	alerts, ok := LookupDescriptor(nil, false, EventAlertStateChanged)
	if !ok {
		t.Fatal("alert event missing from catalog")
	}
	if hint, _ := alerts.Meta["bootstrapBehavior"].(string); strings.Contains(hint, changelogPageURL) {
		t.Fatalf("alert bootstrapBehavior = %q, must not name the changelog page", hint)
	}
}

// The changelog has no backing tool, so a --toolsets filter must not hide it
// from either the catalog or a direct lookup.
func TestChangelogIsOfferedUnderRestrictedToolsets(t *testing.T) {
	served := toolsets.Set{"get_alerts": {}}
	if _, ok := LookupDescriptor(served, false, EventChangelogPublished); !ok {
		t.Fatal("LookupDescriptor hid the changelog event under a restricted toolset")
	}
	var listed bool
	for _, descriptor := range CatalogFor(served, false) {
		listed = listed || descriptor.Name == EventChangelogPublished
	}
	if !listed {
		t.Fatal("CatalogFor hid the changelog event under a restricted toolset")
	}
}

func TestChangelogFeedFailureIsNotRefetchedOnEveryPoll(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	f := newChangelogFixture(t, start)
	f.items = []string{changelogItem("changelog/current", "Current", start)}
	f.status = http.StatusBadGateway
	for range 3 {
		if _, err := f.mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangelogPublished}); err == nil {
			t.Fatal("poll succeeded while the feed was failing")
		}
	}
	if got := f.fetches.Load(); got != 1 {
		t.Fatalf("fetches while failing = %d, want 1", got)
	}
	f.status = http.StatusOK
	f.now = start.Add(2 * time.Minute)
	f.poll(t, nil)
}

func TestChangelogStreamKeepsHeartbeatPace(t *testing.T) {
	f := newChangelogFixture(t, time.Now())
	f.items = []string{changelogItem("changelog/current", "Current", f.now)}
	f.mgr.SetClockForTests(func() time.Time { return time.Now().UTC() })
	f.mgr.SetStreamTimingForTests(5, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sender := heartbeatWaiter{seen: cancel}
	if _, err := RunStream(ctx, f.mgr, &StreamEventsParams{Name: EventChangelogPublished}, sender); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != context.Canceled {
		t.Fatal("stream sent no heartbeat within 5s")
	}
}

type heartbeatWaiter struct{ seen context.CancelFunc }

func (h heartbeatWaiter) SendNotification(_ context.Context, method string, _ any) error {
	if method == NotifyHeartbeat {
		h.seen()
	}
	return nil
}

func TestNewManagerChangelogFeedURLOverride(t *testing.T) {
	for name, tc := range map[string]struct{ env, want string }{
		"unset": {"", changelogFeedURL},
		"set":   {"  http://127.0.0.1:9/rss.xml  ", "http://127.0.0.1:9/rss.xml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(ChangelogFeedURLEnv, tc.env)
			if got := NewManager(nil, models.Config{}, nil).changelog.url; got != tc.want {
				t.Fatalf("changelog feed url = %q, want %q", got, tc.want)
			}
		})
	}
}
