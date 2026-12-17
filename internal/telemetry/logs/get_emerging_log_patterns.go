package logs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	changeNew         = "new"
	changeIncreased   = "increased"
	changeDecreased   = "decreased"
	changeDisappeared = "disappeared"

	comparisonRatePerMinute          = "rate_per_minute"
	comparisonShareOfSample          = "share_of_sample"
	comparisonEstimatedRatePerMinute = "estimated_rate_per_minute"

	defaultEmergingMinCount     = 3
	defaultEmergingChangeFactor = 2.0

	currentPatternWindow  = 0
	baselinePatternWindow = 1
)

var changeRank = map[string]int{changeNew: 0, changeIncreased: 1, changeDecreased: 2, changeDisappeared: 3}

// GetEmergingLogPatternsArgs is the input of the get_emerging_log_patterns tool.
// The embedded scope's time range is the current window.
type GetEmergingLogPatternsArgs struct {
	LogPatternScopeArgs
	BaselineStartTimeISO string   `json:"baseline_start_time_iso,omitempty" jsonschema:"Baseline window start, RFC3339. Set together with baseline_end_time_iso. Default: the window of equal length ending where the current window starts. For same time yesterday, pass that window."`
	BaselineEndTimeISO   string   `json:"baseline_end_time_iso,omitempty" jsonschema:"Baseline window end, RFC3339, at or before the current window start. Set together with baseline_start_time_iso."`
	MinCount             int      `json:"min_count,omitempty" jsonschema:"Minimum lines a pattern needs in the window it grew in (or, for decreases, the baseline) to be reported (default: 3, or sample_size if smaller; maximum: sample_size)"`
	ChangeFactor         *float64 `json:"change_factor,omitempty" jsonschema:"Frequency ratio between windows counted as significant, greater than 1 (default: 2, i.e. doubled or halved)"`
	TopN                 int      `json:"top_n,omitempty" jsonschema:"Changed patterns returned before the rest fold into other (default: 20, maximum: 100)"`
}

// GetEmergingLogPatternsResponse is the output of the get_emerging_log_patterns tool.
type GetEmergingLogPatternsResponse struct {
	Service               string                   `json:"service"`
	Env                   string                   `json:"env,omitempty"`
	Current               LogPatternWindow         `json:"current"`
	Baseline              LogPatternWindow         `json:"baseline"`
	ComparisonBasis       string                   `json:"comparison_basis"`
	Patterns              []EmergingLogPattern     `json:"patterns"`
	UnchangedPatterns     int                      `json:"unchanged_patterns"`
	BelowMinCountPatterns int                      `json:"below_min_count_patterns"`
	Other                 *EmergingLogPatternOther `json:"other,omitempty"`
	Note                  string                   `json:"note,omitempty"`
}

// EmergingLogPattern is a template whose frequency changed between windows.
type EmergingLogPattern struct {
	Template string          `json:"template"`
	Change   string          `json:"change"`
	Ratio    *float64        `json:"ratio,omitempty"`
	Current  LogPatternStats `json:"current"`
	Baseline LogPatternStats `json:"baseline"`
	Sample   string          `json:"sample"`
}

// EmergingLogPatternOther totals the changed patterns that fell below top_n.
type EmergingLogPatternOther struct {
	Patterns      int `json:"patterns"`
	CurrentCount  int `json:"current_count"`
	BaselineCount int `json:"baseline_count"`
}

type emergingThresholds struct {
	minCount     int
	changeFactor float64
	topN         int
}

// EmergingLogPatternsResult holds mined pattern comparisons and resolved search bounds.
type EmergingLogPatternsResult struct {
	Response GetEmergingLogPatternsResponse
	search   serviceLogsSearch
	Start    time.Time
	End      time.Time
}

// QueryEmergingLogPatterns samples baseline/current windows and returns emerging log patterns.
func QueryEmergingLogPatterns(ctx context.Context, client *http.Client, cfg models.Config, args GetEmergingLogPatternsArgs) (EmergingLogPatternsResult, error) {
	scope, err := newLogPatternScope(args.LogPatternScopeArgs)
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}
	thresholds, err := args.thresholds(scope.sampleSize)
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}
	start, end, err := args.timeRange()
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}
	baselineStart, baselineEnd, err := args.baselineRange(start, end)
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}
	if err := scope.resolveIndex(ctx, client, cfg); err != nil {
		return EmergingLogPatternsResult{}, err
	}

	samples, err := scope.sampleWindows(ctx, client, cfg, [][2]time.Time{{start, end}, {baselineStart, baselineEnd}})
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}
	current, baseline := samples[currentPatternWindow].window, samples[baselinePatternWindow].window

	// Current lines go first so a pattern's sample comes from the window
	// being triaged whenever the pattern appears there.
	patterns, err := mineLogPatterns(samples[currentPatternWindow].lines, samples[baselinePatternWindow].lines)
	if err != nil {
		return EmergingLogPatternsResult{}, err
	}

	comparison := newWindowComparison(current, baseline, end.Sub(start), baselineEnd.Sub(baselineStart))
	response := compareLogPatterns(patterns, comparison, thresholds)
	response.Service = scope.service
	response.Env = scope.env
	response.Current = current
	response.Baseline = baseline
	response.Note = emptyBaselineNote(current, baseline)

	return EmergingLogPatternsResult{
		Response: response,
		search:   scope.search(start, end),
		Start:    start,
		End:      end,
	}, nil
}

// NewGetEmergingLogPatternsHandler creates the handler for the get_emerging_log_patterns tool.
func NewGetEmergingLogPatternsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetEmergingLogPatternsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetEmergingLogPatternsArgs) (*mcp.CallToolResult, any, error) {
		result, err := QueryEmergingLogPatterns(ctx, client, cfg, args)
		if err != nil {
			return nil, nil, err
		}

		text, err := json.MarshalIndent(result.Response, "", "  ")
		if err != nil {
			return nil, nil, fmt.Errorf("failed to format response: %w", err)
		}
		return &mcp.CallToolResult{
			Meta:    serviceLogsDeepLink(ctx, client, cfg, result.search),
			Content: []mcp.Content{&mcp.TextContent{Text: string(text)}},
		}, nil, nil
	}
}

// emptyBaselineNote explains why every current pattern is new, reported or not. Only a complete
// baseline sample proves the window had no matching lines; a capped or
// truncated one may have missed them.
func emptyBaselineNote(current, baseline LogPatternWindow) string {
	if baseline.SampledLines > 0 || current.SampledLines == 0 {
		return ""
	}
	if baseline.SampleLimitReached {
		return "Baseline sample is empty but incomplete (sample_limit_reached): the baseline search stopped before returning lines, so new means absent from the baseline sample, not from the baseline window."
	}
	return "Baseline window has no matching lines, so every current pattern is new: those with at least min_count lines are in patterns, the rest are counted in below_min_count_patterns."
}

// thresholds bounds min_count by the sample size: no pattern can count more
// lines than were sampled, so a larger min_count guarantees an empty answer.
func (args GetEmergingLogPatternsArgs) thresholds(sampleSize int) (emergingThresholds, error) {
	minCount, err := boundedPatternLimit("min_count", args.MinCount, min(defaultEmergingMinCount, sampleSize), sampleSize)
	if err != nil {
		if args.MinCount > sampleSize {
			err = fmt.Errorf("%w (min_count cannot exceed sample_size)", err)
		}
		return emergingThresholds{}, err
	}
	topN, err := boundedPatternLimit("top_n", args.TopN, defaultPatternTopN, maxPatternTopN)
	if err != nil {
		return emergingThresholds{}, err
	}
	// A pointer, so an explicit 0 is rejected like 1 rather than read as omitted.
	factor := defaultEmergingChangeFactor
	if args.ChangeFactor != nil {
		factor = *args.ChangeFactor
	}
	if !(factor > 1) || math.IsInf(factor, 0) {
		return emergingThresholds{}, fmt.Errorf("change_factor must be a finite number greater than 1, got %v", factor)
	}
	return emergingThresholds{minCount: minCount, changeFactor: factor, topN: topN}, nil
}

func (args GetEmergingLogPatternsArgs) baselineRange(currentStart, currentEnd time.Time) (time.Time, time.Time, error) {
	startISO, endISO := strings.TrimSpace(args.BaselineStartTimeISO), strings.TrimSpace(args.BaselineEndTimeISO)
	if startISO == "" && endISO == "" {
		return currentStart.Add(-currentEnd.Sub(currentStart)), currentStart, nil
	}
	if startISO == "" || endISO == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("baseline_start_time_iso and baseline_end_time_iso must be set together")
	}
	start, err := utils.ParseToolTimestamp(startISO)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid baseline_start_time_iso: %w", err)
	}
	end, err := utils.ParseToolTimestamp(endISO)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("invalid baseline_end_time_iso: %w", err)
	}
	if !start.Before(end) {
		return time.Time{}, time.Time{}, fmt.Errorf("baseline_start_time_iso must be before baseline_end_time_iso")
	}
	if end.After(currentStart) {
		return time.Time{}, time.Time{}, fmt.Errorf("baseline window must end at or before the current window start (%s)", currentStart.Format(time.RFC3339))
	}
	return start, end, nil
}

// windowComparison normalises counts so windows of different length or
// sampling compare fairly. Each scale divides a sampled count into lines per
// minute across the whole window; shares of the sample are the fallback once a
// capped window's volume is unknown, and compare composition, not rate.
type windowComparison struct {
	basis                       string
	currentScale, baselineScale float64
}

func newWindowComparison(current, baseline LogPatternWindow, currentSpan, baselineSpan time.Duration) windowComparison {
	currentScale, currentEstimated, currentKnown := perMinuteScale(current, currentSpan)
	baselineScale, baselineEstimated, baselineKnown := perMinuteScale(baseline, baselineSpan)
	switch {
	case !currentKnown || !baselineKnown:
		return windowComparison{comparisonShareOfSample, float64(current.SampledLines), float64(baseline.SampledLines)}
	case currentEstimated || baselineEstimated:
		return windowComparison{comparisonEstimatedRatePerMinute, currentScale, baselineScale}
	default:
		return windowComparison{comparisonRatePerMinute, currentScale, baselineScale}
	}
}

// perMinuteScale is what a window's sampled count is divided by to get lines
// per minute. A capped sample is extrapolated to the window's exact total; a
// truncated search's total is only a floor and a zero total cannot be divided
// by, so in both cases that window's volume is unknown.
func perMinuteScale(w LogPatternWindow, span time.Duration) (scale float64, estimated, known bool) {
	switch {
	case !w.SampleLimitReached:
		return span.Minutes(), false, true
	case w.TotalMatchingLines == nil || *w.TotalMatchingLines <= 0 || (w.LogsTruncated != nil && *w.LogsTruncated):
		return 0, false, false
	default:
		return span.Minutes() * float64(w.SampledLines) / float64(*w.TotalMatchingLines), true, true
	}
}

// ratio is the current frequency over the baseline frequency; both counts
// must be non-zero.
func (c windowComparison) ratio(current, baseline int) float64 {
	return (float64(current) * c.baselineScale) / (float64(baseline) * c.currentScale)
}

func compareLogPatterns(patterns []*logPattern, comparison windowComparison, thresholds emergingThresholds) GetEmergingLogPatternsResponse {
	response := GetEmergingLogPatternsResponse{ComparisonBasis: comparison.basis, Patterns: []EmergingLogPattern{}}
	for _, p := range patterns {
		current, baseline := p.stats(currentPatternWindow), p.stats(baselinePatternWindow)
		change, ratio := classifyPatternChange(current.Count, baseline.Count, comparison, thresholds.changeFactor)
		switch {
		case change == "":
			response.UnchangedPatterns++
			continue
		case !meetsMinCount(change, current.Count, baseline.Count, thresholds.minCount):
			response.BelowMinCountPatterns++
			continue
		}
		response.Patterns = append(response.Patterns, EmergingLogPattern{
			Template: p.template(), Change: change, Ratio: ratio, Current: current, Baseline: baseline, Sample: p.sample,
		})
	}

	top, rest := rankLogPatterns(response.Patterns, thresholds.topN,
		func(p EmergingLogPattern) string { return p.Template },
		func(a, b EmergingLogPattern) int {
			return cmp.Or(
				cmp.Compare(changeRank[a.Change], changeRank[b.Change]),
				cmp.Compare(max(b.Current.Count, b.Baseline.Count), max(a.Current.Count, a.Baseline.Count)),
			)
		})
	response.Patterns = top
	if len(rest) > 0 {
		response.Other = &EmergingLogPatternOther{Patterns: len(rest)}
		for _, p := range rest {
			response.Other.CurrentCount += p.Current.Count
			response.Other.BaselineCount += p.Baseline.Count
		}
	}
	return response
}

// classifyPatternChange names the direction of a pattern's change, ignoring
// min_count so callers can tell a stable pattern from a change too small to report.
func classifyPatternChange(current, baseline int, comparison windowComparison, changeFactor float64) (string, *float64) {
	switch {
	case baseline == 0:
		return changeNew, nil
	case current == 0:
		return changeDisappeared, nil
	}
	ratio := comparison.ratio(current, baseline)
	rounded := math.Round(ratio*100) / 100
	switch {
	case ratio >= changeFactor:
		return changeIncreased, &rounded
	case ratio*changeFactor <= 1:
		return changeDecreased, &rounded
	default:
		return "", nil
	}
}

// meetsMinCount checks the window a change is measured in: where the pattern
// grew, or the baseline it shrank from.
func meetsMinCount(change string, current, baseline, minCount int) bool {
	if change == changeNew || change == changeIncreased {
		return current >= minCount
	}
	return baseline >= minCount
}
