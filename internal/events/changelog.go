package events

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/utils"
)

const (
	changelogPageURL      = "https://last9.io/changelog/"
	changelogFeedURL      = "https://last9.io/rss.xml"
	changelogFetchTimeout = 10 * time.Second
	changelogRefresh      = 15 * time.Minute
	changelogRetry        = time.Minute
	maxChangelogFeedBytes = 8 << 20

	// Entries older than this never fire, and cursors live equally long: an entry that is
	// inside the window but absent from the cursor must have been published since.
	changelogLookback = 30 * 24 * time.Hour
)

// ChangelogFeedURLEnv points the changelog event at another feed. It exists only so QA
// can route the fetch through a local fault proxy. Never set it in production.
const ChangelogFeedURLEnv = "LAST9_CHANGELOG_FEED_URL"

type changelogEntry struct {
	url         string
	title       string
	excerpt     string
	publishedAt time.Time
}

// changelogFeed caches the public feed so streams and webhooks sharing the 10s poll
// loop do not refetch it, and a failing feed cannot stall other events' deliveries.
type changelogFeed struct {
	mu        sync.Mutex
	url       string
	entries   []changelogEntry
	err       error
	refreshAt time.Time
}

func (f *changelogFeed) load(ctx context.Context, client *http.Client, now time.Time) ([]changelogEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if now.Before(f.refreshAt) {
		return f.entries, f.err
	}
	// The result is shared, so one caller disconnecting must not cache a cancellation.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changelogFetchTimeout)
	defer cancel()
	f.entries, f.err = fetchChangelog(fetchCtx, client, f.url)
	f.refreshAt = now.Add(changelogRefresh)
	if f.err != nil {
		f.refreshAt = now.Add(changelogRetry)
	}
	return f.entries, f.err
}

func fetchChangelog(ctx context.Context, client *http.Client, feedURL string) ([]changelogEntry, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch Last9 changelog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "Last9 changelog")
	}

	var feed struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
			PubDate     string `xml:"pubDate"`
		} `xml:"channel>item"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, maxChangelogFeedBytes)).Decode(&feed); err != nil {
		return nil, fmt.Errorf("parse Last9 changelog: %w", err)
	}
	var entries []changelogEntry
	for _, item := range feed.Items {
		// The site feed also carries blog posts and event pages.
		link := strings.TrimSpace(item.Link)
		if !isChangelogLink(link) {
			continue
		}
		publishedAt, err := http.ParseTime(strings.TrimSpace(item.PubDate))
		if err != nil {
			continue
		}
		entries = append(entries, changelogEntry{
			url:         link,
			title:       sanitizeText(item.Title, maxSanitizedTextLen),
			excerpt:     sanitizeText(item.Description, maxSanitizedTextLen),
			publishedAt: publishedAt.UTC(),
		})
	}
	if len(entries) == 0 {
		return nil, errors.New("the Last9 changelog feed has no dated entries")
	}
	return entries, nil
}

// isChangelogLink reports whether link stays under the changelog once dot segments resolve.
func isChangelogLink(link string) bool {
	if !strings.HasPrefix(link, changelogPageURL) || strings.Contains(link, `\`) {
		return false
	}
	u, err := url.Parse(link)
	// An encoded %5c decodes to a backslash, which some servers also treat as "/".
	return err == nil && !strings.Contains(u.Path, `\`) && strings.HasPrefix(path.Clean(u.Path)+"/", "/changelog/")
}

func (m *Manager) pollChangelog(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	entries, err := m.changelog.load(ctx, m.httpClient, in.now)
	if err != nil {
		return nil, in.previous, err
	}
	next := cloneCursorState(in.previous, in.now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	var events []EventOccurrence
	for _, entry := range entries {
		if in.now.Sub(entry.publishedAt) > changelogLookback {
			continue
		}
		eventID := deterministicID("clg", entry.url)
		if !seen.add(eventID) || in.bootstrap {
			continue
		}
		events = appendOccurrenceWithDelta(events, nil, EventOccurrence{
			EventID:   eventID,
			Name:      EventChangelogPublished,
			Timestamp: entry.publishedAt.Format(time.RFC3339),
			Data: map[string]any{
				"title":   entry.title,
				"url":     entry.url,
				"excerpt": entry.excerpt,
			},
		})
	}
	next.Seen = seen.slice()
	return events, next, nil
}
