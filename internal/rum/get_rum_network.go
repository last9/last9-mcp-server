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
	networkDefaultLimit = 20
	networkMaxLimit     = 100
	networkSampleSpans  = 2000
)

type GetRUMNetworkArgs struct {
	App             string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	Env             string  `json:"env,omitempty" jsonschema:"Exact deployment environment, e.g. production. Default all environments."`
	SortBy          string  `json:"sort_by,omitempty" jsonschema:"Order of endpoints: errors (default), p95, or count"`
	Host            string  `json:"host,omitempty" jsonschema:"Keep requests to this exact host, e.g. api.example.com"`
	Limit           int     `json:"limit,omitempty" jsonschema:"Endpoints to return (default: 20, maximum: 100)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 60, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type endpointStat struct {
	Endpoint      string  `json:"endpoint"`
	Host          string  `json:"host,omitempty"`
	Requests      int     `json:"requests"`
	Errors        int     `json:"errors"`
	ErrorRatePct  float64 `json:"error_rate_pct"`
	P95Ms         float64 `json:"p95_ms"`
	CrossOrigin   bool    `json:"cross_origin"`
	SampleTraceID string  `json:"sample_trace_id,omitempty"`
}

type endpointKey struct{ endpoint, host string }

func NewGetRUMNetworkHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMNetworkArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRUMNetworkArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		sortBy := strings.ToLower(defaultTo(args.SortBy, "errors"))
		if sortBy != "errors" && sortBy != "p95" && sortBy != "count" {
			return nil, nil, fmt.Errorf("sort_by %q is not one of errors, p95, count", args.SortBy)
		}
		limit, err := limitArg(args.Limit, networkDefaultLimit, networkMaxLimit)
		if err != nil {
			return nil, nil, err
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: summaryDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		url := deeplink.NewBuilderForConfig(cfg).BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Env: args.Env})
		stats, warnings, err := newQuerier(client, cfg).endpoints(ctx, args, w)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read RUM network requests: %w", err)
		}
		sortEndpoints(stats, sortBy)
		payload := map[string]any{
			"app": args.App, "env": args.Env, "start": iso(w.start), "end": iso(w.end), "sort_by": sortBy,
			"endpoint_count": len(stats), "endpoints": stats[:min(limit, len(stats))], "url": url,
		}
		if len(warnings) > 0 {
			payload["_warnings"] = warnings
		}
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func sortEndpoints(stats []endpointStat, by string) {
	key := func(s endpointStat) float64 {
		switch by {
		case "p95":
			return s.P95Ms
		case "count":
			return float64(s.Requests)
		}
		return float64(s.Errors)
	}
	sort.SliceStable(stats, func(i, j int) bool {
		if key(stats[i]) != key(stats[j]) {
			return key(stats[i]) > key(stats[j])
		}
		if stats[i].Requests != stats[j].Requests {
			return stats[i].Requests > stats[j].Requests
		}
		if stats[i].Endpoint != stats[j].Endpoint {
			return stats[i].Endpoint < stats[j].Endpoint
		}
		return stats[i].Host < stats[j].Host
	})
}

func (q querier) endpoints(ctx context.Context, args GetRUMNetworkArgs, w window) ([]endpointStat, []string, error) {
	conds := []cond{eq("SpanKind", "SPAN_KIND_CLIENT"), neq(fieldSession, "")}
	if args.Host != "" {
		conds = append(conds, cond{"$or": []any{eq("attributes['net.peer.name']", args.Host), eq(fieldServerAddress, args.Host)}})
	}
	base := filterStage(scope(args.App, args.Env, conds...))
	templated := slices.Concat([]map[string]any{base}, routeTransforms("SpanName", "endpoint"))
	key := map[string]string{"attributes['endpoint']": "endpoint", "attributes['net.peer.name']": "host", fieldServerAddress: "server_addr"}
	flags := map[string]string{"attributes['endpoint']": "endpoint", "attributes['net.peer.name']": "host", fieldServerAddress: "server_addr", "StatusCode": "status", "attributes['l9.correlation.skipped']": "skipped"}
	totalsStages := slices.Concat(templated, []map[string]any{aggregateStage(key, count("n"), quantile95("Duration", "p95"))})
	flagsStages := slices.Concat(templated, []map[string]any{aggregateStage(flags, count("n"))})

	var totals, flagRows, samples []map[string]any
	var totalsErr, flagsErr, samplesErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		r, err := q.run(ctx, w, totalsStages...)
		totals, totalsErr = metrics(r), err
	})
	wg.Go(func() {
		r, err := q.run(ctx, w, flagsStages...)
		flagRows, flagsErr = metrics(r), err
	})
	wg.Go(func() {
		r, err := q.run(ctx, w, base, map[string]any{"type": "select", "limit": networkSampleSpans,
			"labels": map[string]any{"SpanName": "name", "attributes['net.peer.name']": "host", fieldServerAddress: "server_addr", "TraceId": "trace", "Duration": "duration", "StatusCode": "status"}})
		if err != nil {
			samplesErr = err
			return
		}
		samples, samplesErr = selectedRows(r)
	})
	wg.Wait()
	for _, err := range []error{totalsErr, flagsErr} {
		if err != nil {
			return nil, nil, err
		}
	}

	byKey := map[endpointKey]*endpointStat{}
	for _, m := range totals {
		k := endpointKey{str(m, "endpoint"), firstNonEmpty(str(m, "host"), str(m, "server_addr"))}
		stat := &endpointStat{Endpoint: k.endpoint, Host: k.host, Requests: intOf(m, "n")}
		if p, ok := num(m, "p95"); ok {
			stat.P95Ms = round(p/1e6, 1)
		}
		byKey[k] = stat
	}
	for _, m := range flagRows {
		stat := byKey[endpointKey{str(m, "endpoint"), firstNonEmpty(str(m, "host"), str(m, "server_addr"))}]
		if stat == nil {
			continue
		}
		if str(m, "status") == "STATUS_CODE_ERROR" {
			stat.Errors += intOf(m, "n")
		}
		if str(m, "skipped") == "cross_origin" {
			stat.CrossOrigin = true
		}
	}
	var warnings []string
	if samplesErr != nil {
		warnings = append(warnings, fmt.Sprintf("sample_trace_id: %v", samplesErr))
	} else {
		pickSampleTraces(byKey, samples)
	}
	out := make([]endpointStat, 0, len(byKey))
	for _, stat := range byKey {
		if stat.Requests > 0 {
			stat.ErrorRatePct = round(float64(stat.Errors)/float64(stat.Requests)*100, 2)
		}
		out = append(out, *stat)
	}
	return out, warnings, nil
}

// pickSampleTraces gives each endpoint the trace of its slowest failed request
// among the latest spans, or of its slowest request when none failed.
func pickSampleTraces(byKey map[endpointKey]*endpointStat, samples []map[string]any) {
	type pick struct {
		failed bool
		dur    float64
	}
	best := map[endpointKey]pick{}
	for _, m := range samples {
		k := endpointKey{templateRoute(str(m, "name")), firstNonEmpty(str(m, "host"), str(m, "server_addr"))}
		stat := byKey[k]
		if stat == nil || str(m, "trace") == "" {
			continue
		}
		d, _ := num(m, "duration")
		cur := pick{failed: str(m, "status") == "STATUS_CODE_ERROR", dur: d}
		prev, seen := best[k]
		if !seen || (cur.failed && !prev.failed) || (cur.failed == prev.failed && cur.dur > prev.dur) {
			best[k], stat.SampleTraceID = cur, str(m, "trace")
		}
	}
}
