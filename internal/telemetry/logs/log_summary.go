package logs

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	logResponseModeSummary = "summary"
	logResponseModeRaw     = "raw"

	// Results at or under this many lines are cheaper to read raw than summarized.
	maxRawLinesInSummaryMode = 20
	maxSummaryChars          = 4000
	maxSummaryPatterns       = 8
	maxSummaryPatternSamples = 2
	maxSummaryTextRunes      = 160
	summaryHistogramBuckets  = 10
	// Severity text is free-form in OTel; six labels fit its standard levels.
	maxSummarySeverities    = 6
	maxSummarySeverityRunes = 32
)

type logSummary struct {
	LinesSummarized   int                      `json:"lines_summarized"`
	Truncated         bool                     `json:"truncated,omitempty"`
	SeverityCounts    map[string]int           `json:"severity_counts"`
	OtherSeverities   *logSummarySeverityOther `json:"other_severities,omitempty"`
	FirstTimestamp    string                   `json:"first_time,omitempty"`
	LastTimestamp     string                   `json:"last_time,omitempty"`
	Histogram         logSummaryHistogram      `json:"histogram"`
	Patterns          []logSummaryPattern      `json:"patterns"`
	Other             *logSummaryOther         `json:"other,omitempty"`
	DroppedFields     []string                 `json:"dropped_fields,omitempty"`
	Hint              string                   `json:"hint"`
	MatchedTermCounts map[string]int           `json:"matched_term_counts,omitempty"`
}

type logSummarySeverityOther struct {
	Labels int `json:"labels"`
	Lines  int `json:"lines"`
}

type logSummaryHistogram struct {
	Start         string `json:"start"`
	BucketSeconds int64  `json:"bucket_seconds"`
	Counts        []int  `json:"counts"`
}

type logSummaryPattern struct {
	Template string             `json:"template"`
	Count    int                `json:"count"`
	Samples  []logSummarySample `json:"samples"`
}

type logSummarySample struct {
	Time string `json:"time"`
	Text string `json:"text"`
}

type logSummaryOther struct {
	Patterns int `json:"patterns"`
	Lines    int `json:"lines"`
}

const (
	logSummaryHint          = `Summary of the returned lines. Pass response_mode "raw" for the lines themselves; narrow the filter to drill into one pattern.`
	logSummaryTruncatedHint = `Summary of the newest returned lines only, not the whole window; the histogram spans first to last line. Narrow the filter or window for full counts; pass response_mode "raw" for the lines.`
)

func validateLogResponseMode(mode string) error {
	switch mode {
	case "", logResponseModeSummary, logResponseModeRaw:
		return nil
	default:
		return fmt.Errorf("response_mode must be %q or %q, got %q", logResponseModeSummary, logResponseModeRaw, mode)
	}
}

func summaryModeNeedsRawSize(kind string, lines int) bool {
	return kind == "streams" && lines <= maxRawLinesInSummaryMode
}

func summarizeLogResult(result map[string]interface{}, startMs, endMs int64, truncated bool) map[string]interface{} {
	return summarizeLogResultForWire(result, logSummaryScope{
		startMs: startMs, endMs: endMs, truncated: truncated,
	})
}

func summarizeLogResultForWire(result map[string]interface{}, scope logSummaryScope) map[string]interface{} {
	kind, _, err := extractResultItems(result)
	if err != nil || kind != "streams" {
		return result
	}
	projection, _ := compileLogProjection(scope.messageField, nil)
	entries := parseServiceLogEntries(map[string]any{"data": result["data"]}, "", projection)
	retained := make(map[string]interface{}, len(result))
	for key, value := range result {
		if key != "data" {
			retained[key] = value
		}
	}
	if hint := messageFieldHint(entries); hint != "" {
		retained["message_field_hint"] = hint
	}
	if summarized, ok := summarizeLogEntries(retained, entries, scope); ok {
		return summarized
	}
	return result
}

type logSummaryScope struct {
	startMs, endMs      int64
	truncated           bool
	unfiltered          bool
	matchedTermCounts   map[string]int
	rawResultOverBudget bool
	messageField        string
}

type metadataKeySize struct {
	key       string
	flatSize  int
	memberLen int
}

// retainedMetadataSizes caches each retained key's exact formatJSON member
// bytes; exact is false when a value fails to marshal and sizes are unknown.
type retainedMetadataSizes struct {
	keys        []metadataKeySize
	memberBytes int
	exact       bool
}

// jsonMemberBytes returns len(formatJSON(val)) and the length of its compact
// `"key":value` object member.
func jsonMemberBytes(key string, val any) (valLen, memberLen int, ok bool) {
	keyLen, err := compactJSONBytes(key)
	if err != nil {
		return 0, 0, false
	}
	valLen, err = compactJSONBytes(val)
	if err != nil {
		return 0, 0, false
	}
	return valLen, keyLen + 1 + valLen, true
}

func summarizeLogEntries(retained map[string]interface{}, entries []LogEntry, scope logSummaryScope) (map[string]interface{}, bool) {
	if len(entries) <= maxRawLinesInSummaryMode && !scope.rawResultOverBudget {
		return nil, false
	}
	patterns, err := mineLogPatterns(entries)
	if err != nil {
		return nil, false
	}

	ranked, _ := rankLogPatterns(slices.Clone(patterns), len(patterns), (*logPattern).template, func(a, b *logPattern) int {
		return cmp.Compare(b.windows[0].count, a.windows[0].count)
	})
	summarized := retained
	sizes := measureRetainedMetadata(summarized)
	base := newLogSummary(entries, scope)
	for topN, samples := maxSummaryPatterns, maxSummaryPatternSamples; ; {
		summary := base.withRankedPatterns(ranked, topN, samples)
		summarized["summary"] = summary
		if summaryWithinBudget(summarized, summary, sizes) {
			return summarized, true
		}
		if topN == 1 && samples == 0 {
			if base.MatchedTermCounts != nil {
				base.MatchedTermCounts = nil
				base.DroppedFields = append(base.DroppedFields, "matched_term_counts")
				continue
			}
			return dropLargestMetadataCached(summarized, summary, sizes), true
		}
		if samples > 1 || topN == 1 {
			samples--
		} else {
			topN--
		}
	}
}

func measureRetainedMetadata(summarized map[string]interface{}) retainedMetadataSizes {
	sizes := retainedMetadataSizes{keys: make([]metadataKeySize, 0, len(summarized)), exact: true}
	for key, val := range summarized {
		if key == "summary" {
			continue
		}
		valLen, memberLen, ok := jsonMemberBytes(key, val)
		if !ok {
			return retainedMetadataSizes{}
		}
		sizes.keys = append(sizes.keys, metadataKeySize{key: key, flatSize: valLen, memberLen: memberLen})
		// Every retained member is followed by a comma: "summary" is always present.
		sizes.memberBytes += memberLen + 1
	}
	return sizes
}

// summarizedJSONBytes returns len(formatJSON(summarized)) from cached member
// sizes: braces around the retained members and the summary member.
func summarizedJSONBytes(sizes retainedMetadataSizes, summary logSummary) (int, bool) {
	_, summaryLen, ok := jsonMemberBytes("summary", summary)
	if !ok {
		return 0, false
	}
	return 2 + sizes.memberBytes + summaryLen, true
}

func summaryWithinBudget(summarized map[string]interface{}, summary logSummary, sizes retainedMetadataSizes) bool {
	if sizes.exact {
		if size, ok := summarizedJSONBytes(sizes, summary); ok {
			return size <= maxSummaryChars
		}
	}
	return len(formatJSON(summarized)) <= maxSummaryChars
}

// dropLargestMetadata removes retained top-level keys, largest first, until
// the result fits; the summary names each one so the caller can ask for raw.
func dropLargestMetadata(summarized map[string]interface{}, summary logSummary) map[string]interface{} {
	return dropLargestMetadataCached(summarized, summary, measureRetainedMetadata(summarized))
}

func dropLargestMetadataCached(summarized map[string]interface{}, summary logSummary, sizes retainedMetadataSizes) map[string]interface{} {
	if !sizes.exact {
		keys := slices.DeleteFunc(slices.Collect(maps.Keys(summarized)), func(key string) bool { return key == "summary" })
		sizes := make(map[string]int, len(keys))
		for _, key := range keys {
			sizes[key] = len(formatJSON(summarized[key]))
		}
		slices.SortFunc(keys, func(a, b string) int { return cmp.Or(cmp.Compare(sizes[b], sizes[a]), strings.Compare(a, b)) })
		for _, key := range keys {
			if len(formatJSON(summarized)) <= maxSummaryChars {
				break
			}
			delete(summarized, key)
			summary.DroppedFields = append(summary.DroppedFields, key)
			summarized["summary"] = summary
		}
		return summarized
	}
	slices.SortFunc(sizes.keys, func(a, b metadataKeySize) int {
		return cmp.Or(cmp.Compare(b.flatSize, a.flatSize), strings.Compare(a.key, b.key))
	})
	for _, item := range sizes.keys {
		if summaryWithinBudget(summarized, summary, sizes) {
			break
		}
		delete(summarized, item.key)
		sizes.memberBytes -= item.memberLen + 1
		summary.DroppedFields = append(summary.DroppedFields, item.key)
		summarized["summary"] = summary
	}
	return summarized
}

// newLogSummary buckets a truncated result over its own lines: they are only
// the newest of the window, so window-wide buckets would show a false spike.
func newLogSummary(entries []LogEntry, scope logSummaryScope) logSummary {
	startMs, endMs := scope.startMs, scope.endMs
	summary := logSummary{
		LinesSummarized:   len(entries),
		Truncated:         scope.truncated,
		Hint:              logSummaryHint,
		MatchedTermCounts: scope.matchedTermCounts,
	}
	if scope.truncated {
		summary.Hint = logSummaryTruncatedHint
	}
	if scope.unfiltered {
		summary.Hint += " " + unfilteredServiceLogsHint
	}
	severityCounts := map[string]int{}
	var timestamps []time.Time
	for _, entry := range entries {
		severity := strings.TrimSpace(entry.Severity)
		if severity == "" {
			severity = unknownPatternSeverity
		}
		severityCounts[severity]++

		if ts, err := time.Parse(time.RFC3339Nano, entry.Timestamp); err == nil {
			timestamps = append(timestamps, ts)
		}
	}
	summary.SeverityCounts, summary.OtherSeverities = boundSeverityCounts(severityCounts)

	if len(timestamps) > 0 {
		first, last := slices.MinFunc(timestamps, time.Time.Compare), slices.MaxFunc(timestamps, time.Time.Compare)
		summary.FirstTimestamp = first.UTC().Format(time.RFC3339)
		summary.LastTimestamp = last.UTC().Format(time.RFC3339)
		if scope.truncated {
			startMs, endMs = first.Truncate(time.Second).UnixMilli(), last.UnixMilli()
		}
	}
	summary.Histogram = newLogSummaryHistogram(startMs, endMs)
	for _, ts := range timestamps {
		summary.Histogram.record(ts, startMs)
	}
	return summary
}

// boundSeverityCounts keeps the busiest severities under shortened names. A
// severity whose shortened name a busier one already holds goes to the
// remainder, so no kept count merges distinct severities.
func boundSeverityCounts(counts map[string]int) (map[string]int, *logSummarySeverityOther) {
	labels := slices.Collect(maps.Keys(counts))
	slices.SortFunc(labels, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), strings.Compare(a, b)) })
	kept := make(map[string]int, min(len(labels), maxSummarySeverities))
	var other *logSummarySeverityOther
	for _, label := range labels {
		name := truncateMiddleRunes(label, maxSummarySeverityRunes)
		if _, taken := kept[name]; !taken && len(kept) < maxSummarySeverities {
			kept[name] = counts[label]
			continue
		}
		if other == nil {
			other = &logSummarySeverityOther{}
		}
		other.Labels++
		other.Lines += counts[label]
	}
	return kept, other
}

func newLogSummaryHistogram(startMs, endMs int64) logSummaryHistogram {
	// Round up so the buckets cover the span; rounding down overfills the last.
	spanSeconds := (endMs - startMs + 999) / 1000
	bucketSeconds := max((spanSeconds+summaryHistogramBuckets-1)/summaryHistogramBuckets, 1)
	return logSummaryHistogram{
		Start:         time.UnixMilli(startMs).UTC().Format(time.RFC3339),
		BucketSeconds: bucketSeconds,
		Counts:        make([]int, summaryHistogramBuckets),
	}
}

// record clamps into the edge buckets: timestamps are second-resolution and
// the window's end is inclusive, so a line can sit just past the last bucket.
func (h *logSummaryHistogram) record(ts time.Time, startMs int64) {
	bucket := (ts.UnixMilli() - startMs) / 1000 / h.BucketSeconds
	h.Counts[min(max(bucket, 0), int64(len(h.Counts)-1))]++
}

func (s logSummary) withRankedPatterns(ranked []*logPattern, topN, samples int) logSummary {
	cut := min(topN, len(ranked))
	top, rest := ranked[:cut], ranked[cut:]
	s.Patterns = make([]logSummaryPattern, 0, len(top))
	for _, p := range top {
		s.Patterns = append(s.Patterns, logSummaryPattern{
			Template: truncateRunes(p.template(), maxSummaryTextRunes),
			Count:    p.windows[0].count,
			Samples:  summarySamples(p.samples, p.sampleTimes, samples),
		})
	}
	if len(rest) > 0 {
		s.Other = &logSummaryOther{Patterns: len(rest)}
		for _, p := range rest {
			s.Other.Lines += p.windows[0].count
		}
	}
	return s
}

func summarySamples(samples, sampleTimes []string, n int) []logSummarySample {
	limit := min(n, len(samples))
	out := make([]logSummarySample, 0, limit)
	for i, sample := range samples[:limit] {
		timestamp := ""
		if i < len(sampleTimes) {
			timestamp = sampleTimes[i]
		}
		out = append(out, logSummarySample{Time: timestamp, Text: truncateRunes(sample, maxSummaryTextRunes)})
	}
	return out
}

func truncateRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit-1]) + "…"
}

// truncateMiddleRunes keeps both ends: custom severities often share a
// namespace prefix and differ only in their trailing level.
func truncateMiddleRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	head := (limit - 1) / 2
	return string(runes[:head]) + "…" + string(runes[len(runes)-(limit-1-head):])
}
