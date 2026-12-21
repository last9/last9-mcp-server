package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"sync"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	sessionsDefaultLimit = 20
	sessionsMaxLimit     = 100
	// sessionCandidates bounds the sessions read before min_duration_seconds
	// filters them, so a duration filter can still fill the limit.
	sessionCandidates = 500
)

type SearchRUMSessionsArgs struct {
	App                string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	Env                string  `json:"env,omitempty" jsonschema:"Exact deployment environment, e.g. production. Default all environments."`
	User               string  `json:"user,omitempty" jsonschema:"Exact user id or email the app passed to L9RUM.identify"`
	Route              string  `json:"route,omitempty" jsonschema:"Keep sessions that visited a page whose path contains this text, e.g. /checkout"`
	HasError           bool    `json:"has_error,omitempty" jsonschema:"Keep only sessions with at least one RUM error"`
	ErrorFingerprint   string  `json:"error_fingerprint,omitempty" jsonschema:"Keep sessions that hit this error issue, a fingerprint from get_rum_errors"`
	Version            string  `json:"version,omitempty" jsonschema:"Exact app version (resources app.version)"`
	Browser            string  `json:"browser,omitempty" jsonschema:"Exact browser name, e.g. Chrome, Safari, Firefox"`
	MinDurationSeconds float64 `json:"min_duration_seconds,omitempty" jsonschema:"Keep sessions active for at least this many seconds within the window"`
	Limit              int     `json:"limit,omitempty" jsonschema:"Sessions to return, most recent activity first (default: 20, maximum: 100)"`
	LookbackMinutes    float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 60, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO       string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO         string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type sessionRow struct {
	SessionID       string  `json:"session_id"`
	UserID          string  `json:"user_id,omitempty"`
	UserEmail       string  `json:"user_email,omitempty"`
	Browser         string  `json:"browser,omitempty"`
	OS              string  `json:"os,omitempty"`
	Country         string  `json:"country,omitempty"`
	Version         string  `json:"version,omitempty"`
	FirstSeen       string  `json:"first_seen"`
	LastSeen        string  `json:"last_seen"`
	DurationSeconds float64 `json:"duration_seconds"`
	Views           int     `json:"views"`
	Errors          int     `json:"errors"`
	// HasReplay stays unset until replay stream metadata is readable here;
	// span data cannot say whether a replay was recorded.
	HasReplay *bool  `json:"has_replay,omitempty"`
	URL       string `json:"url"`
}

func NewSearchRUMSessionsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SearchRUMSessionsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SearchRUMSessionsArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		limit, err := limitArg(args.Limit, sessionsDefaultLimit, sessionsMaxLimit)
		if err != nil {
			return nil, nil, err
		}
		if math.IsNaN(args.MinDurationSeconds) || math.IsInf(args.MinDurationSeconds, 0) || args.MinDurationSeconds < 0 {
			return nil, nil, fmt.Errorf("min_duration_seconds must be a finite non-negative number")
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: summaryDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		links := deeplink.NewBuilderForConfig(cfg)
		meta := deeplink.ToMeta(links.BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env, Tab: "sessions"}))
		sessions, truncated, err := newQuerier(client, cfg).searchSessions(ctx, args, limit, w)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to search RUM sessions: %w", err)
		}
		if len(sessions) == 0 {
			return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"No RUM sessions for app %q%s match these filters between %s and %s.", args.App, envSuffix(args.Env), iso(w.start), iso(w.end))}}}, nil, nil
		}
		returned := sessions[:min(limit, len(sessions))]
		for i := range returned {
			returned[i].URL = links.BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env, Tab: "sessions", SessionID: returned[i].SessionID})
		}
		payload := map[string]any{"app": args.App, "env": args.Env, "start": iso(w.start), "end": iso(w.end), "count": len(returned), "sessions": returned}
		if truncated {
			payload["more_sessions"] = true
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

// searchSessions picks sessions in two steps: the session ids that match
// span-level filters (route, error), then each session's whole activity.
func (q querier) searchSessions(ctx context.Context, args SearchRUMSessionsArgs, limit int, w window) ([]sessionRow, bool, error) {
	attrs := []cond{neq(fieldSession, "")}
	for _, filter := range []struct{ field, value string }{
		{fieldVersion, args.Version},
		{"resources['browser.name']", args.Browser},
	} {
		if filter.value != "" {
			attrs = append(attrs, eq(filter.field, filter.value))
		}
	}
	if args.User != "" {
		attrs = append(attrs, cond{"$or": []any{eq(fieldUser, args.User), eq("attributes['user.email']", args.User)}})
	}
	if args.Route != "" {
		attrs = append(attrs, cond{"$contains": []any{fieldRoute, args.Route}})
	}
	if args.ErrorFingerprint != "" {
		attrs = append(attrs, errorIssueFilter(args.ErrorFingerprint)...)
	}
	if args.HasError {
		attrs = append(attrs, rumErrorFilter())
	}
	want := limit
	if args.MinDurationSeconds > 0 {
		want = sessionCandidates
	}
	rows, err := q.run(ctx, w, filterStage(scope(args.App, args.Env, attrs...)),
		aggregateStage(map[string]string{fieldSession: "session"}, maxOf("Timestamp", "last")),
		selectStage("last", want))
	if err != nil {
		return nil, false, err
	}
	candidates := metrics(rows)
	if len(candidates) == 0 {
		return []sessionRow{}, false, nil
	}
	ids := make([]any, 0, len(candidates))
	for _, m := range candidates {
		ids = append(ids, eq(fieldSession, str(m, "session")))
	}
	inSessions := cond{"$or": ids}

	var (
		detail, who, errs          []map[string]any
		detailErr, whoErr, errsErr error
		wg                         sync.WaitGroup
	)
	wg.Go(func() {
		r, qErr := q.run(ctx, w, filterStage(scope(args.App, args.Env, inSessions)),
			aggregateStage(map[string]string{fieldSession: "session"}, minOf("Timestamp", "first"), maxOf("Timestamp", "last"), uniq(fieldView, "views")))
		detail, detailErr = metrics(r), qErr
	})
	wg.Go(func() {
		r, qErr := q.run(ctx, w, filterStage(scope(args.App, args.Env, inSessions)),
			aggregateStage(map[string]string{fieldSession: "session", fieldUser: "user_id", "attributes['user.email']": "email", "resources['browser.name']": "browser", "resources['os.name']": "os", "resources['enduser.geo.country']": "country", fieldVersion: "version"}, count("n")))
		who, whoErr = metrics(r), qErr
	})
	wg.Go(func() {
		r, qErr := q.run(ctx, w, filterStage(scope(args.App, args.Env, inSessions, rumErrorFilter())),
			aggregateStage(map[string]string{fieldSession: "session"}, count("errors")))
		errs, errsErr = metrics(r), qErr
	})
	wg.Wait()
	for _, qErr := range []error{detailErr, whoErr, errsErr} {
		if qErr != nil {
			return nil, false, qErr
		}
	}

	bySession := map[string]*sessionRow{}
	for _, m := range detail {
		first, _ := num(m, "first")
		last, _ := num(m, "last")
		bySession[str(m, "session")] = &sessionRow{
			SessionID: str(m, "session"), FirstSeen: unixTime(first), LastSeen: unixTime(last),
			DurationSeconds: round(last-first, 1), Views: intOf(m, "views"),
		}
	}
	mergeSessionIdentity(bySession, who)
	for _, m := range errs {
		if s := bySession[str(m, "session")]; s != nil {
			s.Errors = intOf(m, "errors")
		}
	}
	out := []sessionRow{}
	for _, s := range bySession {
		if s.DurationSeconds >= args.MinDurationSeconds {
			out = append(out, *s)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen != out[j].LastSeen {
			return out[i].LastSeen > out[j].LastSeen
		}
		return out[i].SessionID < out[j].SessionID
	})
	return out, len(candidates) == want || len(out) > limit, nil
}

func mergeSessionIdentity(bySession map[string]*sessionRow, who []map[string]any) {
	sorted := append([]map[string]any(nil), who...)
	sort.Slice(sorted, func(i, j int) bool {
		ni, nj := intOf(sorted[i], "n"), intOf(sorted[j], "n")
		if ni != nj {
			return ni > nj
		}
		return str(sorted[i], "user_id")+str(sorted[i], "email") > str(sorted[j], "user_id")+str(sorted[j], "email")
	})
	hasPrimary := map[string]bool{}
	for _, m := range sorted {
		s := bySession[str(m, "session")]
		if s == nil {
			continue
		}
		if !hasPrimary[s.SessionID] {
			hasPrimary[s.SessionID] = true
			s.UserID, s.UserEmail = str(m, "user_id"), str(m, "email")
			s.Browser, s.OS, s.Country, s.Version = str(m, "browser"), str(m, "os"), str(m, "country"), str(m, "version")
			continue
		}
		if s.UserID == "" && str(m, "user_id") != "" {
			s.UserID = str(m, "user_id")
		}
		if s.UserEmail == "" && str(m, "email") != "" {
			s.UserEmail = str(m, "email")
		}
	}
}
