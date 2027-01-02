package main

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	minEpochSeconds   = 1_000_000_000 // 2001-09-09T01:46:40Z
	maxEpochSeconds   = 4_102_444_800 // 2100-01-01T00:00:00Z
	maxTimestampDepth = 64
	rfc3339MicrosUTC  = "2006-01-02T15:04:05.000000Z"
	rfc3339SecondsUTC = "2006-01-02T15:04:05Z"

	// Tools cap output before this wrapper runs, so sidecars are added only
	// while the result fits the tightest tool budget (logs, 32,000 bytes),
	// less room for the resultType and server-info meta the SDK adds later.
	maxTimestampISOResultBytes = 32_000
	sdkResultOverheadBytes     = 256
)

var timestampFieldISOKeys = map[string]string{
	"timestamp":  "timestamp_iso",
	"created_at": "created_at_iso",
	"updated_at": "updated_at_iso",
	"started_at": "started_at_iso",
	"ended_at":   "ended_at_iso",
	"first_seen": "first_seen_iso",
	"last_seen":  "last_seen_iso",
	"from":       "from_iso",
	"to":         "to_iso",
}

// withTimestampISO enriches JSON TextContent across all tools (direct MCP and
// Code Mode) with verified RFC3339 UTC sidecars while preserving raw epochs and
// leaving StructuredContent untouched.
func withTimestampISO[In, Out any](handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		result, out, err := handler(ctx, req, in)
		if err != nil || result == nil || result.IsError {
			return result, out, err
		}
		originals := make(map[*mcp.TextContent]string)
		for _, content := range result.Content {
			tc, ok := content.(*mcp.TextContent)
			if !ok || tc == nil {
				continue
			}
			if updated := attachTimestampISO(tc.Text); updated != tc.Text {
				originals[tc] = tc.Text
				tc.Text = updated
			}
		}
		if len(originals) > 0 && !fitsTimestampISOBudget(result) {
			for tc, text := range originals {
				tc.Text = text
			}
		}
		return result, out, nil
	}
}

func fitsTimestampISOBudget(result *mcp.CallToolResult) bool {
	encoded, err := json.Marshal(result)
	return err == nil && len(encoded)+sdkResultOverheadBytes <= maxTimestampISOResultBytes
}

func attachTimestampISO(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return raw
	}
	if !attachTimestampISONode(parsed, 0) {
		return raw
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return raw
	}
	return string(encoded)
}

func attachTimestampISONode(node any, depth int) bool {
	if depth > maxTimestampDepth {
		return false
	}
	changed := false
	switch v := node.(type) {
	case map[string]any:
		for key, val := range v {
			isoKey, isTSField := timestampFieldISOKeys[key]
			if !isTSField {
				continue
			}
			if _, exists := v[isoKey]; exists {
				continue
			}
			if iso, ok := unixNumberToISO(val); ok {
				v[isoKey] = iso
				changed = true
			}
		}
		if _, hasISO := v["timestamp_iso"]; !hasISO {
			if pair, ok := v["value"].([]any); ok {
				if iso, ok := samplePairToISO(pair); ok {
					v["timestamp_iso"] = iso
					changed = true
				}
			}
		}
		if _, hasISO := v["timestamp_iso"]; !hasISO {
			if pairs, ok := v["values"].([]any); ok && len(pairs) > 0 {
				if timestamps, ok := samplePairsToISO(pairs); ok {
					v["timestamp_iso"] = timestamps
					changed = true
				}
			}
		}
		for key, val := range v {
			if strings.HasSuffix(key, "_iso") {
				continue
			}
			if attachTimestampISONode(val, depth+1) {
				changed = true
			}
		}
	case []any:
		for _, elem := range v {
			if attachTimestampISONode(elem, depth+1) {
				changed = true
			}
		}
	}
	return changed
}

func unixNumberToISO(raw any) (string, bool) {
	num, ok := raw.(json.Number)
	if !ok {
		return "", false
	}
	val, err := num.Float64()
	if err != nil || math.IsNaN(val) || math.IsInf(val, 0) {
		return "", false
	}
	seconds := val
	switch {
	case val >= 1e18:
		seconds = val / 1e9
	case val >= 1e12:
		seconds = val / 1e3
	}
	if seconds < minEpochSeconds || seconds > maxEpochSeconds {
		return "", false
	}
	return formatUTCSeconds(seconds), true
}

func samplePairToISO(pair []any) (string, bool) {
	if len(pair) < 2 {
		return "", false
	}
	return unixNumberToISO(pair[0])
}

func samplePairsToISO(pairs []any) ([]string, bool) {
	// Either all pairs are Prometheus [epochNum, val] or all are LogJSON [nanosStr, line].
	if timestamps, ok := prometheusPairsToISO(pairs); ok {
		return timestamps, true
	}
	return logNanosPairsToISO(pairs)
}

func prometheusPairsToISO(pairs []any) ([]string, bool) {
	out := make([]string, 0, len(pairs))
	for _, item := range pairs {
		pair, ok := item.([]any)
		if !ok {
			return nil, false
		}
		iso, ok := samplePairToISO(pair)
		if !ok {
			return nil, false
		}
		out = append(out, iso)
	}
	return out, true
}

func logNanosPairsToISO(pairs []any) ([]string, bool) {
	out := make([]string, 0, len(pairs))
	for _, item := range pairs {
		pair, ok := item.([]any)
		if !ok || len(pair) != 2 {
			return nil, false
		}
		nsStr, ok := pair[0].(string)
		if !ok || !isAllDigits(nsStr) {
			return nil, false
		}
		nanos, err := strconv.ParseInt(nsStr, 10, 64)
		if err != nil || nanos < 0 {
			return nil, false
		}
		seconds := nanos / 1_000_000_000
		remNanos := nanos % 1_000_000_000
		if seconds < minEpochSeconds || seconds > maxEpochSeconds {
			return nil, false
		}
		micros := (remNanos / 1_000) * 1_000
		t := time.Unix(seconds, micros).UTC()
		if micros == 0 {
			out = append(out, t.Format(rfc3339SecondsUTC))
		} else {
			out = append(out, t.Format(rfc3339MicrosUTC))
		}
	}
	return out, true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func formatUTCSeconds(seconds float64) string {
	totalMicros := int64(math.Round(seconds * 1_000_000))
	sec := totalMicros / 1_000_000
	usec := totalMicros % 1_000_000
	t := time.Unix(sec, usec*1_000).UTC()
	if usec == 0 {
		return t.Format(rfc3339SecondsUTC)
	}
	return t.Format(rfc3339MicrosUTC)
}
