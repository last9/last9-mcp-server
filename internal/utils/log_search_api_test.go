package utils_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
	. "last9-mcp/internal/utils"
)

func MakeLogSearchAPI(ctx context.Context, client *http.Client, cfg models.Config, req LogSearchRequest) (*http.Response, error) {
	in := apilogs.SearchInput{
		Pipeline: req.Pipeline, StartMs: req.StartMs, EndMs: req.EndMs,
		Limit: req.Limit, Index: req.Index, Direction: req.Direction,
	}
	return apilogs.Search(ctx, last9api.NewClient(client, cfg), req.Op, in)
}

func TestLogRequestsSendShrinkingDeadlineBudget(t *testing.T) {
	deadlines := make(chan int64, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deadline, err := strconv.ParseInt(r.Header.Get("X-Last9-Deadline-Ms"), 10, 64)
		if err != nil {
			t.Errorf("X-Last9-Deadline-Ms = %q: %v", r.Header.Get("X-Last9-Deadline-Ms"), err)
		}
		deadlines <- deadline
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[]}}}`))
	}))
	t.Cleanup(srv.Close)

	cfg := logSearchTestCfg(t, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	req := LogSearchRequest{Op: "logs query", Pipeline: []map[string]any{{"type": "filter"}}, StartMs: 1, EndMs: 2}
	resp, err := MakeLogSearchAPI(ctx, srv.Client(), cfg, req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	time.Sleep(20 * time.Millisecond)
	resp, err = apilogs.QueryRange(ctx, last9api.NewClient(srv.Client(), cfg), apilogs.QueryRangeInput{
		Pipeline: req.Pipeline, StartMs: req.StartMs, EndMs: req.EndMs, Limit: 1,
	}, apilogs.WithDeadlinePropagation())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()

	first, second := <-deadlines, <-deadlines
	if first <= second {
		t.Fatalf("deadline budgets did not shrink: first=%dms second=%dms", first, second)
	}
	if first <= 0 || first > 1000 || second <= 0 {
		t.Fatalf("deadline budgets = %dms, %dms; want positive values within the caller budget", first, second)
	}
}

// captureLogSearchBody spins up a server that records the decoded request body
// and replies with a minimal valid search response.
func captureLogSearchBody(t *testing.T) (*httptest.Server, *map[string]any, *string) {
	t.Helper()
	var body map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"query_result":{"status":"success"},"search_stats":{}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &body, &path
}

func logSearchTestCfg(t *testing.T, apiBaseURL string) models.Config {
	t.Helper()
	return models.Config{
		APIBaseURL: apiBaseURL,
		Region:     "us-east-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestMakeLogSearchAPI_RawPipelineBody(t *testing.T) {
	srv, body, path := captureLogSearchBody(t)
	cfg := logSearchTestCfg(t, srv.URL)

	pipeline := []map[string]interface{}{{"type": "filter"}}
	resp, err := MakeLogSearchAPI(context.Background(), srv.Client(), cfg, LogSearchRequest{
		Pipeline: pipeline,
		StartMs:  1_700_000_000_000,
		EndMs:    1_700_000_600_000,
		Limit:    100,
		Index:    "physical_index:my_index",
	})
	if err != nil {
		t.Fatalf("MakeLogSearchAPI: %v", err)
	}
	defer resp.Body.Close()

	if *path != "/logs/query" {
		t.Errorf("path = %q, want /logs/query", *path)
	}
	// Seconds on the wire, milliseconds inside MCP.
	if got := (*body)["start"]; got != float64(1_700_000_000) {
		t.Errorf("start = %v, want 1700000000", got)
	}
	if got := (*body)["end"]; got != float64(1_700_000_600) {
		t.Errorf("end = %v, want 1700000600", got)
	}
	if got := (*body)["region"]; got != "us-east-1" {
		t.Errorf("region = %v, want us-east-1", got)
	}
	if got := (*body)["limit"]; got != float64(100) {
		t.Errorf("limit = %v, want 100", got)
	}
	if got := (*body)["index"]; got != "physical_index:my_index" {
		t.Errorf("index = %v, want physical_index:my_index", got)
	}
	if _, present := (*body)["direction"]; present {
		t.Error("direction must be omitted so the server applies its own default")
	}
}

func TestMakeLogSearchAPI_OmitsUnsetOptionalFields(t *testing.T) {
	srv, body, _ := captureLogSearchBody(t)
	cfg := logSearchTestCfg(t, srv.URL)

	resp, err := MakeLogSearchAPI(context.Background(), srv.Client(), cfg, LogSearchRequest{
		Pipeline: []map[string]interface{}{{"type": "aggregate"}},
		StartMs:  0,
		EndMs:    60_000,
	})
	if err != nil {
		t.Fatalf("MakeLogSearchAPI: %v", err)
	}
	defer resp.Body.Close()

	// A limit on an aggregate query is a 400 upstream, so an unset limit must
	// not reach the wire as 0.
	if _, present := (*body)["limit"]; present {
		t.Error("limit must be omitted when unset")
	}
	if _, present := (*body)["index"]; present {
		t.Error("index must be omitted when empty")
	}
}

func TestMakeLogSearchAPI_ClampsLimitToServerMax(t *testing.T) {
	srv, body, _ := captureLogSearchBody(t)
	cfg := logSearchTestCfg(t, srv.URL)

	resp, err := MakeLogSearchAPI(context.Background(), srv.Client(), cfg, LogSearchRequest{
		Pipeline: []map[string]interface{}{{"type": "filter"}},
		StartMs:  0,
		EndMs:    60_000,
		Limit:    10_000,
	})
	if err != nil {
		t.Fatalf("MakeLogSearchAPI: %v", err)
	}
	defer resp.Body.Close()

	if got := (*body)["limit"]; got != float64(LogSearchMaxSampleSize) {
		t.Errorf("limit = %v, want %d", got, LogSearchMaxSampleSize)
	}
}

func TestMakeLogSearchAPI_RejectsUnprefixedIndex(t *testing.T) {
	srv, _, _ := captureLogSearchBody(t)
	cfg := logSearchTestCfg(t, srv.URL)

	_, err := MakeLogSearchAPI(context.Background(), srv.Client(), cfg, LogSearchRequest{
		Pipeline: []map[string]interface{}{{"type": "filter"}},
		StartMs:  0,
		EndMs:    60_000,
		Index:    "my_index",
	})
	if err == nil {
		t.Fatal("a bare index name must be rejected before the request is sent")
	}
}

func TestMakeLogSearchAPI_ReturnsNon200ForCallerToSanitize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"limit is not applicable to an aggregate or dataframe query"}`))
	}))
	defer srv.Close()
	cfg := logSearchTestCfg(t, srv.URL)

	resp, err := MakeLogSearchAPI(context.Background(), srv.Client(), cfg, LogSearchRequest{
		Pipeline: []map[string]interface{}{{"type": "filter"}},
		StartMs:  0,
		EndMs:    60_000,
	})
	if err != nil {
		t.Fatalf("400 must return the response so the caller can sanitize: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func decodeLogSearchBody(t *testing.T, payload string) map[string]any {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload))
	}))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer resp.Body.Close()

	out, err := DecodeLogSearchResponse(resp)
	if err != nil {
		t.Fatalf("DecodeLogSearchResponse: %v", err)
	}
	return out
}

func TestDecodeLogSearchResponse_LiftsQueryResultToTopLevel(t *testing.T) {
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[]}]}},
		"total_matching_lines": 42,
		"logs_truncated": true,
		"search_stats": {"bucket_seconds": 60, "chunks_planned": 3}
	}`)

	// data.result must sit exactly where the chunked path leaves it, so nothing
	// downstream can tell which path ran.
	data, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("data missing or wrong type: %#v", out["data"])
	}
	if data["resultType"] != "streams" {
		t.Errorf("resultType = %v, want streams", data["resultType"])
	}
	if result, ok := data["result"].([]any); !ok || len(result) != 1 {
		t.Errorf("data.result = %#v, want 1 element", data["result"])
	}
	if _, present := out["query_result"]; present {
		t.Error("query_result must be lifted, not nested")
	}
	if out["total_matching_lines"] != 42 {
		t.Errorf("total_matching_lines = %v, want 42", out["total_matching_lines"])
	}
	if out["logs_truncated"] != true {
		t.Errorf("logs_truncated = %v, want true", out["logs_truncated"])
	}
	if _, present := out["search_stats"]; !present {
		t.Error("search_stats must pass through")
	}
}

func TestDecodeLogSearchResponse_SummarizesVolume(t *testing.T) {
	// Two series over the same three buckets. Counts are strings, in both the
	// integer and the float spelling ClickHouse produces.
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[]}},
		"total_matching_lines": 60,
		"search_stats": {"bucket_seconds": 60},
		"volume": [
			{"metric":{"a":"1"},"values":[[100,"5"],[160,"20"],[220,"0"]]},
			{"metric":{"a":"2"},"values":[[100,"5.000000"],[160,"30"],[220,"0"]]}
		]
	}`)

	summary, ok := out["volume_summary"].(map[string]any)
	if !ok {
		t.Fatalf("volume_summary missing or wrong type: %#v", out["volume_summary"])
	}
	// Bucket 220 sums to zero across both series and is not "with data".
	if summary["buckets_with_data"] != 2 {
		t.Errorf("buckets_with_data = %v, want 2", summary["buckets_with_data"])
	}

	densest, ok := summary["densest"].([]map[string]any)
	if !ok {
		t.Fatalf("densest missing or wrong type: %#v", summary["densest"])
	}
	if len(densest) != 2 {
		t.Fatalf("densest has %d entries, want 2", len(densest))
	}
	// Series are summed per bucket, and the densest comes first.
	if densest[0]["start"] != int64(160) || densest[0]["count"] != float64(50) {
		t.Errorf("densest[0] = %#v, want start 160 count 50", densest[0])
	}
	// end is derived from search_stats.bucket_seconds, not duplicated into the summary.
	if densest[0]["end"] != int64(220) {
		t.Errorf("densest[0].end = %v, want 220", densest[0]["end"])
	}
	if densest[1]["start"] != int64(100) || densest[1]["count"] != float64(10) {
		t.Errorf("densest[1] = %#v, want start 100 count 10", densest[1])
	}
	if _, present := summary["bucket_seconds"]; present {
		t.Error("bucket_seconds belongs to search_stats and must not be duplicated")
	}
}

func TestDecodeLogSearchResponse_KeepsDensestFive(t *testing.T) {
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[]}},
		"search_stats": {"bucket_seconds": 60},
		"volume": [{"metric":{},"values":[
			[100,"1"],[160,"2"],[220,"3"],[280,"4"],[340,"5"],[400,"6"],[460,"7"]
		]}]
	}`)

	summary := out["volume_summary"].(map[string]any)
	densest := summary["densest"].([]map[string]any)
	if len(densest) != 5 {
		t.Fatalf("densest has %d entries, want 5", len(densest))
	}
	if densest[0]["count"] != float64(7) {
		t.Errorf("densest[0].count = %v, want 7", densest[0]["count"])
	}
	if summary["buckets_with_data"] != 7 {
		t.Errorf("buckets_with_data = %v, want 7", summary["buckets_with_data"])
	}
}

func TestDecodeLogSearchResponse_NumericVolumeCountStillReturnsLogLines(t *testing.T) {
	// A count arriving as a bare JSON number instead of the usual stringified
	// float must not sink the search: the log lines are the product, volume is
	// advisory.
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[]}]}},
		"volume": [{"metric":{"a":"1"},"values":[[100,412]]}]
	}`)

	data, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("data missing or wrong type: %#v", out["data"])
	}
	if result, ok := data["result"].([]any); !ok || len(result) != 1 {
		t.Errorf("data.result = %#v, want 1 element", data["result"])
	}
	// A numeric count is now tolerated by logBucketCount.UnmarshalJSON, so the
	// series parses cleanly and volume_summary is present.
	summary, ok := out["volume_summary"].(map[string]any)
	if !ok {
		t.Fatalf("volume_summary missing or wrong type: %#v", out["volume_summary"])
	}
	if summary["buckets_with_data"] != 1 {
		t.Errorf("buckets_with_data = %v, want 1", summary["buckets_with_data"])
	}
}

func TestDecodeLogSearchResponse_MalformedVolumeDropsSummaryButKeepsLogLines(t *testing.T) {
	cases := map[string]string{
		"bucket pair with three elements": `{
			"query_result": {"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[]}]}},
			"volume": [{"metric":{"a":"1"},"values":[[100,"5","extra"]]}]
		}`,
		"volume not an array": `{
			"query_result": {"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[]}]}},
			"volume": {"not":"an array"}
		}`,
	}

	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			out := decodeLogSearchBody(t, payload)

			data, ok := out["data"].(map[string]any)
			if !ok {
				t.Fatalf("data missing or wrong type: %#v", out["data"])
			}
			if result, ok := data["result"].([]any); !ok || len(result) != 1 {
				t.Errorf("data.result = %#v, want 1 element", data["result"])
			}
			if _, present := out["volume_summary"]; present {
				t.Error("volume_summary must be absent when volume is structurally malformed")
			}
		})
	}
}

func TestDecodeLogSearchResponse_FloatTotalMatchingLinesStillReturnsLogLines(t *testing.T) {
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[]}]}},
		"total_matching_lines": 42.0
	}`)

	data, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("data missing or wrong type: %#v", out["data"])
	}
	if result, ok := data["result"].([]any); !ok || len(result) != 1 {
		t.Errorf("data.result = %#v, want 1 element", data["result"])
	}
	if out["total_matching_lines"] != 42 {
		t.Errorf("total_matching_lines = %v, want 42", out["total_matching_lines"])
	}
}

func TestDecodeLogSearchResponse_FloatTimestampAndNumericCountParse(t *testing.T) {
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"streams","result":[]}},
		"search_stats": {"bucket_seconds": 60},
		"volume": [{"metric":{"a":"1"},"values":[[100.5,412]]}]
	}`)

	summary, ok := out["volume_summary"].(map[string]any)
	if !ok {
		t.Fatalf("volume_summary missing or wrong type: %#v", out["volume_summary"])
	}
	densest, ok := summary["densest"].([]map[string]any)
	if !ok || len(densest) != 1 {
		t.Fatalf("densest = %#v, want 1 entry", summary["densest"])
	}
	if densest[0]["start"] != int64(100) {
		t.Errorf("start = %v, want 100 (float timestamp truncated)", densest[0]["start"])
	}
	if densest[0]["count"] != float64(412) {
		t.Errorf("count = %v, want 412 (numeric count parsed)", densest[0]["count"])
	}
}

func TestDecodeLogSearchResponse_AggregateOmitsExtras(t *testing.T) {
	// An aggregate query gets no volume, no total, no truncation flag. Their
	// absence is meaningful and must survive.
	out := decodeLogSearchBody(t, `{
		"query_result": {"status":"success","data":{"resultType":"matrix","result":[{"metric":{"count":7},"values":[]}]}},
		"search_stats": {"strategy":"direct"}
	}`)

	for _, key := range []string{"volume_summary", "total_matching_lines", "logs_truncated"} {
		if _, present := out[key]; present {
			t.Errorf("%s must be absent for an aggregate query", key)
		}
	}
	data := out["data"].(map[string]any)
	if data["resultType"] != "matrix" {
		t.Errorf("resultType = %v, want matrix", data["resultType"])
	}
}

// Hardening: today's endpoint always sends query_result. If that ever slips,
// an absent one used to read as "no logs matched" and a null one panicked.
func TestDecodeLogSearchResponse_RejectsUnusableQueryResult(t *testing.T) {
	for name, body := range map[string]string{
		"absent":     `{"total_matching_lines":42,"search_stats":{"bucket_seconds":60}}`,
		"null":       `{"query_result":null,"total_matching_lines":42}`,
		"non_object": `{"query_result":[],"total_matching_lines":42}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, err := DecodeLogSearchResponse(&http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			})
			if err == nil {
				t.Fatalf("want an error, got result %#v", out)
			}
			if out != nil {
				t.Errorf("result = %#v, want nil alongside the error", out)
			}
		})
	}
}

// An envelope that decodes but carries no result set must fail. `{}` used to
// pass the object check and reach the caller as zero logs, which is
// indistinguishable from a search that genuinely matched nothing.
func TestDecodeLogSearchResponse_RejectsResultlessEnvelope(t *testing.T) {
	for name, body := range map[string]string{
		"empty_object":   `{"query_result":{}}`,
		"no_data":        `{"query_result":{"status":"success"}}`,
		"no_result_type": `{"query_result":{"data":{"result":[]}}}`,
		"no_result_key":  `{"query_result":{"data":{"resultType":"streams"}}}`,
		"object_result":  `{"query_result":{"data":{"resultType":"streams","result":{}}}}`,
		"string_result":  `{"query_result":{"data":{"resultType":"streams","result":"x"}}}`,
		"number_result":  `{"query_result":{"data":{"resultType":"matrix","result":3}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeLogSearchResponse(&http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
			}); err == nil {
				t.Fatal("want an error")
			}
		})
	}

	// A null result is the legitimate empty-streams shape and must still pass.
	out, err := DecodeLogSearchResponse(&http.Response{
		StatusCode: http.StatusOK,
		Body: io.NopCloser(strings.NewReader(
			`{"query_result":{"data":{"resultType":"streams","result":null}}}`)),
	})
	if err != nil {
		t.Fatalf("empty streams must decode: %v", err)
	}
	if _, ok := out["data"]; !ok {
		t.Errorf("out = %#v, want the envelope lifted", out)
	}
}

// json.Marshal fails outright on NaN and Inf, so a single non-finite bucket
// would sink the whole tool response at output time. The series is dropped and
// the rest of the summary survives.
func TestDecodeLogSearchResponse_DropsNonFiniteVolume(t *testing.T) {
	body := `{"query_result":{"data":{"resultType":"streams","result":[]}},
		"volume":[
			{"metric":{"a":"1"},"values":[[1700000000,"NaN"],[1700000060,"5"]]},
			{"metric":{"a":"2"},"values":[[1700000060,"7"]]}
		],
		"search_stats":{"bucket_seconds":60}}`
	out, err := DecodeLogSearchResponse(&http.Response{
		StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))})
	if err != nil {
		t.Fatalf("a bad series must not fail the search: %v", err)
	}
	if _, err := json.Marshal(out); err != nil {
		t.Fatalf("result must be marshalable: %v", err)
	}
	summary, ok := out["volume_summary"].(map[string]any)
	if !ok {
		t.Fatalf("volume_summary = %#v, want the surviving series summarised", out["volume_summary"])
	}
	if summary["buckets_with_data"] != 1 {
		t.Errorf("buckets_with_data = %v, want 1 (only the finite series)", summary["buckets_with_data"])
	}
}

func TestSkipFailedSearchChunks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stats       map[string]any
		wantSkipped string
	}{
		{name: "no stats", stats: nil},
		{name: "no failures field", stats: map[string]any{"chunks_planned": 6.0}},
		{name: "zero failures", stats: map[string]any{"chunks_planned": 6.0, "chunks_failed": 0.0}},
		{name: "failures of planned", stats: map[string]any{"chunks_planned": 6.0, "chunks_failed": 2.0}, wantSkipped: "2 of 6 server-side search chunks failed"},
		{name: "failures without planned", stats: map[string]any{"chunks_failed": 1.0}, wantSkipped: "1 server-side search chunks failed"},
		{name: "non-numeric failures", stats: map[string]any{"chunks_failed": "2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var env ResultEnvelope
			SkipFailedSearchChunks(tc.stats, &env)
			if tc.wantSkipped == "" {
				if !env.IsEmpty() {
					t.Fatalf("envelope = %+v, want empty", env)
				}
				return
			}
			if !env.Partial || len(env.Skipped) != 1 || !strings.HasPrefix(env.Skipped[0], tc.wantSkipped) {
				t.Fatalf("envelope = %+v, want partial with skipped %q", env, tc.wantSkipped)
			}
		})
	}
}

func TestDecodeLogSearchResponse_OutOfRangeAdvisoryNumbersKeepLogs(t *testing.T) {
	// A number float64 cannot hold is only fatal where it is decoded; in a
	// discarded or malformed advisory field it must not sink the log lines.
	const result = `"query_result":{"data":{"resultType":"streams","result":[{"stream":{},"values":[["100","kept"]],"n":7}]}}`
	cases := []struct {
		name      string
		body      string
		wantCount float64 // densest volume count; 0 means no volume_summary
	}{
		{name: "scalar_volume", body: `{` + result + `,"volume":1e400}`},
		{name: "object_volume", body: `{` + result + `,"volume":{"a":[1e400]}}`},
		{name: "unknown_scalar_field", body: `{` + result + `,"extra":1e400}`},
		{name: "unknown_nested_field", body: `{"extra":{"a":[1e400]},` + result + `}`},
		{name: "overflowing_count_in_series", body: `{` + result + `,"volume":[{"metric":{},"values":[[100,1e400]]}]}`},
		{
			name:      "overflowing_series_beside_valid_series",
			body:      `{` + result + `,"volume":[1e400,{"metric":{"a":1e400},"values":[[100,2]]},{"metric":{},"values":[[100,3]]}]}`,
			wantCount: 3,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := DecodeLogSearchResponse(&http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			})
			if err != nil {
				t.Fatalf("DecodeLogSearchResponse: %v", err)
			}
			rows := out["data"].(map[string]any)["result"].([]any)
			if len(rows) != 1 {
				t.Fatalf("result = %#v, want the one stream", rows)
			}
			if n := rows[0].(map[string]any)["n"]; n != float64(7) {
				t.Errorf("query_result number = %#v, want float64(7)", n)
			}
			summary, hasVol := out["volume_summary"].(map[string]any)
			if hasVol != (tc.wantCount != 0) {
				t.Fatalf("volume_summary = %#v, want present=%v", out["volume_summary"], tc.wantCount != 0)
			}
			if hasVol {
				densest := summary["densest"].([]map[string]any)
				if len(densest) != 1 || densest[0]["count"] != tc.wantCount {
					t.Fatalf("densest = %#v, want single count %v", densest, tc.wantCount)
				}
			}
		})
	}
}

func TestDecodeLogSearchResponse_EdgeCasesAndCorruptJSON(t *testing.T) {
	cases := []struct {
		name      string
		body      string
		wantErr   bool
		wantVol   bool
		wantCount float64
		wantTotal any
		wantTrunc any
	}{
		{
			name:    "corrupt_json",
			body:    `{"query_result":{"data":{"resultType":"streams","result":[`,
			wantErr: true,
		},
		{
			name:    "null_envelope",
			body:    `null`,
			wantErr: true,
		},
		{
			name:      "escaped_string_count_and_float_ts",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"search_stats":{"bucket_seconds":60},"volume":[{"metric":{"a":"1"},"values":[[100.9,"\u0034\u0032.5"]]}]}`,
			wantVol:   true,
			wantCount: 42.5,
		},
		{
			name:      "escaped_series_key",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[{"m\u0065tric":{"a":"1"},"val\u0075es":[[100,7]]}]}`,
			wantVol:   true,
			wantCount: 7,
		},
		{
			name:      "mixed_valid_and_malformed_series",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[{"metric":{"a":"1"},"values":[[100,"5"],[160,"bad"]]},{"metric":{"a":"2"},"values":[[160,9]]},{"metric":123,"values":[[220,1]]}]}`,
			wantVol:   true,
			wantCount: 9,
		},
		{
			name:      "malformed_advisory_fields_dropped",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"total_matching_lines":"oops","logs_truncated":"yes","search_stats":["bad"],"volume":[{"metric":{},"values":[[100,"NaN"]]}]}`,
			wantVol:   false,
			wantTotal: nil,
			wantTrunc: nil,
		},
		{
			name:      "null_metric_label_kept",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[{"metric":{"a":null,"b":"1"},"values":[[100,5]]}]}`,
			wantVol:   true,
			wantCount: 5,
		},
		{
			name:      "null_series_is_empty_series",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[null]}`,
			wantVol:   true,
			wantCount: 0,
		},
		{
			name:      "null_series_alongside_valid_series",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[null,{"metric":{},"values":[[100,4]]}]}`,
			wantVol:   true,
			wantCount: 4,
		},
		{
			name:      "duplicate_query_result_and_volume_last_wins",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[1]}},"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[{"metric":{},"values":[[100,99]]}],"volume":[{"metric":{},"values":[[200,3]]}]}`,
			wantVol:   true,
			wantCount: 3,
		},
		{
			name:      "all_zero_valid_series_keeps_empty_summary",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"volume":[{"metric":{},"values":[[100,0]]}]}`,
			wantVol:   true,
			wantCount: 0,
		},
		{
			name:      "volume_before_search_stats",
			body:      `{"volume":[{"metric":{},"values":[[100,"8"]]}],"query_result":{"data":{"resultType":"streams","result":[]}},"search_stats":{"bucket_seconds":30}}`,
			wantVol:   true,
			wantCount: 8,
		},
		{
			name:      "logs_truncated_false_preserved",
			body:      `{"query_result":{"data":{"resultType":"streams","result":[]}},"logs_truncated":false,"total_matching_lines":0}`,
			wantVol:   false,
			wantTotal: 0,
			wantTrunc: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := DecodeLogSearchResponse(&http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %#v", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeLogSearchResponse: %v", err)
			}
			summary, hasVol := out["volume_summary"].(map[string]any)
			if hasVol != tc.wantVol {
				t.Fatalf("has volume_summary = %v, want %v (%#v)", hasVol, tc.wantVol, out["volume_summary"])
			}
			if tc.wantVol {
				densest := summary["densest"].([]map[string]any)
				if tc.wantCount == 0 {
					if summary["buckets_with_data"] != 0 || len(densest) != 0 {
						t.Fatalf("expected empty summary, got %#v", summary)
					}
				} else if len(densest) != 1 || densest[0]["count"] != tc.wantCount {
					t.Fatalf("densest = %#v, want single count %v", densest, tc.wantCount)
				}
			}
			if tc.name == "volume_before_search_stats" {
				densest := summary["densest"].([]map[string]any)
				if densest[0]["end"] != int64(130) {
					t.Fatalf("end = %v, want 130", densest[0]["end"])
				}
			}
			if tc.name == "malformed_advisory_fields_dropped" {
				for _, k := range []string{"total_matching_lines", "logs_truncated", "search_stats"} {
					if _, present := out[k]; present {
						t.Errorf("%s should be dropped", k)
					}
				}
			}
			if tc.wantTotal != nil && out["total_matching_lines"] != tc.wantTotal {
				t.Errorf("total_matching_lines = %#v, want %#v", out["total_matching_lines"], tc.wantTotal)
			}
			if tc.wantTrunc != nil && out["logs_truncated"] != tc.wantTrunc {
				t.Errorf("logs_truncated = %#v, want %#v", out["logs_truncated"], tc.wantTrunc)
			}
		})
	}
}

func TestDecodeLogSearchResponse_NonObjectOmitsUpstreamValue(t *testing.T) {
	const secret = "sensitive-upstream-payload-value"
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "json_string", body: `"` + secret + `"`},
		{name: "json_array", body: `["` + secret + `"]`},
		{name: "json_number", body: `123456789`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeLogSearchResponse(&http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			})
			if err == nil {
				t.Fatal("expected error for non-object JSON response")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked upstream value: %v", err)
			}
			if !strings.Contains(err.Error(), "expected object, got ") {
				t.Fatalf("unexpected error diagnostic: %v", err)
			}
		})
	}
}
