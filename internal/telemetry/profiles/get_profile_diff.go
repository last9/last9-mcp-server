package profiles

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetProfileDiffArgs struct {
	Service                string `json:"service" jsonschema:"(Required) Service name"`
	ProfileType            string `json:"profile_type,omitempty" jsonschema:"cpu (default), alloc, wall, lock or heap"`
	Env                    string `json:"env,omitempty" jsonschema:"deployment.environment.name"`
	Cluster                string `json:"cluster,omitempty" jsonschema:"k8s.cluster.name"`
	Namespace              string `json:"namespace,omitempty" jsonschema:"k8s.namespace.name"`
	Runtime                string `json:"runtime,omitempty" jsonschema:"telemetry.sdk.language"`
	Region                 string `json:"region,omitempty" jsonschema:"Omit for configured datasource region"`
	BaselineStartTimeISO   string `json:"baseline_start_time_iso" jsonschema:"(Required) RFC3339"`
	BaselineEndTimeISO     string `json:"baseline_end_time_iso" jsonschema:"(Required) RFC3339"`
	ComparisonStartTimeISO string `json:"comparison_start_time_iso" jsonschema:"(Required) RFC3339"`
	ComparisonEndTimeISO   string `json:"comparison_end_time_iso" jsonschema:"(Required) RFC3339"`
	TopN                   int    `json:"top_n,omitempty" jsonschema:"Default 10, max 50"`
}

type DiffFunction struct {
	Name           string  `json:"name"`
	BaselineSelf   float64 `json:"baseline_self"`
	ComparisonSelf float64 `json:"comparison_self"`
	DeltaSelf      float64 `json:"delta_self"`
	BaselinePct    float64 `json:"baseline_pct"`
	ComparisonPct  float64 `json:"comparison_pct"`
	DeltaPct       float64 `json:"delta_pct"`
}

func NewGetProfileDiffHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetProfileDiffArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetProfileDiffArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.Service) == "" {
			return nil, nil, fmt.Errorf("service is required")
		}
		baseStart, baseEnd, err := resolveDiffWindow("baseline", args.BaselineStartTimeISO, args.BaselineEndTimeISO)
		if err != nil {
			return nil, nil, err
		}
		compStart, compEnd, err := resolveDiffWindow("comparison", args.ComparisonStartTimeISO, args.ComparisonEndTimeISO)
		if err != nil {
			return nil, nil, err
		}

		topN := args.TopN
		if topN <= 0 {
			topN = 10
		}
		if topN > 50 {
			topN = 50
		}

		filters, err := filtersFromArgs(args.Service, args.Env, args.Cluster, args.Namespace, args.Runtime, args.ProfileType)
		if err != nil {
			return nil, nil, err
		}

		rowLimit := DefaultFlamegraphRowLimit
		pipeline := flamegraphPipeline(filters, rowLimit)

		queryCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		var (
			baseRows, compRows []map[string]any
			failOnce           sync.Once
			failedWindow       string
			failErr            error
			wg                 sync.WaitGroup
		)
		// Record the first failure before cancelling: the sibling then fails
		// with context canceled, which must not mask the actionable error.
		fail := func(window string, err error) {
			failOnce.Do(func() {
				failedWindow, failErr = window, err
				cancel()
			})
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			var err error
			if baseRows, err = runQueryRange(queryCtx, client, cfg, pipeline, baseStart, baseEnd, rowLimit, args.Region); err != nil {
				fail("baseline", err)
			}
		}()
		go func() {
			defer wg.Done()
			var err error
			if compRows, err = runQueryRange(queryCtx, client, cfg, pipeline, compStart, compEnd, rowLimit, args.Region); err != nil {
				fail("comparison", err)
			}
		}()
		wg.Wait()

		if failErr != nil {
			return utils.ToolErrorResult(fmt.Sprintf("failed to fetch %s profile: %v", failedWindow, failErr)), nil, nil
		}

		baseFns := FoldToTopFunctions(mapFlamegraphRows(baseRows))
		compFns := FoldToTopFunctions(mapFlamegraphRows(compRows))
		baseTotal := getProfileTotalSamples(baseFns)
		compTotal := getProfileTotalSamples(compFns)

		// Shares are undefined for a window without samples; diffing against
		// one would report every function as a 100 pp shift.
		noData := emptyDiffWindows(baseTotal, compTotal)
		diffs := []DiffFunction{}
		var summary string
		if len(noData) > 0 {
			summary = fmt.Sprintf("No %s profile samples found for %q in the %s; shares can't be compared.", filters.ProfileType, filters.Service, describeWindows(noData))
		} else {
			diffs = computeFunctionDiffs(baseFns, compFns, topN)
			summary = buildDiffSummaryText(filters.Service, string(filters.ProfileType), diffs, baseTotal, compTotal)
		}
		// A window at the row limit omitted stacks, so its shares and the
		// ranking cover only what was returned.
		truncated := truncatedDiffWindows(len(baseRows), len(compRows), rowLimit)
		if len(truncated) > 0 {
			summary += fmt.Sprintf(" Partial data: the %s hit the %d-stack limit, so percentages cover only returned stacks and the ranking may be off. Narrow the time range or add filters.", describeWindows(truncated), rowLimit)
		}

		response := map[string]any{
			"service":          filters.Service,
			"profile_type":     string(filters.ProfileType),
			"baseline_start":   baseStart.UTC().Format(time.RFC3339),
			"baseline_end":     baseEnd.UTC().Format(time.RFC3339),
			"comparison_start": compStart.UTC().Format(time.RFC3339),
			"comparison_end":   compEnd.UTC().Format(time.RFC3339),
			"baseline_total":   baseTotal,
			"comparison_total": compTotal,
			"truncated":        len(truncated) > 0,
			"summary":          summary,
			"functions":        diffs,
		}
		if len(noData) > 0 {
			response["no_data_windows"] = noData
		}
		if len(truncated) > 0 {
			response["truncated_windows"] = truncated
		}
		result, err := jsonResult(response)
		return withProfilesLink(result, cfg, profilesLinkInput{Start: compStart, End: compEnd, Filters: filters, RawProfileType: args.ProfileType, Tab: profileTabTopFunctions}), nil, err
	}
}

func resolveDiffWindow(label, startISO, endISO string) (time.Time, time.Time, error) {
	if strings.TrimSpace(startISO) == "" || strings.TrimSpace(endISO) == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("%s_start_time_iso and %s_end_time_iso are required", label, label)
	}
	// Parse here rather than via utils.GetTimeRange: its errors name the
	// generic start_time_iso/end_time_iso, not which window is wrong.
	start, err := parseDiffTimestamp(label+"_start_time_iso", startISO)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	end, err := parseDiffTimestamp(label+"_end_time_iso", endISO)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if start.After(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("%s window: %s_start_time_iso must be before %s_end_time_iso; swap the timestamps", label, label, label)
	}
	return start, end, nil
}

func parseDiffTimestamp(argName, value string) (time.Time, error) {
	t, err := utils.ParseToolTimestamp(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid %s %q; use RFC3339 like 2026-02-09T15:04:05Z", argName, value)
	}
	return t, nil
}

func computeFunctionDiffs(baseFns, compFns []TopFunction, topN int) []DiffFunction {
	byName := make(map[string]*DiffFunction, len(baseFns)+len(compFns))
	for _, fn := range baseFns {
		byName[fn.Name] = &DiffFunction{
			Name:         fn.Name,
			BaselineSelf: fn.SelfSamples,
			BaselinePct:  fn.SelfPercent,
		}
	}
	for _, fn := range compFns {
		entry, ok := byName[fn.Name]
		if !ok {
			entry = &DiffFunction{Name: fn.Name}
			byName[fn.Name] = entry
		}
		entry.ComparisonSelf = fn.SelfSamples
		entry.ComparisonPct = fn.SelfPercent
	}

	out := make([]DiffFunction, 0, len(byName))
	for _, entry := range byName {
		entry.DeltaSelf = entry.ComparisonSelf - entry.BaselineSelf
		entry.DeltaPct = entry.ComparisonPct - entry.BaselinePct
		out = append(out, *entry)
	}

	sort.Slice(out, func(i, j int) bool {
		pi := math.Abs(out[i].DeltaPct)
		pj := math.Abs(out[j].DeltaPct)
		if pi != pj {
			return pi > pj
		}
		si := math.Abs(out[i].DeltaSelf)
		sj := math.Abs(out[j].DeltaSelf)
		if si != sj {
			return si > sj
		}
		return out[i].Name < out[j].Name
	})

	if topN > 0 && len(out) > topN {
		out = out[:topN]
	}
	return out
}

func emptyDiffWindows(baseTotal, compTotal float64) []string {
	var windows []string
	if baseTotal <= 0 {
		windows = append(windows, "baseline")
	}
	if compTotal <= 0 {
		windows = append(windows, "comparison")
	}
	return windows
}

func truncatedDiffWindows(baseRows, compRows, rowLimit int) []string {
	var windows []string
	if baseRows >= rowLimit {
		windows = append(windows, "baseline")
	}
	if compRows >= rowLimit {
		windows = append(windows, "comparison")
	}
	return windows
}

func describeWindows(windows []string) string {
	if len(windows) == 1 {
		return windows[0] + " window"
	}
	return strings.Join(windows, " and ") + " windows"
}

// buildDiffSummaryText expects diffs from two windows that both have samples.
func buildDiffSummaryText(service, profileType string, diffs []DiffFunction, baseTotal, compTotal float64) string {
	top := diffs[0]
	direction := "increased"
	if top.DeltaPct < 0 {
		direction = "decreased"
	}
	return fmt.Sprintf(
		"Largest %s shift for %s: %s %s by %.1f pp (%.1f%% -> %.1f%%; totals %.0f -> %.0f).",
		profileType,
		service,
		top.Name,
		direction,
		math.Abs(top.DeltaPct),
		top.BaselinePct,
		top.ComparisonPct,
		baseTotal,
		compTotal,
	)
}
