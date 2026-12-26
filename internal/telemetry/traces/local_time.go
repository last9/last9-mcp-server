package traces

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var localSuffixBytes = []byte("_local")

func projectTraceTimes(req *mcp.CallToolRequest, result map[string]any) {
	_, loc := utils.RequestLocation(req)
	if loc == nil {
		return
	}
	var first time.Time
	projectTraceMap(result, loc, &first)
	if !first.IsZero() {
		result["l9_time"] = utils.TimeProjectionMetadata(req, first)
	}
}

func projectTraceMap(value map[string]any, loc *time.Location, first *time.Time) {
	for key, child := range value {
		child = projectTraceValue(child, loc, first)
		value[key] = child
		if !isTraceTimeKey(key) {
			continue
		}
		if instant, ok := traceInstant(child); ok {
			value[key+"_local"] = instant.In(loc).Format(time.RFC3339)
			if first.IsZero() {
				*first = instant
			}
		}
	}
}

func projectTraceValue(value any, loc *time.Location, first *time.Time) any {
	switch value := value.(type) {
	case json.RawMessage:
		// Scalars must be decoded so projectTraceMap can read a time key's value.
		if !isRawJSONContainer(value) {
			return decodeTraceRawMessages(value)
		}
		if projected, ok := projectRawJSONTimes(value, loc, first); ok {
			return projected
		}
		decoded := decodeTraceRawMessages(value)
		return projectDecodedTraceValue(decoded, loc, first)
	case []json.RawMessage:
		var expanded []any
		for i, raw := range value {
			if projected, ok := projectRawJSONTimes(raw, loc, first); ok {
				if expanded != nil {
					expanded[i] = projected
				} else {
					value[i] = projected
				}
				continue
			}
			if expanded == nil {
				expanded = make([]any, len(value))
				for j := range i {
					expanded[j] = value[j]
				}
			}
			expanded[i] = projectDecodedTraceValue(decodeTraceRawMessages(raw), loc, first)
		}
		if expanded != nil {
			return expanded
		}
		return value
	case map[string]any:
		projectTraceMap(value, loc, first)
		return value
	case []any:
		for i, child := range value {
			value[i] = projectTraceValue(child, loc, first)
		}
		return value
	default:
		return value
	}
}

func projectDecodedTraceValue(value any, loc *time.Location, first *time.Time) any {
	switch value := value.(type) {
	case map[string]any:
		projectTraceMap(value, loc, first)
	case []any:
		for i, child := range value {
			value[i] = projectDecodedTraceValue(child, loc, first)
		}
	}
	return value
}

func decodeTraceRawMessages(value any) any {
	switch value := value.(type) {
	case json.RawMessage:
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.UseNumber()
		var decoded any
		if decoder.Decode(&decoded) != nil {
			return value
		}
		return decodeTraceRawMessages(decoded)
	case map[string]any:
		for key, child := range value {
			value[key] = decodeTraceRawMessages(child)
		}
		return value
	case []json.RawMessage:
		decoded := make([]any, len(value))
		for index, child := range value {
			decoded[index] = decodeTraceRawMessages(child)
		}
		return decoded
	case []any:
		for index, child := range value {
			value[index] = decodeTraceRawMessages(child)
		}
	}
	return value
}

type rawTimeProjector struct {
	src      []byte
	dst      []byte
	copied   int
	loc      *time.Location
	first    time.Time
	fallback bool
}

// projectRawJSONTimes injects *_local siblings into raw JSON bytes; ok=false
// asks for map decoding (escaped/duplicate/_local keys, deep nesting). first is
// set only with returned bytes, so a fallback never keeps a discarded instant.
func projectRawJSONTimes(raw json.RawMessage, loc *time.Location, first *time.Time) (json.RawMessage, bool) {
	if !isRawJSONContainer(raw) {
		return raw, true
	}
	i := skipJSONWS(raw, 0)
	if bytes.Contains(raw, localSuffixBytes) {
		return nil, false
	}
	p := rawTimeProjector{src: raw, loc: loc}
	end, ok := p.projectValue(i, 0)
	if p.fallback {
		return nil, false
	}
	if !ok {
		return raw, true
	}
	if p.dst == nil {
		return raw, true
	}
	p.dst = append(p.dst, raw[p.copied:end]...)
	if first.IsZero() {
		*first = p.first
	}
	return json.RawMessage(p.dst), true
}

func isRawJSONContainer(raw json.RawMessage) bool {
	i := skipJSONWS(raw, 0)
	return i < len(raw) && (raw[i] == '{' || raw[i] == '[')
}

func (p *rawTimeProjector) projectValue(i, depth int) (int, bool) {
	if depth > maxJSONScanDepth {
		p.fallback = true
		return 0, false
	}
	if i >= len(p.src) {
		return 0, false
	}
	switch p.src[i] {
	case '{':
		return p.projectObject(i, depth)
	case '[':
		return p.projectArray(i, depth)
	default:
		return scanJSONValue(p.src, i, depth)
	}
}

func (p *rawTimeProjector) projectObject(i, depth int) (int, bool) {
	i = skipJSONWS(p.src, i+1)
	if i >= len(p.src) {
		return 0, false
	}
	if p.src[i] == '}' {
		return i + 1, true
	}
	var firstTimeKey []byte
	var extraTimeKeys [][]byte
	for {
		keyEnd, keyEsc, ok := scanJSONString(p.src, i)
		if !ok {
			return 0, false
		}
		if keyEsc {
			p.fallback = true
			return 0, false
		}
		key := p.src[i+1 : keyEnd-1]
		i = skipJSONWS(p.src, keyEnd)
		if i >= len(p.src) || p.src[i] != ':' {
			return 0, false
		}
		valStart := skipJSONWS(p.src, i+1)
		if valStart >= len(p.src) {
			return 0, false
		}
		var (
			valEnd    int
			valEsc    bool
			isStr     bool
			isNum     bool
			valParsed bool
		)
		switch p.src[valStart] {
		case '"':
			valEnd, valEsc, ok = scanJSONString(p.src, valStart)
			isStr, valParsed = true, true
		case '{', '[':
			valEnd, ok = p.projectValue(valStart, depth+1)
			valParsed = true
		default:
			valEnd, ok = scanJSONValue(p.src, valStart, depth+1)
			c := p.src[valStart]
			isNum = c == '-' || (c >= '0' && c <= '9')
			valParsed = true
		}
		if !ok || !valParsed {
			return 0, false
		}
		if isTraceTimeKeyBytes(key) {
			if p.seenDuplicateTimeKey(key, &firstTimeKey, &extraTimeKeys) {
				p.fallback = true
				return 0, false
			}
			var instant time.Time
			var hasInstant bool
			if isStr {
				instant, hasInstant = parseTraceInstantStringBytes(p.src[valStart:valEnd], valEsc)
			} else if isNum {
				instant, hasInstant = parseTraceInstantNumberBytes(p.src[valStart:valEnd])
			}
			if hasInstant {
				p.insertLocalSibling(valEnd, key, instant)
			}
		}
		i = skipJSONWS(p.src, valEnd)
		if i >= len(p.src) {
			return 0, false
		}
		if p.src[i] == '}' {
			return i + 1, true
		}
		if p.src[i] != ',' {
			return 0, false
		}
		i = skipJSONWS(p.src, i+1)
	}
}

func (p *rawTimeProjector) seenDuplicateTimeKey(key []byte, first *[]byte, extra *[][]byte) bool {
	if *first == nil {
		*first = key
		return false
	}
	if bytes.Equal(*first, key) {
		return true
	}
	for _, seen := range *extra {
		if bytes.Equal(seen, key) {
			return true
		}
	}
	*extra = append(*extra, key)
	return false
}

func (p *rawTimeProjector) insertLocalSibling(valEnd int, key []byte, instant time.Time) {
	if p.dst == nil {
		p.dst = make([]byte, 0, len(p.src)+128)
	}
	p.dst = append(p.dst, p.src[p.copied:valEnd]...)
	p.dst = append(p.dst, ',', '"')
	p.dst = append(p.dst, key...)
	p.dst = append(p.dst, `_local":"`...)
	p.dst = instant.In(p.loc).AppendFormat(p.dst, time.RFC3339)
	p.dst = append(p.dst, '"')
	p.copied = valEnd
	if p.first.IsZero() {
		p.first = instant
	}
}

func (p *rawTimeProjector) projectArray(i, depth int) (int, bool) {
	i = skipJSONWS(p.src, i+1)
	if i >= len(p.src) {
		return 0, false
	}
	if p.src[i] == ']' {
		return i + 1, true
	}
	for {
		valEnd, ok := p.projectValue(i, depth+1)
		if !ok {
			return 0, false
		}
		i = skipJSONWS(p.src, valEnd)
		if i >= len(p.src) {
			return 0, false
		}
		if p.src[i] == ']' {
			return i + 1, true
		}
		if p.src[i] != ',' {
			return 0, false
		}
		i = skipJSONWS(p.src, i+1)
	}
}

func isTraceTimeKey(key string) bool {
	for i := range len(key) {
		if key[i] >= 0x80 {
			return isTraceTimeKeyLower(strings.ToLower(key))
		}
	}
	n := len(key)
	if n < 3 {
		return false
	}
	if key[n-3] == '_' && asciiLower(key[n-2]) == 'a' && asciiLower(key[n-1]) == 't' {
		return true
	}
	switch n {
	case 3:
		return asciiEqualLower(key, "end")
	case 5:
		return asciiEqualLower(key, "start")
	case 8:
		return asciiEqualLower(key, "end_time")
	case 9:
		return asciiEqualLower(key, "timestamp")
	case 10:
		return asciiEqualLower(key, "start_time")
	default:
		return false
	}
}

func isTraceTimeKeyBytes(key []byte) bool {
	for _, b := range key {
		if b >= 0x80 {
			return isTraceTimeKeyLower(strings.ToLower(string(key)))
		}
	}
	n := len(key)
	if n < 3 {
		return false
	}
	if key[n-3] == '_' && asciiLower(key[n-2]) == 'a' && asciiLower(key[n-1]) == 't' {
		return true
	}
	switch n {
	case 3:
		return asciiEqualLowerBytes(key, "end")
	case 5:
		return asciiEqualLowerBytes(key, "start")
	case 8:
		return asciiEqualLowerBytes(key, "end_time")
	case 9:
		return asciiEqualLowerBytes(key, "timestamp")
	case 10:
		return asciiEqualLowerBytes(key, "start_time")
	default:
		return false
	}
}

func isTraceTimeKeyLower(key string) bool {
	return key == "timestamp" || key == "start" || key == "end" || key == "start_time" || key == "end_time" || strings.HasSuffix(key, "_at")
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func asciiEqualLower(s, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := range len(s) {
		if asciiLower(s[i]) != lower[i] {
			return false
		}
	}
	return true
}

func asciiEqualLowerBytes(s []byte, lower string) bool {
	if len(s) != len(lower) {
		return false
	}
	for i := range len(s) {
		if asciiLower(s[i]) != lower[i] {
			return false
		}
	}
	return true
}

func parseTraceInstantStringBytes(raw []byte, hasEscape bool) (time.Time, bool) {
	if !hasEscape {
		instant, err := time.Parse(time.RFC3339Nano, string(raw[1:len(raw)-1]))
		return instant, err == nil
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return time.Time{}, false
	}
	instant, err := time.Parse(time.RFC3339Nano, text)
	return instant, err == nil
}

func parseTraceInstantNumberBytes(raw []byte) (time.Time, bool) {
	if len(raw) == 0 {
		return time.Time{}, false
	}
	neg := raw[0] == '-'
	start := 0
	if neg {
		start = 1
	}
	if start >= len(raw) || len(raw)-start > 19 {
		return time.Time{}, false
	}
	var u uint64
	for i := start; i < len(raw); i++ {
		c := raw[i]
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
		d := uint64(c - '0')
		if u > (math.MaxUint64-d)/10 {
			return time.Time{}, false
		}
		u = u*10 + d
	}
	if neg {
		if u > uint64(math.MaxInt64)+1 {
			return time.Time{}, false
		}
		return traceInstantInt64(-int64(u)), true
	}
	if u > math.MaxInt64 {
		return time.Time{}, false
	}
	return traceInstantInt64(int64(u)), true
}

func traceInstantInt64(n int64) time.Time {
	u := uint64(n)
	if n < 0 {
		u = uint64(-n)
	}
	digits := 1
	for u >= 10 {
		u /= 10
		digits++
	}
	switch digits {
	case 13:
		return time.UnixMilli(n)
	case 16:
		return time.UnixMicro(n)
	case 19:
		return time.Unix(0, n)
	default:
		return time.Unix(n, 0)
	}
}

func traceInstant(value any) (time.Time, bool) {
	if text, ok := value.(string); ok {
		instant, err := time.Parse(time.RFC3339Nano, text)
		return instant, err == nil
	}
	raw := ""
	switch value := value.(type) {
	case json.Number:
		raw = value.String()
	case float64:
		raw = strconv.FormatInt(int64(value), 10)
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return traceInstantInt64(n), true
}
