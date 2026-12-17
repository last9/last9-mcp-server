package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	summaryDefaultLookback = 60
	// routeMinSamples keeps a route with a handful of page loads out of the
	// worst and regressed lists, where one slow load would dominate.
	routeMinSamples = 5
	routeListSize   = 5
)

type GetRUMSummaryArgs struct {
	App             string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	Env             string  `json:"env,omitempty" jsonschema:"Exact deployment environment, e.g. production. Default all environments."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 60, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type traffic struct {
	Sessions     int      `json:"sessions"`
	Views        int      `json:"views"`
	Users        int      `json:"users"`
	ErrorViews   int      `json:"error_views"`
	ErrorRatePct *float64 `json:"error_rate_pct,omitempty"`
}

type routeStat struct {
	Route        string   `json:"route"`
	LCPP75Ms     *float64 `json:"lcp_p75_ms,omitempty"`
	LCPSamples   int      `json:"lcp_samples"`
	LCPPrevP75Ms *float64 `json:"lcp_previous_p75_ms,omitempty"`
	LCPChangePct *float64 `json:"lcp_change_pct,omitempty"`
	INPP75Ms     *float64 `json:"inp_p75_ms,omitempty"`
	INPSamples   int      `json:"inp_samples"`
}

type screenStat struct {
	Screen        string   `json:"screen"`
	TTIDP75Ms     *float64 `json:"ttid_p75_ms,omitempty"`
	TTIDSamples   int      `json:"ttid_samples"`
	TTIDPrevP75Ms *float64 `json:"ttid_previous_p75_ms,omitempty"`
	TTIDChangePct *float64 `json:"ttid_change_pct,omitempty"`
}

type rumSummary struct {
	App              string       `json:"app"`
	Env              string       `json:"env,omitempty"`
	Start            string       `json:"start"`
	End              string       `json:"end"`
	PreviousStart    string       `json:"previous_start"`
	Vitals           []vitalStat  `json:"vitals"`
	Traffic          *traffic     `json:"traffic,omitempty"`
	WorstRoutes      []routeStat  `json:"worst_routes"`
	RegressedRoutes  []routeStat  `json:"regressed_routes"`
	WorstScreens     []screenStat `json:"worst_screens,omitempty"`
	RegressedScreens []screenStat `json:"regressed_screens,omitempty"`
	Warnings         []string     `json:"_warnings,omitempty"`
	URL              string       `json:"url"`
}

func NewGetRUMSummaryHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMSummaryArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRUMSummaryArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: summaryDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		url := deeplink.NewBuilderForConfig(cfg).BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env, Tab: "performance"})
		summary, allFailed := newQuerier(client, cfg).summary(ctx, args, w)
		if allFailed {
			return nil, nil, fmt.Errorf("failed to read RUM summary: %s", strings.Join(summary.Warnings, "; "))
		}
		summary.URL = url
		if len(summary.Vitals) == 0 && summary.Traffic != nil && summary.Traffic.Views == 0 && summary.Traffic.Sessions == 0 && len(summary.Warnings) == 0 {
			return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"No RUM spans for app %q%s between %s and %s. Check the name and environment with list_rum_applications, or widen the window.",
				args.App, envSuffix(args.Env), summary.Start, summary.End)}}}, nil, nil
		}
		body, err := json.Marshal(summary)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func envSuffix(env string) string {
	if env == "" {
		return ""
	}
	return fmt.Sprintf(" in env %q", env)
}

func (q querier) summary(ctx context.Context, args GetRUMSummaryArgs, w window) (rumSummary, bool) {
	prev := w.previous()
	vitalPipeline := func(groupby map[string]string, extra ...map[string]any) []map[string]any {
		return slices.Concat(
			[]map[string]any{filterStage(scope(args.App, args.Env, vitalSpansFilter()))},
			vitalValueStages(),
			extra,
			[]map[string]any{aggregateStage(groupby, p75(vitalValueField, "p75"), count("n"))},
		)
	}
	routePipeline := func() []map[string]any {
		return slices.Concat(
			[]map[string]any{filterStage(scope(args.App, args.Env, re("SpanName", "^Web Vital - (LCP|INP)$")))},
			vitalValueStages(),
			routeTransforms(fieldRoute, "route"),
			[]map[string]any{aggregateStage(map[string]string{"SpanName": "vital", "attributes['route']": "route"}, p75(vitalValueField, "p75"), count("n"))},
		)
	}

	type res struct {
		rows []map[string]any
		err  error
	}
	run := func(target *res, w window, stages ...map[string]any) func() {
		return func() {
			rows, err := q.run(ctx, w, stages...)
			*target = res{metrics(rows), err}
		}
	}
	appStartPipeline := func() []map[string]any {
		return []map[string]any{
			filterStage(scope(args.App, args.Env, eq("SpanName", "AppStart"), re(fieldStartDuration, sampleValue))),
			aggregateStage(map[string]string{fieldStartType: "start_type"}, p75(fieldStartDuration, "p75"), count("n")),
		}
	}
	viewVitalPipeline := func(field, alias string, gb map[string]string) []map[string]any {
		return []map[string]any{
			filterStage(scope(args.App, args.Env, eq("SpanName", "View"), re(field, sampleValue))),
			aggregateStage(gb, p75(field, alias), count("n")),
		}
	}
	var vCur, vPrev, totals, errs, rCur, rPrev res
	var msCur, msPrev, ttidCur, ttidPrev, ttfdCur, ttfdPrev, scCur, scPrev res
	var wg sync.WaitGroup
	wg.Go(run(&vCur, w, vitalPipeline(map[string]string{"SpanName": "vital"})...))
	wg.Go(run(&vPrev, prev, vitalPipeline(map[string]string{"SpanName": "vital"})...))
	wg.Go(run(&totals, w, filterStage(scope(args.App, args.Env, neq(fieldSession, ""))), aggregateStage(nil, uniq(fieldSession, "sessions"), uniq(fieldView, "views"), uniq(fieldUser, "users"))))
	wg.Go(run(&errs, w, filterStage(scope(args.App, args.Env, rumErrorFilter())), aggregateStage(nil, uniq(fieldView, "error_views"))))
	wg.Go(run(&rCur, w, routePipeline()...))
	wg.Go(run(&rPrev, prev, routePipeline()...))
	wg.Go(run(&msCur, w, appStartPipeline()...))
	wg.Go(run(&msPrev, prev, appStartPipeline()...))
	wg.Go(run(&ttidCur, w, viewVitalPipeline(fieldViewTTID, "p75", nil)...))
	wg.Go(run(&ttidPrev, prev, viewVitalPipeline(fieldViewTTID, "p75", nil)...))
	wg.Go(run(&ttfdCur, w, viewVitalPipeline(fieldViewTTFD, "p75", nil)...))
	wg.Go(run(&ttfdPrev, prev, viewVitalPipeline(fieldViewTTFD, "p75", nil)...))
	wg.Go(run(&scCur, w, viewVitalPipeline(fieldViewTTID, "p75", map[string]string{fieldScreen: "screen"})...))
	wg.Go(run(&scPrev, prev, viewVitalPipeline(fieldViewTTID, "p75", map[string]string{fieldScreen: "screen"})...))
	wg.Wait()

	out := rumSummary{
		App: args.App, Env: args.Env, Start: iso(w.start), End: iso(w.end), PreviousStart: iso(prev.start),
		Vitals: []vitalStat{}, WorstRoutes: []routeStat{}, RegressedRoutes: []routeStat{},
	}
	branches := []struct {
		name    string
		result  res
		current bool
	}{
		{"vitals", vCur, true},
		{"vitals.previous_p75", vPrev, false},
		{"traffic", totals, true},
		{"traffic.error_views", errs, true},
		{"worst_routes", rCur, true},
		{"regressed_routes", rPrev, false},
		{"app_start", msCur, true},
		{"app_start.previous_p75", msPrev, false},
		{"ttid", ttidCur, true},
		{"ttid.previous_p75", ttidPrev, false},
		{"ttfd", ttfdCur, true},
		{"ttfd.previous_p75", ttfdPrev, false},
		{"worst_screens", scCur, true},
		{"regressed_screens", scPrev, false},
	}
	usable := false
	for _, branch := range branches {
		if branch.result.err != nil {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%s: %v", branch.name, branch.result.err))
		} else if branch.current {
			usable = true
		}
	}
	if vCur.err == nil {
		var prevRows []map[string]any
		if vPrev.err == nil {
			prevRows = vPrev.rows
		}
		out.Vitals = vitalStats(vCur.rows, prevRows)
	}
	out.Vitals = append(out.Vitals, mobileVitalStats(msCur.rows, msPrev.rows, ttidCur.rows, ttidPrev.rows, ttfdCur.rows, ttfdPrev.rows)...)
	if totals.err == nil {
		t := traffic{}
		if len(totals.rows) > 0 {
			m := totals.rows[0]
			t.Sessions, t.Views, t.Users = intOf(m, "sessions"), intOf(m, "views"), intOf(m, "users")
		}
		if errs.err == nil && len(errs.rows) > 0 {
			t.ErrorViews = intOf(errs.rows[0], "error_views")
			if t.Views > 0 {
				pct := round(float64(t.ErrorViews)/float64(t.Views)*100, 2)
				t.ErrorRatePct = &pct
			}
		}
		out.Traffic = &t
	}
	if rCur.err == nil {
		var prevRows []map[string]any
		if rPrev.err == nil {
			prevRows = rPrev.rows
		}
		out.WorstRoutes, out.RegressedRoutes = routeStats(rCur.rows, prevRows)
	}
	if scCur.err == nil {
		out.WorstScreens, out.RegressedScreens = screenStats(scCur.rows, scPrev.rows)
	}
	return out, !usable
}

func mobileVitalStats(msCur, msPrev, ttidCur, ttidPrev, ttfdCur, ttfdPrev []map[string]any) []vitalStat {
	byKey := map[string]vitalStat{}
	prevByKey := map[string]float64{}
	for _, m := range msPrev {
		if k := appStartVitalKey(str(m, "start_type")); k != "" {
			if p, ok := num(m, "p75"); ok {
				prevByKey[k] = p
			}
		}
	}
	for _, m := range msCur {
		k := appStartVitalKey(str(m, "start_type"))
		v, okV := vitalByKey(k)
		p, okP := num(m, "p75")
		if !okV || !okP || intOf(m, "n") == 0 {
			continue
		}
		byKey[k] = buildMobileVitalStat(v, p, intOf(m, "n"), prevByKey[k])
	}
	addSingle := func(key string, cur, prev []map[string]any) {
		v, _ := vitalByKey(key)
		if len(cur) == 0 || intOf(cur[0], "n") == 0 {
			return
		}
		p, ok := num(cur[0], "p75")
		if !ok {
			return
		}
		var prevVal float64
		if len(prev) > 0 {
			prevVal, _ = num(prev[0], "p75")
		}
		byKey[key] = buildMobileVitalStat(v, p, intOf(cur[0], "n"), prevVal)
	}
	addSingle("ttid", ttidCur, ttidPrev)
	addSingle("ttfd", ttfdCur, ttfdPrev)
	out := make([]vitalStat, 0, len(mobileVitals))
	for _, v := range mobileVitals {
		if s, ok := byKey[v.key]; ok {
			out = append(out, s)
		}
	}
	return out
}

func buildMobileVitalStat(v vital, p float64, samples int, prev float64) vitalStat {
	stat := vitalStat{Vital: v.key, Unit: v.unit, P75: round(p, v.places()), Rating: v.rate(p), Samples: samples}
	if prev > 0 {
		rounded := round(prev, v.places())
		stat.PrevP75 = &rounded
		stat.ChangePct = changePct(p, prev)
	}
	return stat
}

func screenStats(cur, prev []map[string]any) (worst, regressed []screenStat) {
	prevTTID := map[string]float64{}
	for _, m := range prev {
		if p, ok := num(m, "p75"); ok && str(m, "screen") != "" && intOf(m, "n") >= routeMinSamples {
			prevTTID[str(m, "screen")] = p
		}
	}
	eligible := []screenStat{}
	for _, m := range cur {
		screen := str(m, "screen")
		p, ok := num(m, "p75")
		n := intOf(m, "n")
		if screen == "" || !ok || n < routeMinSamples {
			continue
		}
		val := round(p, 0)
		s := screenStat{Screen: screen, TTIDP75Ms: &val, TTIDSamples: n}
		if pp, ok := prevTTID[screen]; ok {
			rp := round(pp, 0)
			s.TTIDPrevP75Ms, s.TTIDChangePct = &rp, changePct(p, pp)
		}
		eligible = append(eligible, s)
	}
	sort.Slice(eligible, func(i, j int) bool {
		if *eligible[i].TTIDP75Ms != *eligible[j].TTIDP75Ms {
			return *eligible[i].TTIDP75Ms > *eligible[j].TTIDP75Ms
		}
		return eligible[i].Screen < eligible[j].Screen
	})
	worst = append([]screenStat{}, eligible[:min(routeListSize, len(eligible))]...)
	for _, s := range eligible {
		if s.TTIDChangePct != nil && *s.TTIDChangePct > 0 {
			regressed = append(regressed, s)
		}
	}
	sort.Slice(regressed, func(i, j int) bool {
		di := *regressed[i].TTIDP75Ms - *regressed[i].TTIDPrevP75Ms
		dj := *regressed[j].TTIDP75Ms - *regressed[j].TTIDPrevP75Ms
		if di != dj {
			return di > dj
		}
		return regressed[i].Screen < regressed[j].Screen
	})
	return worst, regressed[:min(routeListSize, len(regressed))]
}

func vitalStats(cur, prev []map[string]any) []vitalStat {
	prevP75 := map[string]float64{}
	for _, m := range prev {
		if p, ok := num(m, "p75"); ok {
			prevP75[str(m, "vital")] = p
		}
	}
	byKey := map[string]vitalStat{}
	for _, m := range cur {
		v, ok := vitalBySpan(str(m, "vital"))
		p, okP := num(m, "p75")
		if !ok || !okP {
			continue
		}
		stat := vitalStat{Vital: v.key, Unit: v.unit, P75: round(p, v.places()), Rating: v.rate(p), Samples: intOf(m, "n")}
		if pp, ok := prevP75[v.span]; ok {
			rounded := round(pp, v.places())
			stat.PrevP75 = &rounded
			stat.ChangePct = changePct(p, pp)
		}
		byKey[v.key] = stat
	}
	out := []vitalStat{}
	for _, v := range vitals {
		if s, ok := byKey[v.key]; ok {
			out = append(out, s)
		}
	}
	return out
}

func routeStats(cur, prev []map[string]any) (worst, regressed []routeStat) {
	prevLCP := map[string]float64{}
	for _, m := range prev {
		if p, ok := num(m, "p75"); ok && str(m, "vital") == "Web Vital - LCP" && intOf(m, "n") >= routeMinSamples {
			prevLCP[str(m, "route")] = p
		}
	}
	byRoute := map[string]*routeStat{}
	for _, m := range cur {
		route := str(m, "route")
		p, ok := num(m, "p75")
		if route == "" || !ok {
			continue
		}
		r := byRoute[route]
		if r == nil {
			r = &routeStat{Route: route}
			byRoute[route] = r
		}
		value := round(p, 0)
		switch str(m, "vital") {
		case "Web Vital - LCP":
			r.LCPP75Ms, r.LCPSamples = &value, intOf(m, "n")
			if pp, ok := prevLCP[route]; ok {
				rounded := round(pp, 0)
				r.LCPPrevP75Ms, r.LCPChangePct = &rounded, changePct(p, pp)
			}
		case "Web Vital - INP":
			r.INPP75Ms, r.INPSamples = &value, intOf(m, "n")
		}
	}
	var eligible []routeStat
	for _, r := range byRoute {
		if r.LCPP75Ms != nil && r.LCPSamples >= routeMinSamples {
			eligible = append(eligible, *r)
		}
	}
	sort.Slice(eligible, func(i, j int) bool {
		if *eligible[i].LCPP75Ms != *eligible[j].LCPP75Ms {
			return *eligible[i].LCPP75Ms > *eligible[j].LCPP75Ms
		}
		return eligible[i].Route < eligible[j].Route
	})
	worst = append([]routeStat{}, eligible[:min(routeListSize, len(eligible))]...)

	regressed = []routeStat{}
	for _, r := range eligible {
		if r.LCPChangePct != nil && *r.LCPChangePct > 0 {
			regressed = append(regressed, r)
		}
	}
	sort.Slice(regressed, func(i, j int) bool {
		di := *regressed[i].LCPP75Ms - *regressed[i].LCPPrevP75Ms
		dj := *regressed[j].LCPP75Ms - *regressed[j].LCPPrevP75Ms
		if di != dj {
			return di > dj
		}
		return regressed[i].Route < regressed[j].Route
	})
	return worst, regressed[:min(routeListSize, len(regressed))]
}
