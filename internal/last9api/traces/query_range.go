package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"last9-mcp/internal/last9api"
)

const pathQueryRange = "/cat/api/traces/v2/query_range/json"

const opQueryRange = "trace query"

type QueryRangeInput struct {
	Pipeline any
	// Unix seconds.
	Start, End int64
	Limit      int
	// Empty defaults to "Timestamp".
	Order string
	// Zero leaves the response unbounded.
	MaxResponseBytes int64
}

// QueryRangeRow is one result item: Metric holds an aggregate row's values,
// and a filter-only pipeline's span rows are kept whole in Raw.
type QueryRangeRow struct {
	Metric map[string]any
	Raw    json.RawMessage
}

func (r *QueryRangeRow) UnmarshalJSON(b []byte) error {
	r.Raw = append(json.RawMessage(nil), b...)
	if !hasTopLevelMetricKey(b) {
		r.Metric = nil
		return nil
	}
	var agg struct {
		Metric map[string]any `json:"metric"`
	}
	if err := json.Unmarshal(b, &agg); err != nil {
		return err
	}
	r.Metric = agg.Metric
	return nil
}

// hasTopLevelMetricKey skips full JSON decoding for span rows without a
// top-level "metric" key; escaped keys or unexpected syntax fall back.
func hasTopLevelMetricKey(b []byte) bool {
	i := skipWS(b, 0)
	if i >= len(b) {
		return true
	}
	if b[i] != '{' {
		return !bytes.Equal(bytes.TrimSpace(b[i:]), []byte("null"))
	}
	i = skipWS(b, i+1)
	if i < len(b) && b[i] == '}' {
		return skipWS(b, i+1) != len(b)
	}
	for {
		end, hasEscape, ok := scanString(b, i)
		if !ok {
			return true
		}
		if hasEscape || isMetricKey(b[i+1:end-1]) {
			return true
		}
		i = skipWS(b, end)
		if i >= len(b) || b[i] != ':' {
			return true
		}
		i, ok = skipJSONValue(b, i+1)
		if !ok {
			return true
		}
		i = skipWS(b, i)
		if i >= len(b) {
			return true
		}
		if b[i] == ',' {
			i = skipWS(b, i+1)
			continue
		}
		if b[i] == '}' {
			return skipWS(b, i+1) != len(b)
		}
		return true
	}
}

func isMetricKey(key []byte) bool {
	return len(key) == 6 &&
		(key[0]|0x20) == 'm' &&
		(key[1]|0x20) == 'e' &&
		(key[2]|0x20) == 't' &&
		(key[3]|0x20) == 'r' &&
		(key[4]|0x20) == 'i' &&
		(key[5]|0x20) == 'c'
}

func skipWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanString(b []byte, i int) (int, bool, bool) {
	if i >= len(b) || b[i] != '"' {
		return i, false, false
	}
	i++
	hasEscape := false
	for i < len(b) {
		switch b[i] {
		case '"':
			return i + 1, hasEscape, true
		case '\\':
			hasEscape = true
			i += 2
		default:
			if b[i] < 0x20 {
				return i, hasEscape, false
			}
			i++
		}
	}
	return i, hasEscape, false
}

func skipJSONValue(b []byte, i int) (int, bool) {
	i = skipWS(b, i)
	if i >= len(b) {
		return i, false
	}
	switch b[i] {
	case '"':
		end, _, ok := scanString(b, i)
		return end, ok
	case '{', '[':
		depth := 1
		i++
		for i < len(b) {
			switch b[i] {
			case '"':
				end, _, ok := scanString(b, i)
				if !ok {
					return i, false
				}
				i = end
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return i, false
	default:
		start := i
		for i < len(b) {
			switch b[i] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				return i, i > start
			}
			i++
		}
		return i, i > start
	}
}

// QueryRange calls POST /cat/api/traces/v2/query_range/json.
func QueryRange(ctx context.Context, c *last9api.Client, in QueryRangeInput) ([]QueryRangeRow, error) {
	q := url.Values{}
	q.Set("direction", "backward")
	q.Set("start", strconv.FormatInt(in.Start, 10))
	q.Set("end", strconv.FormatInt(in.End, 10))
	q.Set("limit", strconv.Itoa(in.Limit))
	order := in.Order
	if order == "" {
		order = "Timestamp"
	}
	q.Set("order", order)
	opts := []last9api.Option{last9api.WithQuery(q), last9api.WithRegionQuery(), last9api.WithRequiredBody()}
	if in.MaxResponseBytes > 0 {
		opts = append(opts, last9api.WithMaxResponseBytes(in.MaxResponseBytes))
	}
	var resp struct {
		Data *struct {
			Result []QueryRangeRow `json:"result"`
		} `json:"data"`
	}
	req := last9api.Request{Method: http.MethodPost, Path: pathQueryRange, Body: map[string]any{"pipeline": in.Pipeline}}
	if err := c.Do(ctx, opQueryRange, req, &resp, opts...); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, errors.New(opQueryRange + ": response missing data")
	}
	return resp.Data.Result, nil
}
