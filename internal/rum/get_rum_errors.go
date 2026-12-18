package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	errorsDefaultLimit = 20
	errorsMaxLimit     = 100
)

type GetRUMErrorsArgs struct {
	App             string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	Env             string  `json:"env,omitempty" jsonschema:"Exact deployment environment, e.g. production. Default all environments."`
	Source          string  `json:"source,omitempty" jsonschema:"Keep one error source, e.g. network, console, global, manual, anr, mobile. Default all."`
	Limit           int     `json:"limit,omitempty" jsonschema:"Error issues to return, most frequent first (default: 20, maximum: 100)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 60, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type errorIssue struct {
	Fingerprint      string   `json:"fingerprint"`
	Type             string   `json:"type"`
	Message          string   `json:"message"`
	Source           string   `json:"source,omitempty"`
	Count            int      `json:"count"`
	Users            int      `json:"users"`
	Sessions         int      `json:"sessions"`
	Views            int      `json:"views"`
	FirstSeen        string   `json:"first_seen,omitempty"`
	LastSeen         string   `json:"last_seen,omitempty"`
	Releases         []string `json:"releases"`
	TopRoute         string   `json:"top_route,omitempty"`
	TopFrame         string   `json:"top_frame,omitempty"`
	ExampleSessionID string   `json:"example_session_id,omitempty"`
	SDKInternal      bool     `json:"sdk_internal"`
	ThirdParty       bool     `json:"third_party"`
	URL              string   `json:"url,omitempty"`
}

func NewGetRUMErrorsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMErrorsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRUMErrorsArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		limit, err := limitArg(args.Limit, errorsDefaultLimit, errorsMaxLimit)
		if err != nil {
			return nil, nil, err
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: summaryDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		links := deeplink.NewBuilderForConfig(cfg)
		meta := deeplink.ToMeta(links.BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env}))

		issues, total, err := newQuerier(client, cfg).errorIssues(ctx, args, w)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read RUM errors: %w", err)
		}
		if len(issues) == 0 {
			return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"No RUM errors for app %q%s between %s and %s.", args.App, envSuffix(args.Env), iso(w.start), iso(w.end))}}}, nil, nil
		}
		for i := range issues {
			if issues[i].ExampleSessionID != "" {
				issues[i].URL = links.BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env, Tab: "sessions", SessionID: issues[i].ExampleSessionID})
			}
		}
		returned := issues[:min(limit, len(issues))]
		body, err := json.Marshal(map[string]any{
			"app": args.App, "env": args.Env, "start": iso(w.start), "end": iso(w.end),
			"issue_count": len(issues), "error_count": total, "issues": returned,
		})
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func (q querier) errorIssues(ctx context.Context, args GetRUMErrorsArgs, w window) ([]errorIssue, int, error) {
	conds := scope(args.App, args.Env, neq(fieldErrorFP, ""))
	if args.Source != "" {
		conds = append(conds, eq("attributes['error.source']", args.Source))
	}
	base := filterStage(conds)
	fp := map[string]string{fieldErrorFP: "fp"}
	detail := []map[string]any{base, {"type": "transform", "transforms": []any{
		map[string]any{"function": cond{"$split": []any{"attributes['exception.stacktrace']", "\n", 1}}, "as": []any{"frame_line1"}},
		map[string]any{"function": cond{"$split": []any{"attributes['exception.stacktrace']", "\n", 2}}, "as": []any{"frame_line2"}},
	}}}
	detail = append(detail, routeTransforms(fieldRoute, "route")...)
	detail = append(detail, aggregateStage(map[string]string{
		fieldErrorFP: "fp", "attributes['exception.type']": "type", "attributes['exception.message']": "message",
		"attributes['error.source']": "source", "attributes['route']": "route",
		"attributes['frame_line1']": "frame1", "attributes['frame_line2']": "frame2",
		"attributes['l9.correlation.skipped']": "skipped", "attributes['page.hostname']": "host",
	}, count("n")))

	steps := []struct {
		stages []map[string]any
		rows   []map[string]any
		err    error
	}{
		{stages: []map[string]any{base, aggregateStage(fp, count("n"), uniq(fieldUser, "users"), uniq(fieldSession, "sessions"), uniq(fieldView, "views"), minOf("Timestamp", "first"), maxOf("Timestamp", "last"))}},
		{stages: detail},
		{stages: []map[string]any{base, aggregateStage(map[string]string{fieldErrorFP: "fp", fieldVersion: "version"}, count("n"))}},
		{stages: []map[string]any{base, aggregateStage(map[string]string{fieldErrorFP: "fp", fieldSession: "session"}, maxOf("Timestamp", "last"))}},
	}
	var wg sync.WaitGroup
	for i := range steps {
		wg.Go(func() {
			rows, err := q.run(ctx, w, steps[i].stages...)
			steps[i].rows, steps[i].err = metrics(rows), err
		})
	}
	wg.Wait()
	for _, s := range steps {
		if s.err != nil {
			return nil, 0, s.err
		}
	}

	byFP := map[string]*errorIssue{}
	total := 0
	for _, m := range steps[0].rows {
		issue := &errorIssue{Fingerprint: str(m, "fp"), Count: intOf(m, "n"), Users: intOf(m, "users"), Sessions: intOf(m, "sessions"), Views: intOf(m, "views")}
		if f, ok := num(m, "first"); ok {
			issue.FirstSeen = unixTime(f)
		}
		if l, ok := num(m, "last"); ok {
			issue.LastSeen = unixTime(l)
		}
		byFP[issue.Fingerprint] = issue
		total += issue.Count
	}
	applyErrorDetail(byFP, steps[1].rows)
	releases := map[string]map[string]int{}
	for _, m := range steps[2].rows {
		if releases[str(m, "fp")] == nil {
			releases[str(m, "fp")] = map[string]int{}
		}
		if v := str(m, "version"); v != "" {
			releases[str(m, "fp")][v] += intOf(m, "n")
		}
	}
	latest := map[string]float64{}
	for _, m := range steps[3].rows {
		f := str(m, "fp")
		last, _ := num(m, "last")
		if issue := byFP[f]; issue != nil && str(m, "session") != "" && last >= latest[f] {
			latest[f], issue.ExampleSessionID = last, str(m, "session")
		}
	}
	if err := q.mergeMobileErrors(ctx, mobileErrorQuery{args: args, w: w, byFP: byFP, releases: releases, total: &total}); err != nil {
		return nil, 0, err
	}

	issues := make([]errorIssue, 0, len(byFP))
	for f, issue := range byFP {
		issue.Releases = topKeys(releases[f], 5)
		issues = append(issues, *issue)
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Count != issues[j].Count {
			return issues[i].Count > issues[j].Count
		}
		return issues[i].Fingerprint < issues[j].Fingerprint
	})
	return issues, total, nil
}

type mobileErrorQuery struct {
	args     GetRUMErrorsArgs
	w        window
	byFP     map[string]*errorIssue
	releases map[string]map[string]int
	total    *int
}

func (q querier) mergeMobileErrors(ctx context.Context, in mobileErrorQuery) error {
	src := strings.ToLower(strings.TrimSpace(in.args.Source))
	if src != "" && src != "anr" && src != "mobile" {
		return nil
	}
	mobileBase := filterStage(scope(in.args.App, in.args.Env,
		eq(fieldErrorFP, ""), eq("StatusCode", "STATUS_CODE_ERROR"),
		neq("SpanKind", "SPAN_KIND_CLIENT"), neq("SpanName", "View")))
	gb := map[string]string{
		"SpanName": "mobile_name", fieldErrorType: "etype",
		"attributes['exception.type']": "exc_type", "attributes['exception.message']": "exc_msg",
		fieldScreen: "screen", fieldServiceVersion: "svc_ver", fieldVersion: "app_ver",
	}
	gbSess := map[string]string{"SpanName": "mobile_name", fieldErrorType: "etype", fieldSession: "mobile_session"}
	var aggRows, sessRows []map[string]any
	var aggErr, sessErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		r, err := q.run(ctx, in.w, mobileBase, aggregateStage(gb, count("n"), uniq(fieldUser, "users"), uniq(fieldSession, "sessions"), uniq(fieldView, "views"), minOf("Timestamp", "first"), maxOf("Timestamp", "last")))
		aggRows, aggErr = metrics(r), err
	})
	wg.Go(func() {
		r, err := q.run(ctx, in.w, mobileBase, aggregateStage(gbSess, maxOf("Timestamp", "last")))
		sessRows, sessErr = metrics(r), err
	})
	wg.Wait()
	if aggErr != nil {
		return aggErr
	}
	sessByKey := map[string]struct {
		id   string
		last float64
	}{}
	if sessErr == nil {
		for _, m := range sessRows {
			name, sess := str(m, "mobile_name"), str(m, "mobile_session")
			if name == "" || sess == "" {
				continue
			}
			k := name + "\x00" + str(m, "etype")
			last, _ := num(m, "last")
			if last >= sessByKey[k].last {
				sessByKey[k] = struct {
					id   string
					last float64
				}{id: sess, last: last}
			}
		}
	}
	for _, m := range aggRows {
		name := str(m, "mobile_name")
		if name == "" {
			continue
		}
		errSource := "mobile"
		if strings.EqualFold(str(m, "etype"), "ANR") || strings.Contains(strings.ToLower(name), "anr") {
			errSource = "anr"
		}
		if src != "" && errSource != src {
			continue
		}
		typ := firstNonEmpty(str(m, "exc_type"), str(m, "etype"), name)
		fp := "mobile:" + typ + ":" + name
		issue := in.byFP[fp]
		if issue == nil {
			issue = &errorIssue{
				Fingerprint: fp, Type: typ, Message: firstNonEmpty(str(m, "exc_msg"), name),
				Source: errSource, TopRoute: str(m, "screen"), ExampleSessionID: sessByKey[name+"\x00"+str(m, "etype")].id,
			}
			in.byFP[fp] = issue
		}
		n := intOf(m, "n")
		issue.Count += n
		issue.Users += intOf(m, "users")
		issue.Sessions += intOf(m, "sessions")
		issue.Views += intOf(m, "views")
		*in.total += n
		if f, ok := num(m, "first"); ok && (issue.FirstSeen == "" || unixTime(f) < issue.FirstSeen) {
			issue.FirstSeen = unixTime(f)
		}
		if l, ok := num(m, "last"); ok && unixTime(l) > issue.LastSeen {
			issue.LastSeen = unixTime(l)
		}
		if ver := firstNonEmpty(str(m, "svc_ver"), str(m, "app_ver")); ver != "" {
			if in.releases[fp] == nil {
				in.releases[fp] = map[string]int{}
			}
			in.releases[fp][ver] += n
		}
	}
	return nil
}

// applyErrorDetail sets each issue's most frequent message, type, source,
// route and frame, and flags it from the rows that carry them.
func applyErrorDetail(byFP map[string]*errorIssue, rows []map[string]any) {
	type tallies struct{ message, typ, source, route, frame map[string]int }
	t := map[string]*tallies{}
	for _, m := range rows {
		issue := byFP[str(m, "fp")]
		if issue == nil {
			continue
		}
		tl := t[issue.Fingerprint]
		if tl == nil {
			tl = &tallies{map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}}
			t[issue.Fingerprint] = tl
		}
		n := intOf(m, "n")
		frame := pickTopFrame(str(m, "frame1"), str(m, "frame2"))
		for _, pair := range []struct {
			into  map[string]int
			value string
		}{{tl.message, str(m, "message")}, {tl.typ, str(m, "type")}, {tl.source, str(m, "source")}, {tl.route, str(m, "route")}, {tl.frame, frame}} {
			if pair.value != "" {
				pair.into[pair.value] += n
			}
		}
		if str(m, "skipped") == "cross_origin" || thirdPartyFrame(frame, str(m, "host")) {
			issue.ThirdParty = true
		}
	}
	first := func(counts map[string]int) string {
		if keys := topKeys(counts, 1); len(keys) > 0 {
			return keys[0]
		}
		return ""
	}
	for f, tl := range t {
		issue := byFP[f]
		issue.Message, issue.Type, issue.Source, issue.TopRoute, issue.TopFrame = first(tl.message), first(tl.typ), first(tl.source), first(tl.route), first(tl.frame)
		issue.SDKInternal = issue.Source != "network" && sdkFrame(issue.TopFrame)
	}
}

// Network failures surface through the SDK's request wrapper, so an SDK top
// frame only means an SDK-internal error for other sources.
func sdkFrame(frame string) bool {
	return strings.Contains(frame, "/rum-sdk/") || strings.Contains(frame, "l9.umd.js")
}

func thirdPartyFrame(frame, pageHost string) bool {
	host := frameHost(frame)
	if host == "" || pageHost == "" || sdkFrame(frame) {
		return false
	}
	return siteOf(host) != siteOf(pageHost)
}

func pickTopFrame(line1, line2 string) string {
	l1, l2 := strings.TrimSpace(line1), strings.TrimSpace(line2)
	if l1 != "" && (strings.Contains(l1, "://") || strings.HasPrefix(l1, "at ")) {
		return l1
	}
	if l2 != "" {
		return l2
	}
	return l1
}

func frameHost(frame string) string {
	i := strings.Index(frame, "://")
	if i < 0 {
		return ""
	}
	start := strings.LastIndexAny(frame[:i], " (@") + 1
	raw := frame[start:]
	if end := strings.IndexAny(raw, " )"); end >= 0 {
		raw = raw[:end]
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// siteOf keeps the last two host labels: close enough to tell a page's own CDN
// from an analytics or ads script without a public-suffix list.
func siteOf(host string) string {
	labels := strings.Split(host, ".")
	if len(labels) <= 2 {
		return host
	}
	return strings.Join(labels[len(labels)-2:], ".")
}
