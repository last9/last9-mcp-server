package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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

// structuredTimestampISO returns structured with the sidecars its text form
// gets, under the same budget. Code Mode scripts read StructuredContent, so
// they need it; direct MCP results keep theirs unchanged to match outputSchema.
func structuredTimestampISO(structured any) any {
	raw, err := json.Marshal(structured)
	if err != nil {
		return structured
	}
	enriched := attachTimestampISO(string(raw))
	if enriched == string(raw) || len(enriched)+sdkResultOverheadBytes > maxTimestampISOResultBytes {
		return structured
	}
	var value any
	if err := json.Unmarshal([]byte(enriched), &value); err != nil {
		return structured
	}
	return value
}

func fitsTimestampISOBudget(result *mcp.CallToolResult) bool {
	encoded, err := json.Marshal(result)
	return err == nil && len(encoded)+sdkResultOverheadBytes <= maxTimestampISOResultBytes
}

// attachTimestampISO returns raw with sidecars added, or unchanged unless it is
// one JSON value with something to enrich. The value is re-encoded compactly in
// key order, keeping surrounding whitespace; string escapes are rewritten.
func attachTimestampISO(raw string) string {
	const jsonWhitespace = " \t\r\n"
	trimmed := strings.TrimLeft(raw, jsonWhitespace)
	leading := raw[:len(raw)-len(trimmed)]
	trimmed = strings.TrimRight(trimmed, jsonWhitespace)
	trailing := raw[len(leading)+len(trimmed):]
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return raw
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	parsed, err := decodeOrderedJSON(dec, 0)
	if err != nil {
		return raw
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return raw
	}
	if !attachTimestampISONode(parsed) {
		return raw
	}
	encoded, err := encodeJSONNoEscape(parsed)
	if err != nil {
		return raw
	}
	return leading + string(encoded) + trailing
}

// jsonObject is a decoded JSON object that keeps its key order.
type jsonObject struct {
	keys   []string
	values map[string]any
}

func (o *jsonObject) has(key string) bool {
	_, ok := o.values[key]
	return ok
}

func (o *jsonObject) set(key string, value any) {
	if !o.has(key) {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *jsonObject) MarshalJSON() ([]byte, error) {
	buf := []byte{'{'}
	for i, key := range o.keys {
		if i > 0 {
			buf = append(buf, ',')
		}
		k, err := encodeJSONNoEscape(key)
		if err != nil {
			return nil, err
		}
		v, err := encodeJSONNoEscape(o.values[key])
		if err != nil {
			return nil, err
		}
		buf = append(append(append(buf, k...), ':'), v...)
	}
	return append(buf, '}'), nil
}

func encodeJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

var errTimestampJSONTooDeep = errors.New("json nested too deeply for timestamp sidecars")

// decodeOrderedJSON decodes one value with objects as *jsonObject and numbers
// as json.Number (the decoder must have UseNumber set).
func decodeOrderedJSON(dec *json.Decoder, depth int) (any, error) {
	if depth > maxTimestampDepth {
		return nil, errTimestampJSONTooDeep
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		obj := &jsonObject{values: make(map[string]any)}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			val, err := decodeOrderedJSON(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj.set(keyTok.(string), val)
		}
		_, err = dec.Token()
		return obj, err
	case json.Delim('['):
		arr := []any{}
		for dec.More() {
			val, err := decodeOrderedJSON(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, val)
		}
		_, err = dec.Token()
		return arr, err
	default:
		return tok, nil
	}
}

// attachTimestampISONode adds sidecars in place. decodeOrderedJSON already
// bounds the depth, so the walk needs no limit of its own.
func attachTimestampISONode(node any) bool {
	changed := false
	switch v := node.(type) {
	case *jsonObject:
		// Walk a snapshot of the keys: sidecars appended below are not revisited.
		keys := append([]string(nil), v.keys...)
		for _, key := range keys {
			isoKey, isTSField := timestampFieldISOKeys[key]
			if !isTSField || v.has(isoKey) {
				continue
			}
			if iso, ok := unixNumberToISO(v.values[key]); ok {
				v.set(isoKey, iso)
				changed = true
			}
		}
		if !v.has("timestamp_iso") {
			if pair, ok := v.values["value"].([]any); ok {
				if iso, ok := samplePairToISO(pair); ok {
					v.set("timestamp_iso", iso)
					changed = true
				}
			}
		}
		if !v.has("timestamp_iso") {
			if pairs, ok := v.values["values"].([]any); ok && len(pairs) > 0 {
				if timestamps, ok := samplePairsToISO(pairs); ok {
					v.set("timestamp_iso", timestamps)
					changed = true
				}
			}
		}
		for _, key := range keys {
			if strings.HasSuffix(key, "_iso") {
				continue
			}
			if attachTimestampISONode(v.values[key]) {
				changed = true
			}
		}
	case []any:
		for _, elem := range v {
			if attachTimestampISONode(elem) {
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
