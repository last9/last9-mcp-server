package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const listDefaultLookback = 1440

// activeWithin is how recent the last span must be for an app to count as
// sending now rather than idle.
const activeWithinSeconds = 15 * 60

type ListRUMApplicationsArgs struct {
	Env             string  `json:"env,omitempty" jsonschema:"Exact deployment environment to keep, e.g. production. Default all environments."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 1440, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type applicationSummary struct {
	Application
	SDKVersions []string `json:"sdk_versions"`
	AppVersions []string `json:"app_versions"`
	Views       int      `json:"views"`
	Sessions    int      `json:"sessions"`
	Users       int      `json:"users"`
	ErrorViews  int      `json:"error_views"`
	LastSeen    string   `json:"last_seen,omitempty"`
	// SetupState is active, idle (no span in the last 15 minutes of the
	// window), or no_spans (metrics list the app but no RUM span matched).
	SetupState string `json:"setup_state"`
	URL        string `json:"url"`
}

type appKey struct{ name, env string }

func NewListRUMApplicationsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListRUMApplicationsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ListRUMApplicationsArgs) (*mcp.CallToolResult, any, error) {
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: listDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		apps, err := ListApplications(ctx, client, cfg, w)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to list RUM applications: %w", err)
		}
		if args.Env != "" {
			kept := apps[:0]
			for _, app := range apps {
				if app.Env == args.Env {
					kept = append(kept, app)
				}
			}
			apps = kept
		}
		links := deeplink.NewBuilderForConfig(cfg)
		meta := deeplink.ToMeta(links.BuildRUMApplicationsLink(w.fromMs(), w.toMs()))
		if len(apps) == 0 {
			return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"No RUM applications sent data%s between %s and %s. Widen lookback_minutes, or install the SDK with get_rum_setup.",
				envSuffix(args.Env), iso(w.start), iso(w.end))}}}, nil, nil
		}

		stats, warnings := newQuerier(client, cfg).applicationStats(ctx, w, apps)
		out := make([]applicationSummary, 0, len(apps))
		for _, app := range apps {
			s := stats[appKey{app.Name, app.Env}]
			s.Application = app
			s.SetupState = setupState(s, w)
			s.URL = links.BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: app.Name, Env: app.Env, Platform: app.Platform})
			if s.SDKVersions == nil {
				s.SDKVersions = []string{}
			}
			if s.AppVersions == nil {
				s.AppVersions = []string{}
			}
			out = append(out, s)
		}
		payload := map[string]any{"applications": out, "count": len(out), "start": iso(w.start), "end": iso(w.end)}
		if len(warnings) > 0 {
			payload["_warnings"] = warnings
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func setupState(s applicationSummary, w window) string {
	if s.LastSeen == "" {
		return "no_spans"
	}
	if seen, err := time.Parse(time.RFC3339, s.LastSeen); err == nil && w.end.Unix()-seen.Unix() <= activeWithinSeconds {
		return "active"
	}
	return "idle"
}

// applicationStats fills span counts per app. A failed query leaves its
// fields zero and adds a warning, so the app list still returns.
func (q querier) applicationStats(ctx context.Context, w window, apps []Application) (map[appKey]applicationSummary, []string) {
	names := map[string]bool{}
	var anyApp []any
	for _, app := range apps {
		if !names[app.Name] {
			names[app.Name] = true
			anyApp = append(anyApp, eq(fieldService, app.Name))
		}
	}
	rumSpans := []cond{{"$or": anyApp}, neq(fieldSession, "")}
	errSpans := slices.Concat(rumSpans, []cond{rumErrorFilter()})
	groupApp := map[string]string{fieldService: "app", fieldEnv: "env"}
	versions := map[string]string{
		fieldService:        "app",
		fieldEnv:            "env",
		fieldDistroVersion:  "sdk",
		fieldSDKVersion:     "sdk_ver",
		fieldVersion:        "version",
		fieldServiceVersion: "svc_ver",
	}

	var (
		totals, errs, vers []map[string]any
		totalErr, errErr   error
		verErr             error
		wg                 sync.WaitGroup
	)
	wg.Go(func() {
		rows, err := q.run(ctx, w, filterStage(rumSpans), aggregateStage(groupApp, uniq(fieldView, "views"), uniq(fieldSession, "sessions"), uniq(fieldUser, "users"), maxOf("Timestamp", "last")))
		totals, totalErr = metrics(rows), err
	})
	wg.Go(func() {
		rows, err := q.run(ctx, w, filterStage(errSpans), aggregateStage(groupApp, uniq(fieldView, "error_views")))
		errs, errErr = metrics(rows), err
	})
	wg.Go(func() {
		rows, err := q.run(ctx, w, filterStage(rumSpans), aggregateStage(versions, count("n")))
		vers, verErr = metrics(rows), err
	})
	wg.Wait()

	out := map[appKey]applicationSummary{}
	for _, m := range totals {
		k := appKey{str(m, "app"), str(m, "env")}
		s := out[k]
		s.Views, s.Sessions, s.Users = intOf(m, "views"), intOf(m, "sessions"), intOf(m, "users")
		if last, ok := num(m, "last"); ok {
			s.LastSeen = unixTime(last)
		}
		out[k] = s
	}
	for _, m := range errs {
		k := appKey{str(m, "app"), str(m, "env")}
		s := out[k]
		s.ErrorViews = intOf(m, "error_views")
		out[k] = s
	}
	sdk, app := map[appKey]map[string]int{}, map[appKey]map[string]int{}
	for _, m := range vers {
		k := appKey{str(m, "app"), str(m, "env")}
		n := intOf(m, "n")
		tally(sdk, k, versionCount{firstNonEmpty(str(m, "sdk"), str(m, "sdk_ver")), n})
		tally(app, k, versionCount{firstNonEmpty(str(m, "version"), str(m, "svc_ver")), n})
	}
	for _, item := range apps {
		k := appKey{item.Name, item.Env}
		s := out[k]
		s.SDKVersions, s.AppVersions = topKeys(sdk[k], 5), topKeys(app[k], 5)
		out[k] = s
	}

	var warnings []string
	for field, err := range map[string]error{"views, sessions, users, last_seen": totalErr, "error_views": errErr, "sdk_versions, app_versions": verErr} {
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s: %v", field, err))
		}
	}
	sort.Strings(warnings)
	return out, warnings
}

type versionCount struct {
	value string
	n     int
}

func tally(into map[appKey]map[string]int, k appKey, vc versionCount) {
	if vc.value == "" {
		return
	}
	if into[k] == nil {
		into[k] = map[string]int{}
	}
	into[k][vc.value] += vc.n
}

// topKeys returns up to limit keys, most frequent first.
func topKeys(counts map[string]int, limit int) []string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if counts[keys[i]] != counts[keys[j]] {
			return counts[keys[i]] > counts[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > limit {
		keys = keys[:limit]
	}
	return keys
}
