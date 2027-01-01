package traces

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func legacyProjectTraceTimes(req *mcp.CallToolRequest, result map[string]any) {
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
				if !legacyIsTraceTimeKey(key) {
					continue
				}
				if instant, ok := legacyTraceInstant(child); ok {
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

func legacyProjectTraceJSON(req *mcp.CallToolRequest, body []byte) []byte {
	if _, loc := utils.RequestLocation(req); loc == nil {
		return body
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var result map[string]any
	if decoder.Decode(&result) != nil {
		return body
	}
	legacyProjectTraceTimes(req, result)
	projected, err := json.Marshal(result)
	if err != nil {
		return body
	}
	return projected
}

func legacyIsTraceTimeKey(key string) bool {
	key = strings.ToLower(key)
	return key == "timestamp" || key == "start" || key == "end" || key == "start_time" || key == "end_time" || strings.HasSuffix(key, "_at")
}

func legacyTraceInstant(value any) (time.Time, bool) {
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

func legacyExtractUniqueTraceIDs(result map[string]interface{}, limit int) []string {
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		return nil
	}
	seen := make(map[string]struct{})
	var ids []string
	addID := func(raw any) {
		id, _ := raw.(string)
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	inspectItem := func(row map[string]any) {
		if v, ok := row["TraceId"]; ok {
			addID(v)
		} else if v, ok := row["trace_id"]; ok {
			addID(v)
		}
	}
	switch items := data["result"].(type) {
	case []json.RawMessage:
		for _, raw := range items {
			if len(ids) >= limit {
				break
			}
			var row map[string]any
			if json.Unmarshal(raw, &row) == nil {
				inspectItem(row)
			}
		}
	case []any:
		for _, item := range items {
			if len(ids) >= limit {
				break
			}
			if row, ok := item.(map[string]any); ok {
				inspectItem(row)
			}
		}
	}
	return ids
}

func legacyDecodeTraceQueryResponse(body io.Reader) (map[string]interface{}, error) {
	var fields map[string]json.RawMessage
	if err := json.NewDecoder(body).Decode(&fields); err != nil {
		return nil, err
	}
	result := make(map[string]interface{}, len(fields))
	for key, value := range fields {
		result[key] = value
	}
	var dataFields map[string]json.RawMessage
	if json.Unmarshal(fields["data"], &dataFields) != nil || dataFields == nil {
		return result, nil
	}
	data := make(map[string]interface{}, len(dataFields))
	for key, value := range dataFields {
		data[key] = value
	}
	result["data"] = data
	var items []json.RawMessage
	if json.Unmarshal(dataFields["result"], &items) == nil {
		data["result"] = items
	}
	return result, nil
}

func canonicalizeJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode canonical JSON failed on %q: %v", string(raw), err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal canonical JSON failed: %v", err)
	}
	return out
}

func TestProjectTraceTimesMatchesLegacy(t *testing.T) {
	reqKolkata := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	reqNY := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "America/New_York"}}}

	cases := []struct {
		name string
		req  *mcp.CallToolRequest
		rows []string
	}{
		{
			name: "nanosecond integer and nested event",
			req:  reqKolkata,
			rows: []string{
				`{"TraceId":"abc","Timestamp":1761550000123456789,"Duration":500,"attributes":{"http.method":"GET"},"events":[{"Timestamp":"2025-10-27T07:26:40.123456789Z","Name":"ev"}]}`,
			},
		},
		{
			name: "no timestamp keys",
			req:  reqKolkata,
			rows: []string{
				`{"ServiceName":"api","count":42,"attributes":{"note":"timestamp and created_at in value"}}`,
			},
		},
		{
			name: "all time key names and cases",
			req:  reqNY,
			rows: []string{
				`{"timestamp":1761550000,"START":1761550000123,"End":1761550000123456,"start_time":"2025-07-01T12:00:00Z","END_TIME":"2025-01-15T12:00:00Z","created_at":0,"UPDATED_AT":-1761550000123}`,
			},
		},
		{
			name: "non-time values and float/scientific numbers",
			req:  reqKolkata,
			rows: []string{
				`{"start":"home","end":null,"timestamp":1.5,"created_at":1e9,"updated_at":true,"nested":{"deleted_at":"2026-10-16T19:00:00Z"}}`,
			},
		},
		{
			name: "escaped key and escaped string value",
			req:  reqKolkata,
			rows: []string{
				`{"Time\u0073tamp":"2026-10-16T19:00:00\u005a"}`,
				`{"Timestamp":"2026-10-16T19:00:00\u005a"}`,
			},
		},
		{
			name: "existing local sibling overwritten",
			req:  reqKolkata,
			rows: []string{
				`{"Timestamp":"2026-10-16T19:00:00Z","Timestamp_local":"stale"}`,
			},
		},
		{
			name: "duplicate timestamp keys in same object",
			req:  reqKolkata,
			rows: []string{
				`{"Timestamp":"not-a-time","Timestamp":1761550000123456789}`,
				`{"Timestamp":1761550000123456789,"Timestamp":"2026-10-16T19:00:00Z"}`,
			},
		},
		{
			name: "mixed raw and fallback rows",
			req:  reqKolkata,
			rows: []string{
				`{"TraceId":"001","Timestamp":1761550000123456789}`,
				`{"TraceId":"002","Timestamp":"2026-10-16T19:00:00Z","Timestamp_local":"stale"}`,
				`{"TraceId":"003","created_at":"2026-10-16T19:00:00Z"}`,
			},
		},
		{
			name: "min int64 and overflow integer",
			req:  reqKolkata,
			rows: []string{
				fmt.Sprintf(`{"Timestamp":%d,"created_at":9223372036854775808}`, int64(math.MinInt64)),
			},
		},
		{
			name: "non-ascii key and invalid json row",
			req:  reqKolkata,
			rows: []string{
				`{"café_at":"2026-10-16T19:00:00Z","İ_at":"2026-10-16T19:00:00Z","scalar":"hi"}`,
				`{broken`,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build := func() map[string]any {
				raws := make([]json.RawMessage, len(tc.rows))
				for i, r := range tc.rows {
					raws[i] = json.RawMessage(r)
				}
				return map[string]any{
					"status": json.RawMessage(`"success"`),
					"data": map[string]any{
						"resultType": json.RawMessage(`"traces"`),
						"result":     raws,
					},
				}
			}
			gotMap := build()
			wantMap := build()
			projectTraceTimes(tc.req, gotMap)
			legacyProjectTraceTimes(tc.req, wantMap)

			if strings.Contains(tc.name, "invalid json") {
				gotRow := gotMap["data"].(map[string]any)["result"].([]json.RawMessage)[1]
				wantRow := wantMap["data"].(map[string]any)["result"].([]any)[1].(json.RawMessage)
				if !bytes.Equal(gotRow, wantRow) {
					t.Fatalf("invalid row = %q, want %q", gotRow, wantRow)
				}
				return
			}

			gotJSON, err := json.Marshal(gotMap)
			if err != nil {
				t.Fatalf("marshal got: %v", err)
			}
			wantJSON, err := json.Marshal(wantMap)
			if err != nil {
				t.Fatalf("marshal want: %v", err)
			}

			// Ignore l9_time zone-offset variance when map iteration visits DST
			// timestamps in different orders across legacy and fast paths.
			gotCanon := canonicalizeJSON(t, gotJSON)
			wantCanon := canonicalizeJSON(t, wantJSON)
			if tc.name == "all time key names and cases" {
				var g, w map[string]any
				_ = json.Unmarshal(gotCanon, &g)
				_ = json.Unmarshal(wantCanon, &w)
				delete(g, "l9_time")
				delete(w, "l9_time")
				gotCanon, _ = json.Marshal(g)
				wantCanon, _ = json.Marshal(w)
			}
			if !bytes.Equal(gotCanon, wantCanon) {
				t.Fatalf("mismatch:\ngot:  %s\nwant: %s", gotCanon, wantCanon)
			}
			gotIDs := extractUniqueTraceIDs(gotMap, maxTraceLinksPerResponse)
			wantIDs := legacyExtractUniqueTraceIDs(wantMap, maxTraceLinksPerResponse)
			if !reflect.DeepEqual(gotIDs, wantIDs) {
				t.Fatalf("post-projection IDs = %v, want %v", gotIDs, wantIDs)
			}
			formatted := formatJSON(gotMap)
			if !json.Valid([]byte(formatted)) {
				t.Fatalf("formatJSON produced invalid JSON: %s", formatted)
			}
		})
	}
}

func TestProjectTraceTimesProjectsRawScalarsBesideRowsLikeLegacy(t *testing.T) {
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	build := func() map[string]any {
		return map[string]any{
			"status":     json.RawMessage(`"success"`),
			"created_at": json.RawMessage(`"2025-10-27T07:26:40.123Z"`),
			"data": map[string]any{
				"resultType": json.RawMessage(`"traces"`),
				"start":      json.RawMessage(`1761550000123`),
				"end":        json.RawMessage(`"later"`),
				"result":     []json.RawMessage{json.RawMessage(`{"TraceId":"abc"}`)},
			},
		}
	}
	gotMap, wantMap := build(), build()
	projectTraceTimes(req, gotMap)
	legacyProjectTraceTimes(req, wantMap)

	gotJSON, err := json.Marshal(gotMap)
	if err != nil {
		t.Fatalf("marshal got: %v", err)
	}
	wantJSON, err := json.Marshal(wantMap)
	if err != nil {
		t.Fatalf("marshal want: %v", err)
	}
	if got, want := canonicalizeJSON(t, gotJSON), canonicalizeJSON(t, wantJSON); !bytes.Equal(got, want) {
		t.Fatalf("mismatch:\ngot:  %s\nwant: %s", got, want)
	}
	if _, ok := gotMap["created_at_local"]; !ok {
		t.Fatalf("created_at_local missing: %s", gotJSON)
	}
	if _, ok := gotMap["data"].(map[string]any)["start_local"]; !ok {
		t.Fatalf("data.start_local missing: %s", gotJSON)
	}
}

// Each row holds one instant that survives map decoding, so legacy l9_time is
// deterministic; the raw path must not leak an instant read before it fell back.
func TestProjectTraceTimesFallbackKeepsLegacyMetadata(t *testing.T) {
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "America/New_York"}}}
	const july, january = `"2026-07-01T12:00:00Z"`, `"2026-01-15T12:00:00Z"`
	deep := strings.Repeat("[", maxJSONScanDepth+1) + strings.Repeat("]", maxJSONScanDepth+1)
	cases := []struct {
		name   string
		scalar json.RawMessage
		row    string
	}{
		{name: "raw scalar time beside rows", scalar: json.RawMessage(january), row: `{"TraceId":"abc"}`},
		{name: "duplicate key after valid time", row: `{"Timestamp":` + july + `,"Timestamp":` + january + `}`},
		{name: "duplicate key before valid time", row: `{"Timestamp":"not-a-time","Timestamp":` + january + `}`},
		{name: "duplicate nested key after valid time", row: `{"events":[{"start":` + july + `,"start":` + january + `}]}`},
		{name: "escaped key after valid time", row: `{"start":` + january + `,"xA":1}`},
		{name: "existing local sibling", row: `{"start":` + january + `,"start_local":"stale"}`},
		{name: "depth fallback after valid time", row: `{"start":` + january + `,"deep":` + deep + `}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build := func() map[string]any {
				data := map[string]any{"result": []json.RawMessage{json.RawMessage(tc.row)}}
				if tc.scalar != nil {
					data["created_at"] = tc.scalar
				}
				return map[string]any{"data": data}
			}
			gotMap, wantMap := build(), build()
			projectTraceTimes(req, gotMap)
			legacyProjectTraceTimes(req, wantMap)

			if got, want := gotMap["l9_time"], wantMap["l9_time"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("l9_time = %v, want %v", got, want)
			}
			gotJSON, err := json.Marshal(gotMap)
			if err != nil {
				t.Fatalf("marshal got: %v", err)
			}
			wantJSON, err := json.Marshal(wantMap)
			if err != nil {
				t.Fatalf("marshal want: %v", err)
			}
			if got, want := canonicalizeJSON(t, gotJSON), canonicalizeJSON(t, wantJSON); !bytes.Equal(got, want) {
				t.Fatalf("mismatch:\ngot:  %s\nwant: %s", got, want)
			}
		})
	}
}

func TestMarshalServiceTraceResponseByteIdenticalToLegacy(t *testing.T) {
	reqKolkata := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	reqNY := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "America/New_York"}}}

	responses := []struct {
		name string
		resp TraceQueryResponse
	}{
		{
			name: "populated with html chars and url",
			resp: TraceQueryResponse{
				Success: true,
				Message: "Retrieved 2 traces <svc> & ok",
				Data: []TraceData{
					{
						TraceID:     "0123456789abcdef0123456789abcdef",
						SpanID:      "0123456789abcdef",
						SpanKind:    "SPAN_KIND_SERVER",
						SpanName:    "GET /a?b=1&c=2",
						ServiceName: "checkout",
						Duration:    12345,
						Timestamp:   1761550000,
						TraceState:  "k=v",
						StatusCode:  "STATUS_CODE_OK",
						URL:         "https://app.last9.io/v2/organizations/org/traces/0123456789abcdef0123456789abcdef",
					},
					{
						TraceID:     "fedcba9876543210fedcba9876543210",
						SpanID:      "fedcba9876543210",
						SpanKind:    "SPAN_KIND_CLIENT",
						SpanName:    "SELECT 1",
						ServiceName: "checkout",
						Duration:    0,
						Timestamp:   0,
						StatusCode:  "STATUS_CODE_ERROR",
					},
				},
			},
		},
		{
			name: "13 16 19 digit and negative timestamps",
			resp: TraceQueryResponse{
				Success: true,
				Message: "mixed units",
				Data: []TraceData{
					{Timestamp: 1751371200123},
					{Timestamp: 1751371200123456},
					{Timestamp: 1751371200123456789},
					{Timestamp: -1751371200123},
					{Timestamp: math.MinInt64},
				},
			},
		},
		{
			name: "empty non-nil slice",
			resp: TraceQueryResponse{Success: true, Message: "empty", Data: []TraceData{}},
		},
		{
			name: "nil slice",
			resp: TraceQueryResponse{Success: false, Message: "failed", Data: nil},
		},
	}

	for _, tc := range responses {
		for _, req := range []*mcp.CallToolRequest{nil, {}, reqKolkata, reqNY} {
			got, err := marshalServiceTraceResponse(req, tc.resp)
			if err != nil {
				t.Fatalf("%s: marshalServiceTraceResponse: %v", tc.name, err)
			}
			raw, err := json.Marshal(tc.resp)
			if err != nil {
				t.Fatalf("%s: json.Marshal: %v", tc.name, err)
			}
			want := legacyProjectTraceJSON(req, raw)
			if !bytes.Equal(got, want) {
				t.Fatalf("%s: byte mismatch:\ngot:  %s\nwant: %s", tc.name, got, want)
			}
		}
	}
}

func TestExtractUniqueTraceIDsMatchesLegacy(t *testing.T) {
	rows := []string{
		`{"ServiceName":"agg","count":10}`,
		`{"traceid":"wrong-case","trace_id":"fallback-ok"}`,
		`{"TraceId":null,"trace_id":"must-not-fall-through"}`,
		`{"TraceId":"","trace_id":"must-not-fall-through-2"}`,
		`{"TraceId":123,"trace_id":"must-not-fall-through-3"}`,
		`{"attributes":{"TraceId":"nested-ignored"}}`,
		`{"TraceId":"  dup-id  "}`,
		`{"TraceId":"dup-id"}`,
		`{"TraceId":"first","TraceId":"last-wins"}`,
		`{"Tr\u0061ceId":"escaped-key"}`,
		`{"TraceId":"escaped-\u0076al"}`,
		`{"TraceId":"valid-then-broken", broken}`,
		`{"TraceId":"after-broken"}`,
	}
	raws := make([]json.RawMessage, len(rows))
	for i, r := range rows {
		raws[i] = json.RawMessage(r)
	}
	result := map[string]any{"data": map[string]any{"result": raws}}
	for _, limit := range []int{0, 1, 3, 10, 50} {
		got := extractUniqueTraceIDs(result, limit)
		want := legacyExtractUniqueTraceIDs(result, limit)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit=%d: got=%v, want=%v", limit, got, want)
		}
	}
}

func TestDecodeTraceQueryResponseMatchesLegacyAndRetainsNearBodySize(t *testing.T) {
	bodies := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "full", body: `{"status":"success","data":{"resultType":"traces","result":[{"TraceId":"abc","Timestamp":1761550000123456789},{"b":2}]}}`},
		{name: "empty object", body: `{}`},
		{name: "empty result", body: `{"data":{"result":[]}}`},
		{name: "null result", body: `{"data":{"result":null}}`},
		{name: "object result", body: `{"data":{"result":{"a":1}}}`},
		{name: "null data", body: `{"data":null}`},
		{name: "array data", body: `{"data":[1,2]}`},
		{name: "escaped data and result keys", body: `{"da\u0074a":{"re\u0073ult":[{"a":1}]}}`},
		{name: "duplicate data key", body: `{"data":{"result":[{"a":1}]},"data":null}`},
		{name: "trailing whitespace", body: "  {\"data\":{\"result\":[1]}}  \n"},
		{name: "empty body", body: ``, wantErr: true},
		{name: "non-object", body: `[1,2]`, wantErr: true},
		{name: "malformed nested result", body: `{"data":{"result":[broken]}}`, wantErr: true},
		{name: "trailing comma", body: `{"data":{"result":[1,]}}`, wantErr: true},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			got, gotErr := decodeTraceQueryResponse(strings.NewReader(tc.body))
			want, wantErr := legacyDecodeTraceQueryResponse(strings.NewReader(tc.body))
			if (gotErr != nil) != tc.wantErr || (wantErr != nil) != tc.wantErr {
				t.Fatalf("gotErr=%v wantErr=%v (expect err=%v)", gotErr, wantErr, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got=%#v\nwant=%#v", got, want)
			}
		})
	}

	_, bigBody := makeBenchmarkSpanRawMessages(5000, "full")
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	decoded, err := decodeTraceQueryResponse(bytes.NewReader(bigBody))
	if err != nil {
		t.Fatalf("decode bigBody: %v", err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	runtime.KeepAlive(decoded)
	if limit := int64(2 * len(bigBody)); retained > limit {
		t.Fatalf("retained %d bytes for %d-byte body, want <= %d", retained, len(bigBody), limit)
	}
}

// A connection cut mid-body must surface as an error, never as a shorter
// result that looks complete.
func TestDecodeTraceQueryResponseRejectsEveryTruncatedPrefix(t *testing.T) {
	body := `{"status":"success","data":{"resultType":"traces","result":[{"TraceId":"abc","Name":"a\"bé","Duration":1.5e3,"Events":[[1,{"k":null}]]},{"b":true}]}}`
	for n := 0; n < len(body); n++ {
		prefix := body[:n]
		_, gotErr := decodeTraceQueryResponse(strings.NewReader(prefix))
		_, wantErr := legacyDecodeTraceQueryResponse(strings.NewReader(prefix))
		if gotErr == nil || wantErr == nil {
			t.Fatalf("prefix %q: gotErr=%v legacyErr=%v, want both non-nil", prefix, gotErr, wantErr)
		}
	}
}
