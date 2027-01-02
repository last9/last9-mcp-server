// Package rum holds the Real User Monitoring tools. RUM data is trace spans
// emitted by the Last9 browser and mobile SDKs, one service per application.
package rum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/last9api"
	apitraces "last9-mcp/internal/last9api/traces"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	fieldService        = "ServiceName"
	fieldEnv            = "resources['deployment.environment']"
	fieldRoute          = "attributes['page.route']"
	fieldScreen         = "attributes['app.screen.name']"
	fieldSession        = "attributes['session.id']"
	fieldView           = "attributes['view.id']"
	fieldUser           = "attributes['user.id']"
	fieldErrorFP        = "attributes['l9.error.fingerprint']"
	fieldVersion        = "resources['app.version']"
	fieldServiceVersion = "resources['service.version']"
	fieldSDKVersion     = "resources['telemetry.sdk.version']"
	fieldDistroVersion  = "resources['telemetry.distro.version']"
	fieldStartType      = "attributes['start.type']"
	fieldStartDuration  = "attributes['app.start.duration_ms']"
	fieldViewTTID       = "attributes['view.ttid']"
	fieldViewTTFD       = "attributes['view.ttfd']"
	fieldErrorType      = "attributes['error.type']"
	fieldExceptionType  = "attributes['exception.type']"
	fieldANRDurationMs  = "attributes['anr.duration_ms']"
	fieldServerAddress  = "attributes['server.address']"
)

const (
	queryRowLimit    = 5000
	maxResponseBytes = 16 << 20
	maxWindow        = 7 * 24 * time.Hour
	// maxLookbackMinutes is maxWindow as lookback_minutes, checked before the shared
	// 366-day bound so an oversized value is told RUM's own usable maximum.
	maxLookbackMinutes = int(maxWindow / time.Minute)
)

type window struct {
	start, end time.Time
}

func (w window) previous() window {
	d := w.end.Sub(w.start)
	return window{start: w.start.Add(-d), end: w.start}
}

func (w window) fromMs() int64 { return w.start.UnixMilli() }
func (w window) toMs() int64   { return w.end.UnixMilli() }

type windowArgs struct {
	startISO, endISO string
	lookbackMinutes  float64
	defaultLookback  int
}

func resolveWindow(in windowArgs) (window, error) {
	params := map[string]any{}
	if in.startISO != "" {
		params["start_time_iso"] = in.startISO
		if in.endISO == "" {
			params["end_time_iso"] = utils.Now().UTC().Format(time.RFC3339)
		}
	}
	if in.endISO != "" {
		params["end_time_iso"] = in.endISO
	}
	if in.lookbackMinutes > float64(maxLookbackMinutes) {
		return window{}, utils.LookbackAboveMaxError(in.lookbackMinutes, maxLookbackMinutes, "7 days")
	}
	if in.lookbackMinutes != 0 {
		params["lookback_minutes"] = in.lookbackMinutes
	}
	start, end, err := utils.GetTimeRange(params, in.defaultLookback)
	if err != nil {
		return window{}, err
	}
	if !end.After(start) {
		return window{}, errors.New("start_time_iso must be strictly before end_time_iso")
	}
	if end.Sub(start) > maxWindow {
		return window{}, fmt.Errorf("window is %s; RUM tools read at most 7 days, narrow lookback_minutes or the ISO bounds", end.Sub(start).Round(time.Minute))
	}
	return window{start: start, end: end}, nil
}

func requireApp(app string) error {
	if strings.TrimSpace(app) == "" {
		return errors.New("app is required: pass a RUM application name from list_rum_applications")
	}
	return nil
}

type cond = map[string]any

func eq(field, value string) cond  { return cond{"$eq": []any{field, value}} }
func neq(field, value string) cond { return cond{"$neq": []any{field, value}} }
func re(field, pattern string) cond {
	return cond{"$regex": []any{field, pattern}}
}

// rumErrorFilter matches web errors (fingerprint) and mobile non-client error spans.
func rumErrorFilter() cond {
	return cond{"$or": []any{
		neq(fieldErrorFP, ""),
		cond{"$and": []any{
			eq("StatusCode", "STATUS_CODE_ERROR"),
			neq("SpanKind", "SPAN_KIND_CLIENT"),
			neq("SpanName", "View"),
		}},
	}}
}

const (
	mobileFingerprintPrefix = "mobile:"
	// Each split copies the fingerprint into the query, so past this many colons
	// errorIssueFilter matches the fingerprint exactly instead of splitting it.
	maxMobileFingerprintColons = 16
)

// mobileErrorSpans are the native mobile errors: they carry no web
// fingerprint, so get_rum_errors names their issues with mobileFingerprint.
func mobileErrorSpans() []cond {
	return []cond{eq(fieldErrorFP, ""), eq("StatusCode", "STATUS_CODE_ERROR"), neq("SpanKind", "SPAN_KIND_CLIENT"), neq("SpanName", "View")}
}

func mobileFingerprint(typ, spanName string) string {
	return mobileFingerprintPrefix + typ + ":" + spanName
}

// errorIssueFilter keeps the spans of one get_rum_errors issue. A mobile type
// or span name can contain a colon, so every split of the fingerprint is tried.
func errorIssueFilter(fp string) []cond {
	if rest, ok := strings.CutPrefix(fp, mobileFingerprintPrefix); ok && strings.Count(rest, ":") <= maxMobileFingerprintColons {
		var splits []any
		for i := 1; i < len(rest)-1; i++ {
			if rest[i] == ':' {
				splits = append(splits, mobileIssueMatch(rest[:i], rest[i+1:]))
			}
		}
		if len(splits) > 0 {
			native := make([]any, 0, len(mobileErrorSpans())+1)
			for _, c := range mobileErrorSpans() {
				native = append(native, c)
			}
			native = append(native, cond{"$or": splits})
			return []cond{{"$or": []any{eq(fieldErrorFP, fp), cond{"$and": native}}}}
		}
	}
	return []cond{eq(fieldErrorFP, fp)}
}

// mobileIssueMatch inverts how get_rum_errors picks a mobile issue's type:
// exception.type, else error.type, else the span name.
func mobileIssueMatch(typ, spanName string) cond {
	types := []any{
		eq(fieldExceptionType, typ),
		cond{"$and": []any{eq(fieldExceptionType, ""), eq(fieldErrorType, typ)}},
	}
	if typ == spanName {
		types = append(types, cond{"$and": []any{eq(fieldExceptionType, ""), eq(fieldErrorType, "")}})
	}
	return cond{"$and": []any{eq("SpanName", spanName), cond{"$or": types}}}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func scope(app, env string, extra ...cond) []cond {
	conds := []cond{eq(fieldService, app)}
	if env != "" {
		conds = append(conds, eq(fieldEnv, env))
	}
	return append(conds, extra...)
}

func filterStage(conds []cond) map[string]any {
	items := make([]any, len(conds))
	for i, c := range conds {
		items[i] = c
	}
	return map[string]any{"type": "filter", "query": cond{"$and": items}}
}

type agg struct{ fn, field, as string }

func count(as string) agg             { return agg{fn: "$count", as: as} }
func uniq(field, as string) agg       { return agg{fn: "$uniq", field: field, as: as} }
func maxOf(field, as string) agg      { return agg{fn: "$max", field: field, as: as} }
func minOf(field, as string) agg      { return agg{fn: "$min", field: field, as: as} }
func p75(field, as string) agg        { return agg{fn: "$quantile", field: field, as: as} }
func quantile95(field, as string) agg { return agg{fn: "$quantile95", field: field, as: as} }
func avg(field, as string) agg        { return agg{fn: "$avg", field: field, as: as} }

func aggregateStage(groupby map[string]string, aggs ...agg) map[string]any {
	list := make([]any, len(aggs))
	for i, a := range aggs {
		var fn cond
		switch a.fn {
		case "$count":
			fn = cond{"$count": []any{}}
		case "$quantile":
			fn = cond{"$quantile": []any{0.75, a.field}}
		case "$quantile95":
			fn = cond{"$quantile": []any{0.95, a.field}}
		default:
			fn = cond{a.fn: []any{a.field}}
		}
		list[i] = map[string]any{"function": fn, "as": a.as}
	}
	stage := map[string]any{"type": "aggregate", "aggregates": list}
	if len(groupby) > 0 {
		gb := map[string]any{}
		for field, alias := range groupby {
			gb[field] = alias
		}
		stage["groupby"] = gb
	}
	return stage
}

// selectStage keeps the first limit rows, ordered by field descending.
func selectStage(field string, limit int) map[string]any {
	return map[string]any{"type": "select", "order": []any{field}, "limit": limit}
}

// routeRules fold the dynamic parts of a path so pages group by template. The
// replacement uses the trace engine's \N backreferences; each rule runs twice
// because a match consumes the slash the next adjacent segment starts with.
var routeRules = []struct{ pattern, replacement string }{
	{`/(organizations|orgs|accounts|tenants|workspaces|projects|teams|users|customers)/[^/?#]+`, `/\1/:id`},
	{`/([0-9]+|[?]|[0-9a-fA-F]{16,}|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(/|[?#]|$)`, `/:id\2`},
}

// routeTransforms adds the template of src under attributes[as].
func routeTransforms(src, as string) []map[string]any {
	var stages []map[string]any
	field := src
	step := 0
	for _, rule := range routeRules {
		for range 2 {
			step++
			out := fmt.Sprintf("%s_%d", as, step)
			stages = append(stages, map[string]any{"type": "transform", "transforms": []any{
				map[string]any{"function": cond{"$replace_regex": []any{field, rule.pattern, rule.replacement}}, "as": []any{out}},
			}})
			field = "attributes['" + out + "']"
		}
	}
	last := stages[len(stages)-1]["transforms"].([]any)[0].(map[string]any)
	last["as"] = []any{as}
	return stages
}

var goRouteRules = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(routeRules))
	for i, rule := range routeRules {
		out[i] = regexp.MustCompile(rule.pattern)
	}
	return out
}()

var backref = regexp.MustCompile(`\\([0-9])`)

// templateRoute applies routeRules in Go, for values read back from span rows.
func templateRoute(path string) string {
	for i, rule := range routeRules {
		repl := backref.ReplaceAllString(rule.replacement, `$${$1}`)
		for range 2 {
			path = goRouteRules[i].ReplaceAllString(path, repl)
		}
	}
	return path
}

type querier struct {
	api *last9api.Client
}

func newQuerier(client *http.Client, cfg models.Config) querier {
	return querier{api: last9api.NewClient(client, cfg)}
}

func (q querier) run(ctx context.Context, w window, stages ...map[string]any) ([]apitraces.QueryRangeRow, error) {
	return apitraces.QueryRange(ctx, q.api, apitraces.QueryRangeInput{
		Pipeline:         stages,
		Start:            w.start.Unix(),
		End:              w.end.Unix(),
		Limit:            queryRowLimit,
		MaxResponseBytes: maxResponseBytes,
	})
}

// selectedRows decodes select-stage rows, unwrapping dataframe {"metric": ...}
// rows from labeled selects and falling back to raw objects for plain span rows.
func selectedRows(rows []apitraces.QueryRangeRow) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if row.Metric != nil {
			out = append(out, row.Metric)
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(row.Raw, &m); err != nil {
			return nil, fmt.Errorf("decode selected row: %w", err)
		}
		if m != nil {
			out = append(out, m)
		}
	}
	return out, nil
}

// metrics reads aggregate-stage rows; use selectedRows for select stages.
func metrics(rows []apitraces.QueryRangeRow) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if row.Metric != nil {
			out = append(out, row.Metric)
		}
	}
	return out
}

// num reads a finite number from an aggregate row; the engine returns some
// aggregates as strings and NaN for an empty quantile.
func num(m map[string]any, key string) (float64, bool) {
	var f float64
	switch v := m[key].(type) {
	case float64:
		f = v
	case string:
		parsed, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func intOf(m map[string]any, key string) int {
	f, _ := num(m, key)
	return int(f)
}

func round(f float64, places int) float64 {
	p := math.Pow(10, float64(places))
	return math.Round(f*p) / p
}

func changePct(cur, prev float64) *float64 {
	if prev == 0 {
		return nil
	}
	v := round((cur-prev)/prev*100, 1)
	return &v
}

func unixTime(seconds float64) string {
	if seconds <= 0 {
		return ""
	}
	return time.UnixMilli(int64(seconds * 1000)).UTC().Format(time.RFC3339)
}

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }
