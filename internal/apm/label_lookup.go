package apm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sparseLookbackMinutes bounds the single retry of an empty metric-scoped label lookup;
// four days covers metrics that report once a day (e.g. CloudWatch S3 storage metrics).
const sparseLookbackMinutes = 4 * 24 * 60

var (
	namedSelector     = regexp.MustCompile(`^\s*[a-zA-Z_:][a-zA-Z0-9_:]*\s*(\{[^{}]*\})?\s*$`)
	bareSelector      = regexp.MustCompile(`^\s*\{[^{}]*\}\s*$`)
	nameEqualsMatcher = regexp.MustCompile("__name__\\s*=\\s*[\"'`]")
)

// isMetricScopedSelector reports whether query is a single series selector naming one
// metric, by name or an equality __name__ matcher. Only then is an empty result worth widening.
func isMetricScopedSelector(query string) bool {
	return namedSelector.MatchString(query) ||
		(bareSelector.MatchString(query) && nameEqualsMatcher.MatchString(query))
}

// labelLookup is one prometheus_labels or prometheus_label_values call; fetch runs it over [start, end].
// field names the key the API wraps its list in (e.g. {"labels":[...]}); empty means a bare array.
type labelLookup struct {
	noun         string
	field        string
	implicitItem string // returned even for a window with no samples, so a list of only it is empty
	matchQuery   string
	fetch        func(start, end int64) ([]byte, error)
}

// labelWindow is the caller's resolved time range; isDefault marks the default lookback,
// whether the caller left it unset or passed it explicitly.
type labelWindow struct {
	start, end int64
	isDefault  bool
}

func resolveLabelWindow(startTimeISO, endTimeISO string, lookbackMinutes float64) (labelWindow, error) {
	start, end, err := resolveTimeRange(startTimeISO, endTimeISO, lookbackMinutes)
	if err != nil {
		return labelWindow{}, err
	}
	if start >= end {
		return labelWindow{}, fmt.Errorf("end_time_iso must be after start_time_iso")
	}
	// Agents usually send lookback_minutes=60 explicitly; it must not turn the sparse retry off.
	isDefault := startTimeISO == "" && endTimeISO == "" &&
		(lookbackMinutes == 0 || lookbackMinutes == utils.DefaultLookbackMinutes)
	return labelWindow{start: start, end: end, isDefault: isDefault}, nil
}

// labelOutcome is a finished label lookup: the shown result, the window its payload
// covers, and whether that payload proves emptiness there. Failed, null or partial
// responses never do, so name resolution cannot hide a failure behind another metric.
type labelOutcome struct {
	result        *mcp.CallToolResult
	window        labelWindow
	verifiedEmpty bool
}

// run queries the caller's window. A metric-scoped lookup that comes back empty over
// the default window is retried once over sparseLookbackMinutes, with a note saying so;
// any other window is never widened.
func (l labelLookup) run(w labelWindow, dsNote string) (labelOutcome, error) {
	body, err := l.fetch(w.start, w.end)
	var upstreamErr *utils.UpstreamHTTPError
	if errors.As(err, &upstreamErr) {
		return labelOutcome{result: utils.ToolErrorResult(err.Error()), window: w}, nil
	}
	if err != nil {
		return labelOutcome{}, err
	}

	if !w.isDefault || !isMetricScopedSelector(l.matchQuery) || !l.isEmpty(body) {
		return labelOutcome{result: textResult(body, dsNote), window: w, verifiedEmpty: emptyLabelBody(body, l.field)}, nil
	}

	wideWindow := labelWindow{start: w.end - sparseLookbackMinutes*60, end: w.end}
	wide, err := l.fetch(wideWindow.start, wideWindow.end)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return labelOutcome{}, err
	}
	if err != nil {
		return labelOutcome{result: textResult(body, l.emptyNote("retrying over the last 4 days failed: "+err.Error()), dsNote), window: wideWindow}, nil
	}
	if l.isEmpty(wide) {
		note := fmt.Sprintf("No %s in the last %d minutes or the last 4 days.", l.noun, utils.DefaultLookbackMinutes)
		verified := emptyLabelBody(body, l.field) && emptyLabelBody(wide, l.field)
		return labelOutcome{result: textResult(body, note, dsNote), window: wideWindow, verifiedEmpty: verified}, nil
	}
	n := resultLen(wide, l.field)
	found := fmt.Sprintf("found %d", n)
	if n < 0 {
		found = "found a non-empty result"
	}
	return labelOutcome{result: textResult(wide, l.emptyNote(found+" over the last 4 days (metric reports sparsely). Showing the wider window."), dsNote), window: wideWindow}, nil
}

func (l labelLookup) isEmpty(body []byte) bool {
	items, ok := resultItems(body, l.field)
	if !ok || len(items) > 1 {
		return false
	}
	if len(items) == 0 {
		return true
	}
	var only string
	return l.implicitItem != "" && json.Unmarshal(items[0], &only) == nil && only == l.implicitItem
}

func (l labelLookup) emptyNote(outcome string) string {
	return fmt.Sprintf("No %s in the last %d minutes; %s", l.noun, utils.DefaultLookbackMinutes, outcome)
}

// resultLen returns the length of the list in body, a JSON array or an object holding
// it under field, 0 for null, and -1 for anything else, so an unexpected shape is
// never mistaken for an empty result.
func resultLen(body []byte, field string) int {
	items, ok := resultItems(body, field)
	if !ok {
		return -1
	}
	return len(items)
}

func resultItems(body []byte, field string) ([]json.RawMessage, bool) {
	if items, ok := jsonArray(body); ok || field == "" {
		return items, ok
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, false
	}
	return jsonArray(envelope[field]) // a missing field is nil, which fails to decode
}

func jsonArray(body []byte) ([]json.RawMessage, bool) {
	var items []json.RawMessage
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, false
	}
	return items, true
}

func textResult(body []byte, notes ...string) *mcp.CallToolResult {
	content := []mcp.Content{&mcp.TextContent{Text: string(body)}}
	for _, n := range notes {
		if n != "" {
			content = append(content, &mcp.TextContent{Text: n})
		}
	}
	return &mcp.CallToolResult{Content: content}
}
