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
	breakdownDefaultLimit = 10
	breakdownMaxLimit     = 50
	attributionLimit      = 5
)

var breakdownDimensions = map[string]string{
	"route":      "attributes['route']",
	"screen":     fieldScreen,
	"browser":    "resources['browser.name']",
	"os":         "resources['os.name']",
	"device":     "resources['device.type']",
	"country":    "resources['enduser.geo.country']",
	"connection": "resources['network.effectiveType']",
	"version":    fieldVersion,
}

// attribution names, per vital, the span attributes that say what was slow
// and the phases its value splits into.
var attribution = map[string]struct {
	targets []string
	phases  []string
}{
	"lcp": {targets: []string{"element", "url"}, phases: []string{"time_to_first_byte", "resource_load_delay", "resource_load_duration", "element_render_delay"}},
	"inp": {targets: []string{"interaction_target", "interaction_type"}, phases: []string{"input_delay", "processing_duration", "presentation_delay"}},
	"cls": {targets: []string{"largest_shift_target", "load_state"}},
}

type GetRUMVitalsBreakdownArgs struct {
	App             string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	Vital           string  `json:"vital" jsonschema:"(Required) lcp, inp, cls, fcp, ttfb, ttid, ttfd, app_start_cold, app_start_warm, or app_start_hot"`
	By              string  `json:"by,omitempty" jsonschema:"Dimension: route (web default), screen (mobile default), browser, os, device, country, connection, version"`
	Env             string  `json:"env,omitempty" jsonschema:"Exact deployment environment, e.g. production. Default all environments."`
	Limit           int     `json:"limit,omitempty" jsonschema:"Groups to return, slowest p75 first (default: 10, maximum: 50)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 60, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type breakdownGroup struct {
	Value    string  `json:"value"`
	P75      float64 `json:"p75"`
	Rating   string  `json:"rating"`
	Samples  int     `json:"samples"`
	SharePct float64 `json:"share_pct"`
}

type attributionTarget struct {
	Target  map[string]string `json:"target"`
	P75     float64           `json:"p75"`
	Samples int               `json:"samples"`
}

func NewGetRUMVitalsBreakdownHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMVitalsBreakdownArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRUMVitalsBreakdownArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		v, ok := vitalByKey(args.Vital)
		if !ok {
			return nil, nil, fmt.Errorf("vital %q is not supported", args.Vital)
		}
		defBy := "route"
		if v.isMobile() {
			if v.startType != "" {
				defBy = "os"
			} else {
				defBy = "screen"
			}
		}
		by := strings.ToLower(defaultTo(args.By, defBy))
		if _, ok := breakdownDimensions[by]; !ok {
			return nil, nil, fmt.Errorf("by %q is not one of route, screen, browser, os, device, country, connection, version", args.By)
		}
		limit, err := limitArg(args.Limit, breakdownDefaultLimit, breakdownMaxLimit)
		if err != nil {
			return nil, nil, err
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: summaryDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		url := deeplink.NewBuilderForConfig(cfg).BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env, Tab: "performance"})
		out, err := newQuerier(client, cfg).breakdown(ctx, breakdownOpts{args: args, v: v, by: by, w: w})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read %s breakdown: %w", v.key, err)
		}
		groups := out["groups"].([]breakdownGroup)
		out["groups"] = groups[:min(limit, len(groups))]
		out["group_count"] = len(groups)
		out["url"] = url
		body, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func limitArg(limit, def, maximum int) (int, error) {
	if limit == 0 {
		return def, nil
	}
	if limit < 1 || limit > maximum {
		return 0, fmt.Errorf("limit must be between 1 and %d", maximum)
	}
	return limit, nil
}

type breakdownOpts struct {
	args GetRUMVitalsBreakdownArgs
	v    vital
	by   string
	w    window
}

func (q querier) breakdown(ctx context.Context, opts breakdownOpts) (map[string]any, error) {
	args, v, by, w := opts.args, opts.v, opts.by, opts.w
	value := v.valueField()
	conds := []cond{eq("SpanName", v.span), re(value, sampleValue)}
	if v.startType != "" {
		conds = append(conds, eq(fieldStartType, v.startType))
	}
	base := []map[string]any{filterStage(scope(args.App, args.Env, conds...))}
	var routeStages []map[string]any
	if !v.isMobile() && by == "route" {
		routeStages = routeTransforms(fieldRoute, "route")
	}
	groupBy := map[string]string{breakdownDimensions[by]: "value"}
	if v.isMobile() {
		switch by {
		case "version":
			groupBy = map[string]string{fieldVersion: "value", fieldServiceVersion: "value_alt"}
		case "device":
			groupBy = map[string]string{"resources['device.type']": "value", "resources['device.model.name']": "value_alt"}
		}
	}
	grouped := slices.Concat(base, routeStages, []map[string]any{aggregateStage(groupBy, p75(value, "p75"), count("n"))})

	attr := attribution[v.key]
	targetGroup := map[string]string{}
	for _, t := range attr.targets {
		targetGroup[fmt.Sprintf("attributes['web_vital.%s.%s']", v.key, t)] = t
	}
	var phaseAggs []agg
	for _, p := range attr.phases {
		phaseAggs = append(phaseAggs, avg(fmt.Sprintf("attributes['web_vital.%s.%s']", v.key, p), p))
	}
	targetStages := slices.Concat(base, []map[string]any{aggregateStage(targetGroup, p75(value, "p75"), count("n"))})
	phaseStages := slices.Concat(base, []map[string]any{aggregateStage(nil, phaseAggs...)})

	var groupRows, targetRows, phaseRows []map[string]any
	var groupErr, targetErr, phaseErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		rows, err := q.run(ctx, w, grouped...)
		groupRows, groupErr = metrics(rows), err
	})
	if len(targetGroup) > 0 {
		wg.Go(func() {
			rows, err := q.run(ctx, w, targetStages...)
			targetRows, targetErr = metrics(rows), err
		})
	}
	if len(phaseAggs) > 0 {
		wg.Go(func() {
			rows, err := q.run(ctx, w, phaseStages...)
			phaseRows, phaseErr = metrics(rows), err
		})
	}
	wg.Wait()
	if groupErr != nil {
		return nil, groupErr
	}

	total := 0
	for _, m := range groupRows {
		total += intOf(m, "n")
	}
	groups := []breakdownGroup{}
	for _, m := range groupRows {
		p, ok := num(m, "p75")
		if !ok {
			continue
		}
		n := intOf(m, "n")
		groups = append(groups, breakdownGroup{Value: firstNonEmpty(str(m, "value"), str(m, "value_alt")), P75: round(p, v.places()), Rating: v.rate(p), Samples: n, SharePct: round(float64(n)/float64(max(total, 1))*100, 1)})
	}
	sort.Slice(groups, func(i, j int) bool {
		if few, other := groups[i].Samples < routeMinSamples, groups[j].Samples < routeMinSamples; few != other {
			return other
		}
		if groups[i].P75 != groups[j].P75 {
			return groups[i].P75 > groups[j].P75
		}
		return groups[i].Value < groups[j].Value
	})

	out := map[string]any{"app": args.App, "env": args.Env, "vital": v.key, "unit": v.unit, "by": by, "samples": total, "start": iso(w.start), "end": iso(w.end), "groups": groups}
	var warnings []string
	if targetErr != nil {
		warnings = append(warnings, fmt.Sprintf("attribution.targets: %v", targetErr))
	} else if len(targetGroup) > 0 {
		out["top_targets"] = topTargets(targetRows, attr.targets, v)
	}
	if phaseErr != nil {
		warnings = append(warnings, fmt.Sprintf("attribution.phases_avg_ms: %v", phaseErr))
	} else if len(phaseRows) > 0 {
		phases := map[string]float64{}
		for _, p := range attr.phases {
			if f, ok := num(phaseRows[0], p); ok {
				phases[p] = round(f, 1)
			}
		}
		out["phases_avg_ms"] = phases
	}
	if len(warnings) > 0 {
		out["_warnings"] = warnings
	}
	return out, nil
}

// topTargets ranks attribution targets by how many samples they explain, so a
// rare outlier element does not outrank the one most users wait on.
func topTargets(rows []map[string]any, keys []string, v vital) []attributionTarget {
	out := []attributionTarget{}
	for _, m := range rows {
		p, ok := num(m, "p75")
		if !ok {
			continue
		}
		target := map[string]string{}
		for _, k := range keys {
			if s := str(m, k); s != "" {
				target[k] = s
			}
		}
		if len(target) == 0 {
			continue
		}
		out = append(out, attributionTarget{Target: target, P75: round(p, v.places()), Samples: intOf(m, "n")})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Samples != out[j].Samples {
			return out[i].Samples > out[j].Samples
		}
		if out[i].P75 != out[j].P75 {
			return out[i].P75 > out[j].P75
		}
		return targetSortKey(out[i].Target, keys) < targetSortKey(out[j].Target, keys)
	})
	return out[:min(attributionLimit, len(out))]
}

func targetSortKey(target map[string]string, keys []string) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = target[k]
	}
	return strings.Join(parts, "\x00")
}
