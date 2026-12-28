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

// run queries the caller's window. A metric-scoped lookup that comes back empty over
// the default window is retried once over sparseLookbackMinutes, with a note saying so;
// any other window is never widened.
func (l labelLookup) run(w labelWindow, dsNote string) (*mcp.CallToolResult, any, error) {
	body, err := l.fetch(w.start, w.end)
	var upstreamErr *utils.UpstreamHTTPError
	if errors.As(err, &upstreamErr) {
		return utils.ToolErrorResult(err.Error()), nil, nil
	}
	if err != nil {
		return nil, nil, err
	}

	if !w.isDefault || !isMetricScopedSelector(l.matchQuery) || !l.isEmpty(body) {
		return textResult(body, dsNote), nil, nil
	}

	wide, err := l.fetch(w.end-sparseLookbackMinutes*60, w.end)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, nil, err
	}
	if err != nil {
		return textResult(body, l.emptyNote("retrying over the last 4 days failed: "+err.Error()), dsNote), nil, nil
	}
	if l.isEmpty(wide) {
		return textResult(body, fmt.Sprintf("No %s in the last %d minutes or the last 4 days.", l.noun, utils.DefaultLookbackMinutes), dsNote), nil, nil
	}
	n := resultLen(wide, l.field)
	found := fmt.Sprintf("found %d", n)
	if n < 0 {
		found = "found a non-empty result"
	}
	return textResult(wide, l.emptyNote(found+" over the last 4 days (metric reports sparsely). Showing the wider window."), dsNote), nil, nil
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
