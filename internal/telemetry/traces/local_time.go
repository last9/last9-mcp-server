package traces

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func projectTraceTimes(req *mcp.CallToolRequest, result map[string]any) {
	if _, loc := utils.RequestLocation(req); loc == nil {
		return
	}
	for key, value := range result {
		result[key] = decodeTraceRawMessages(value)
	}
	var first time.Time
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				walk(child)
				if !isTraceTimeKey(key) {
					continue
				}
				if instant, ok := traceInstant(child); ok {
					value[key+"_local"] = utils.ProjectedTime(req, instant)
					if first.IsZero() {
						first = instant
					}
				}
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(result)
	if !first.IsZero() {
		result["l9_time"] = utils.TimeProjectionMetadata(req, first)
	}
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

func projectTraceJSON(req *mcp.CallToolRequest, body []byte) []byte {
	if _, loc := utils.RequestLocation(req); loc == nil {
		return body
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var result map[string]any
	if decoder.Decode(&result) != nil {
		return body
	}
	projectTraceTimes(req, result)
	projected, err := json.Marshal(result)
	if err != nil {
		return body
	}
	return projected
}

func isTraceTimeKey(key string) bool {
	key = strings.ToLower(key)
	return key == "timestamp" || key == "start" || key == "end" || key == "start_time" || key == "end_time" || strings.HasSuffix(key, "_at")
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
	switch len(strings.TrimPrefix(raw, "-")) {
	case 13:
		return time.UnixMilli(n), true
	case 16:
		return time.UnixMicro(n), true
	case 19:
		return time.Unix(0, n), true
	default:
		return time.Unix(n, 0), true
	}
}
