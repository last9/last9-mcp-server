package logs

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func refPatternText(message string) string {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") {
		return message
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
		return message
	}
	for _, key := range patternJSONMessageKeys {
		if text, ok := body[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return message
}

func refTruncatePatternText(message string) string {
	runes := []rune(message)
	if len(runes) <= maxPatternTextRunes {
		return message
	}
	return string(runes[:maxPatternTextRunes]) + "…"
}

func refServiceLogsMetadataMap(t *testing.T, logs *ServiceLogsResponse) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(logs)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal(err)
	}
	delete(out, "logs")
	return out
}

func TestServiceLogsMetadataMapMatchesJSONRoundTrip(t *testing.T) {
	zero := 0
	falseVal := false
	cases := []*ServiceLogsResponse{
		{
			Service:   "api",
			StartTime: "2026-01-01T00:00:00Z",
			EndTime:   "2026-01-01T01:00:00Z",
			Count:     2,
			Logs: []LogEntry{
				{Timestamp: "2026-01-01T00:00:01Z", Message: "a", Severity: "INFO"},
				{Timestamp: "2026-01-01T00:00:02Z", Message: "b", Severity: "ERROR"},
			},
			SearchStats:    map[string]any{},
			RawLimit:       nil,
			OutcomeSummary: map[string]any{},
		},
		{
			Service:            "api",
			StartTime:          "2026-01-01T00:00:00Z",
			EndTime:            "2026-01-01T01:00:00Z",
			Count:              1,
			Logs:               []LogEntry{{Timestamp: "2026-01-01T00:00:01Z", Message: "a"}},
			HTTPStatusField:    "attributes['http.status_code']",
			TotalMatchingLines: &zero,
			LogsTruncated:      &falseVal,
			SearchStats:        map[string]any{"chunks_failed": 0},
			RawLimit:           map[string]any{"max_bytes": maxRawResultBytes},
			OutcomeSummary:     map[string]any{"5xx": 2},
			Hint:               "sample hint",
			WindowSource:       "default",
			WindowMinutes:      60,
			coverageStatus:     "complete",
		},
	}
	for i, tc := range cases {
		gotJSON, err := json.MarshalIndent(serviceLogsMetadataMap(tc), "", "  ")
		if err != nil {
			t.Fatalf("case %d marshal got: %v", i, err)
		}
		wantJSON, err := json.MarshalIndent(refServiceLogsMetadataMap(t, tc), "", "  ")
		if err != nil {
			t.Fatalf("case %d marshal want: %v", i, err)
		}
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("case %d mismatch:\ngot:\n%s\nwant:\n%s", i, gotJSON, wantJSON)
		}
	}
}

func TestRawResultSizeMatchesJSONMarshal(t *testing.T) {
	info := &mcp.Implementation{Name: "last9-mcp", Version: "1.2.3"}
	cases := []*mcp.CallToolResult{
		{Content: []mcp.Content{&mcp.TextContent{Text: `{"hello":"<world>&\"é\n"}`}}},
		{Meta: mcp.Meta{"reference_url": "https://example.com?a=1&b=2"}, Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 1024)}}},
		{Meta: mcp.Meta{mcp.MetaKeyServerInfo: &mcp.Implementation{Name: "custom", Version: "0.0.1"}}, Content: []mcp.Content{&mcp.TextContent{Text: "kept"}}},
		{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "err"}}},
	}
	for i, res := range cases {
		for _, impl := range []*mcp.Implementation{nil, info} {
			got, err := rawResultSize(res, impl)
			if err != nil {
				t.Fatalf("case %d rawResultSize: %v", i, err)
			}
			projected := *res
			if impl != nil {
				projected.Meta = mapsClone(res.Meta)
				if _, ok := projected.Meta[mcp.MetaKeyServerInfo]; !ok {
					projected.Meta[mcp.MetaKeyServerInfo] = impl
				}
			}
			encoded, err := json.Marshal(&projected)
			if err != nil {
				t.Fatalf("case %d json.Marshal: %v", i, err)
			}
			want := len(encoded) + sdkResultTypeBytes
			if got != want {
				t.Fatalf("case %d (impl=%v): got %d, want %d", i, impl != nil, got, want)
			}
		}
	}
}

func refRawResultSize(result *mcp.CallToolResult, info *mcp.Implementation) (int, error) {
	projected := *result
	if info != nil {
		projected.Meta = mapsClone(result.Meta)
		if _, ok := projected.Meta[mcp.MetaKeyServerInfo]; !ok {
			projected.Meta[mcp.MetaKeyServerInfo] = info
		}
	}
	encoded, err := json.Marshal(&projected)
	return len(encoded) + sdkResultTypeBytes, err
}

type refBoundRequest struct {
	full   *mcp.CallToolResult
	budget rawResultBudget
	info   *mcp.Implementation
	prefix func(int) (*mcp.CallToolResult, error)
}

// refBoundRawResult is boundRawResult before this PR: it always sizes full and has no upper bound.
func refBoundRawResult(req refBoundRequest) (*mcp.CallToolResult, error) {
	full, budget, info, prefix := req.full, req.budget, req.info, req.prefix
	n, err := refRawResultSize(full, info)
	if err != nil {
		return nil, err
	}
	if n <= maxRawResultBytes {
		return full, nil
	}
	var best *mcp.CallToolResult
	first := full
	for low, high := 1, budget.count; low <= high; {
		mid := low + (high-low)/2
		candidate, err := prefix(mid)
		if err != nil {
			return nil, err
		}
		if mid == 1 {
			first = candidate
		}
		n, err := refRawResultSize(candidate, info)
		if err != nil {
			return nil, err
		}
		if n <= maxRawResultBytes {
			best = candidate
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	if best != nil {
		return best, nil
	}
	contentOnly := *first
	contentOnly.Meta = nil
	contentSize, err := refRawResultSize(&contentOnly, nil)
	if err != nil {
		return nil, err
	}
	message := "No log entries returned because response metadata exceeds the 32000-byte response limit. Open logs in the UI."
	if contentSize > maxRawResultBytes {
		message = fmt.Sprintf("No log entries returned because a single fetched log entry is larger than the 32000-byte response limit (fetched entries: %d). ", budget.count)
		if budget.responseMode == logResponseModeRaw {
			message += `Retry with response_mode: "summary". `
		}
		message += "To avoid returning whole log bodies, use get_logs with a pipeline that parses and aggregates or selects specific fields. You can also open logs in the UI."
	}
	fallback := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
	n, err = refRawResultSize(fallback, info)
	if err != nil {
		return nil, err
	}
	if n > maxRawResultBytes {
		return nil, fmt.Errorf("server metadata exceeds the 32000-byte log response limit")
	}
	return fallback, nil
}

// Pins boundRawResult's shortcuts (skip sizing full when its text is over the cap,
// no Meta clone when server info is present) to the legacy result. Prefixes grow
// one byte per entry, so a one-byte size error changes which prefix wins.
func TestBoundRawResultMatchesLegacy(t *testing.T) {
	info := &mcp.Implementation{Name: "last9-mcp", Version: "1.2.3"}
	ownInfo := &mcp.Implementation{Name: "custom-" + strings.Repeat("s", 200), Version: "0.0.1"}
	refMeta := mcp.Meta{"reference_url": "https://app.last9.io/v2/organizations/last9/logs"}
	ownInfoMeta := mcp.Meta{"reference_url": refMeta["reference_url"], mcp.MetaKeyServerInfo: ownInfo}

	for _, tc := range []struct {
		name      string
		meta      mcp.Meta
		entryText func(n int) string
		extra     []mcp.Content
		count     int
	}{
		{"text_alone_over_cap", refMeta, oneBytePerEntry, nil, 40000},
		{"text_at_cap", refMeta, oneBytePerEntry, nil, maxRawResultBytes},
		{"text_under_cap_fits", refMeta, oneBytePerEntry, nil, 31000},
		{"text_under_cap_meta_pushes_over", refMeta, oneBytePerEntry, nil, 31950},
		{"second_block_over_cap", refMeta, oneBytePerEntry, []mcp.Content{&mcp.TextContent{Text: strings.Repeat("b", 33000)}}, 10},
		{"own_server_info_over_cap", ownInfoMeta, oneBytePerEntry, nil, 40000},
		{"own_server_info_at_boundary", ownInfoMeta, oneBytePerEntry, nil, 31700},
		{"own_server_info_fits", ownInfoMeta, oneBytePerEntry, nil, 31000},
		{"nil_meta_over_cap", nil, oneBytePerEntry, nil, 40000},
		{"every_prefix_over_cap", refMeta, func(n int) string { return strings.Repeat("é", 17000+n) }, nil, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := func(n int) (*mcp.CallToolResult, error) {
				content := append([]mcp.Content{&mcp.TextContent{Text: tc.entryText(n)}}, tc.extra...)
				return &mcp.CallToolResult{Meta: tc.meta, Content: content}, nil
			}
			full, _ := prefix(tc.count)
			budget := rawResultBudget{count: tc.count, responseMode: logResponseModeRaw}
			metaBefore := maps.Clone(tc.meta)

			got, err := boundRawResult(full, budget, info, prefix)
			if err != nil {
				t.Fatal(err)
			}
			want, err := refBoundRawResult(refBoundRequest{full: full, budget: budget, info: info, prefix: prefix})
			if err != nil {
				t.Fatal(err)
			}
			if (got == full) != (want == full) {
				t.Fatalf("returned full: got %v, want %v", got == full, want == full)
			}
			gotEnc, _ := json.Marshal(got)
			wantEnc, _ := json.Marshal(want)
			if string(gotEnc) != string(wantEnc) {
				t.Fatalf("bound result mismatch (got %d bytes, want %d bytes)", len(gotEnc), len(wantEnc))
			}
			if !reflect.DeepEqual(tc.meta, metaBefore) {
				t.Fatalf("caller meta mutated: got %v, want %v", tc.meta, metaBefore)
			}
		})
	}
}

func oneBytePerEntry(n int) string { return strings.Repeat("a", n) }

func TestBoundServiceLogsRawResultMatchesLegacy(t *testing.T) {
	base := benchServiceLogsResponse(400)
	base.coverageStatus = "complete"
	base.Logs[2].Timestamp = "not-a-timestamp"
	bounds := serviceLogsScope{
		start: time.UnixMilli(summaryTestStartMs).UTC(),
		end:   time.UnixMilli(summaryTestEndMs).UTC(),
	}
	info := &mcp.Implementation{Name: "last9-mcp", Version: "1.0.0"}
	meta := mcp.Meta{"reference_url": "https://app.last9.io/v2/organizations/last9/logs"}
	envQueryHashes := map[string]string{}

	for _, tc := range []struct {
		name string
		logs *ServiceLogsResponse
		req  *mcp.CallToolRequest
		env  string
	}{
		{"all_valid_no_tz", benchServiceLogsResponse(400), &mcp.CallToolRequest{}, ""},
		{"with_invalid_timestamp", base, &mcp.CallToolRequest{}, ""},
		{"with_timezone", benchServiceLogsResponse(400), timezoneRequest(), ""},
		{"oversized_first_entry", &ServiceLogsResponse{
			Service: "api", Count: 2,
			Logs: []LogEntry{
				{Timestamp: "2023-11-14T22:13:20Z", Message: strings.Repeat("é", 40000)},
				{Timestamp: "2023-11-14T22:13:21Z", Message: "small"},
			},
		}, &mcp.CallToolRequest{}, ""},
		{"env_production", benchServiceLogsResponse(400), &mcp.CallToolRequest{}, "production"},
		{"env_staging", benchServiceLogsResponse(400), &mcp.CallToolRequest{}, "staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := addServiceLogsEnvFilter(buildServiceLogsQuery("api", []string{"ERROR"}, nil), tc.env)
			rawMap, rawRows, rawRowsComplete := buildServiceLogsProjection(tc.req, tc.logs)
			rawJSON, err := json.Marshal(rawMap)
			if err != nil {
				t.Fatal(err)
			}
			full := &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: string(rawJSON)}}}
			got, err := boundServiceLogsRawResult(full, serviceLogsBoundRequest{
				req: tc.req, logs: tc.logs, rows: rawRows, rowsComplete: rawRowsComplete,
				meta: meta, query: query, bounds: bounds, limit: 400, info: info,
				args: GetServiceLogsArgs{ResponseMode: logResponseModeRaw},
			})
			if err != nil {
				t.Fatal(err)
			}
			count := len(tc.logs.Logs)
			want, err := boundRawResult(full, rawResultBudget{count: count, responseMode: logResponseModeRaw}, info, func(n int) (*mcp.CallToolResult, error) {
				limited := *tc.logs
				limited.Logs = tc.logs.Logs[:n]
				limited.Count = n
				truncated := true
				limited.LogsTruncated = &truncated
				limited.RawLimit = map[string]any{"returned_entries": n, "fetched_entries": count, "max_bytes": maxRawResultBytes}
				limited.Hint = withUnfilteredServiceLogsHint(rawLimitHint(n, count, 400), GetServiceLogsArgs{ResponseMode: logResponseModeRaw})
				limited.coverageStatus = "partial"
				limited.envelope.Trim(count-n, maxRawResultBytes)
				projected := refServiceLogsMetadataMap(t, &limited)
				rows, metadata := projectEntries(tc.req, limited.Logs)
				projected["rows"] = rows
				if metadata != nil {
					projected["l9_time"] = metadata
				}
				encoded, err := json.Marshal(projected)
				if err != nil {
					return nil, err
				}
				limitedMeta := mapsClone(meta)
				if coverage := serviceLogsCoverage(&limited, query, bounds); coverage != nil {
					limitedMeta["last9/coverage"] = coverage
				}
				limitedResult := utils.EnvelopeToolResult(string(encoded), limited.envelope)
				limitedResult.Meta = limitedMeta
				return limitedResult, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			gotEnc, _ := json.Marshal(got)
			wantEnc, _ := json.Marshal(want)
			if string(gotEnc) != string(wantEnc) {
				t.Fatalf("bound result mismatch:\ngot:  %s\nwant: %s", gotEnc, wantEnc)
			}
			if coverage, ok := got.Meta["last9/coverage"].(map[string]any); ok {
				envQueryHashes[tc.env] = coverage["attempted_scope"].(map[string]any)["query_sha256"].(string)
			}
		})
	}
	// Coverage is computed once per call, so it must still carry the env-scoped query.
	if len(envQueryHashes) != 3 || envQueryHashes[""] == envQueryHashes["production"] || envQueryHashes["production"] == envQueryHashes["staging"] {
		t.Fatalf("coverage query hashes not distinct per env: %v", envQueryHashes)
	}
}

func TestSummaryBudgetMathMatchesFormatJSON(t *testing.T) {
	cases := []map[string]any{
		{"summary": logSummary{LinesSummarized: 10, SeverityCounts: map[string]int{"INFO": 10}, Hint: logSummaryHint}},
		{
			"a_first":    "line1\nline2\n<html>&\"quote\"",
			"m_nested":   map[string]any{"k": []any{1, "é", map[string]any{"x": true}}, "empty": map[string]any{}},
			"summary":    logSummary{LinesSummarized: 5, DroppedFields: []string{"z"}, SeverityCounts: map[string]int{"ERROR": 5}},
			"z_last_key": []string{"alpha", "beta"},
		},
	}
	for i, m := range cases {
		summary := m["summary"].(logSummary)
		sizes := measureRetainedMetadata(m)
		if !sizes.exact {
			t.Fatalf("case %d: expected exact sizes", i)
		}
		got, ok := summarizedJSONBytes(sizes, summary)
		if !ok {
			t.Fatalf("case %d: expected summarized size", i)
		}
		want := len(formatJSON(m))
		if got != want {
			t.Fatalf("case %d: got %d bytes, want %d\n%s", i, got, want, formatJSON(m))
		}
		for _, item := range sizes.keys {
			if gotFlat := item.flatSize; gotFlat != len(formatJSON(m[item.key])) {
				t.Fatalf("case %d key %q: flatSize=%d, want %d", i, item.key, gotFlat, len(formatJSON(m[item.key])))
			}
		}
	}

	nanMeta := map[string]any{"bad": math.NaN(), "summary": logSummary{Hint: "h"}}
	if measureRetainedMetadata(nanMeta).exact {
		t.Fatal("expected exact=false for NaN value")
	}
	dropped := dropLargestMetadata(map[string]any{"big": strings.Repeat("x", maxSummaryChars), "small": 1, "bad": math.NaN()}, logSummary{})
	if _, ok := dropped["big"]; ok {
		t.Fatal("fallback dropLargestMetadata did not drop big field")
	}
}

func TestPatternTextMatchesJSONUnmarshal(t *testing.T) {
	deepObj := strings.Repeat(`{"a":`, 40) + `1` + strings.Repeat(`}`, 40)
	cases := []string{
		"",
		"plain text line",
		"{}",
		"   {   }   ",
		`{"msg":"hello world","level":"info"}`,
		`{"msg":"lower","message":"higher"}`,
		`{"err":"lower","error":"higher"}`,
		`{"msg":"first","msg":"second"}`,
		`{"msg":"first","msg":123}`,
		`{"msg":"first","msg":null}`,
		`{"msg":"   ","log":"fallback log"}`,
		`{"outer":{"msg":"nested"},"other":true}`,
		`{"MSG":"upper case ignored"}`,
		`{"trace":"line1\nline2\t\"quoted\"\\\/","msg":"clean"}`,
		`{"msg":"escaped \"quote\""}`,
		`{"msg":"\u0041\u0042"}`,
		`{"msg":"café"}`,
		`{"tags":["a",1,true,false,null,-0.5e+2],"msg":"ok"}`,
		`{"msg":"trailing comma",}`,
		`{"msg":"ok"} trailing`,
		`{"num":01,"msg":"bad leading zero"}`,
		`{"num":1.,"msg":"bad trailing dot"}`,
		`{"num":1e,"msg":"bad exponent"}`,
		`{"a":[1,2}],"msg":"mismatched bracket"}`,
		`{"msg":"unterminated`,
		`{"bad_esc":"\q","msg":"invalid escape"}`,
		`{"raw_ctrl":"` + "\x01" + `","msg":"invalid control"}`,
		`{"deep":` + deepObj + `,"msg":"deep ok"}`,
		"  \t{\"event\":\"started\"}\n",
		`{"msg":"a","a":` + strings.Repeat("[", 34) + `1` + strings.Repeat("]", 34) + `}`,
	}
	for i, input := range cases {
		if got, want := patternText(input), refPatternText(input); got != want {
			t.Errorf("case %d patternText(%q) = %q, want %q", i, input, got, want)
		}
	}
}

func TestExtractPatternJSONMessageCoversEveryMessageKey(t *testing.T) {
	fields := make([]string, 0, len(patternJSONMessageKeys))
	for _, key := range patternJSONMessageKeys {
		got, ok := extractPatternJSONMessage(`{"` + key + `":"value of ` + key + `"}`)
		if !ok || got != "value of "+key {
			t.Errorf("key %q: got (%q, %v), want fast-path value", key, got, ok)
		}
		fields = append([]string{`"` + key + `":"value of ` + key + `"`}, fields...)
	}
	// Listed in reverse, so the first key of patternJSONMessageKeys must still win.
	want := "value of " + patternJSONMessageKeys[0]
	if got, ok := extractPatternJSONMessage("{" + strings.Join(fields, ",") + "}"); !ok || got != want {
		t.Errorf("priority: got (%q, %v), want %q", got, ok, want)
	}
}

func TestTruncatePatternTextMatchesRuneSlice(t *testing.T) {
	cases := []string{
		"",
		"short",
		strings.Repeat("a", maxPatternTextRunes-1),
		strings.Repeat("a", maxPatternTextRunes),
		strings.Repeat("a", maxPatternTextRunes+1),
		strings.Repeat("é", maxPatternTextRunes),
		strings.Repeat("é", maxPatternTextRunes+1),
		strings.Repeat("🚀", maxPatternTextRunes+5),
		strings.Repeat("\xff", maxPatternTextRunes+3),
		strings.Repeat("a", maxPatternTextRunes) + "\xff\xff",
	}
	for i, input := range cases {
		if got, want := truncatePatternText(input), refTruncatePatternText(input); got != want {
			t.Errorf("case %d mismatch: len(got)=%d len(want)=%d", i, len(got), len(want))
		}
	}
}

func TestFormatLogAttributesMatchesLegacy(t *testing.T) {
	startTime, endTime := int64(1_700_000_000), int64(1_700_000_900)
	cases := [][]string{
		nil,
		{"service", "severity"},
		{"resource_host", "resource_pod"},
		{"resource_", "resource_a", "http.method", "a"},
		benchAttributesList(200),
	}
	for i, data := range cases {
		want := fmt.Sprintf("Found %d attributes in the time window (%s to %s):\n\n",
			len(data),
			time.Unix(startTime, 0).Format("2006-01-02 15:04:05"),
			time.Unix(endTime, 0).Format("2006-01-02 15:04:05"))
		var logAttrs, resAttrs []string
		for _, attr := range data {
			if len(attr) > 9 && attr[:9] == "resource_" {
				resAttrs = append(resAttrs, attr)
			} else {
				logAttrs = append(logAttrs, attr)
			}
		}
		if len(logAttrs) > 0 {
			want += fmt.Sprintf("Log Attributes (%d):\n", len(logAttrs))
			for _, attr := range logAttrs {
				want += fmt.Sprintf("  • %s\n", attr)
			}
		}
		if len(resAttrs) > 0 {
			want += fmt.Sprintf("\nResource Attributes (%d):\n", len(resAttrs))
			for _, attr := range resAttrs {
				want += fmt.Sprintf("  • %s\n", attr)
			}
		}
		if got := formatLogAttributes(data, startTime, endTime); got != want {
			t.Fatalf("case %d mismatch:\ngot:\n%s\nwant:\n%s", i, got, want)
		}
	}
}

func TestSummarySamplesMatchLinearScan(t *testing.T) {
	entries := []LogEntry{
		{Timestamp: "not-a-time", Message: "retry 1"},
		{Timestamp: "2026-01-01T00:00:05Z", Message: "retry 2"},
		{Timestamp: "2026-01-01T00:00:01Z", Message: "retry 1"},
		{Timestamp: "2026-01-01T00:00:02Z", Message: "retry 2"},
		{Timestamp: "2026-01-01T00:00:03Z", Message: "retry 3"},
	}
	patterns := mustMineLogPatterns(t, entries)
	for _, p := range patterns {
		got := summarySamples(p.samples, p.sampleTimes, maxSummaryPatternSamples)
		for i, sample := range p.samples[:min(maxSummaryPatternSamples, len(p.samples))] {
			wantTS := ""
			for _, entry := range entries {
				if entry.Message == sample {
					wantTS = entry.Timestamp
					break
				}
			}
			if got[i].Time != wantTS {
				t.Fatalf("sample %q time = %q, want %q", sample, got[i].Time, wantTS)
			}
		}
	}
}

func TestFlattenRelatedLogStreamsMatchesLegacy(t *testing.T) {
	if got, err := flattenRelatedLogStreams(nil); err != nil || len(got) != 0 {
		t.Fatalf("empty streams = %v, %v", got, err)
	}
	streams := []apilogs.RelatedLogStream{
		{Stream: map[string]string{"s": "1"}, Values: [][]string{{"20", "a"}, {"10", "first-10"}, {"-5", "neg"}}},
		{Stream: map[string]string{"s": "2"}, Values: [][]string{{"10", "second-10"}, {"9223372036854775807", "max"}}},
	}
	got, err := flattenRelatedLogStreams(streams)
	if err != nil {
		t.Fatal(err)
	}
	var want []relatedLogEntry
	for _, stream := range streams {
		for _, v := range stream.Values {
			want = append(want, relatedLogEntry{TimestampNS: v[0], Body: v[1], Stream: stream.Stream})
		}
	}
	sort.SliceStable(want, func(i, j int) bool {
		l, _ := strconv.ParseInt(want[i].TimestampNS, 10, 64)
		r, _ := strconv.ParseInt(want[j].TimestampNS, 10, 64)
		return l < r
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if _, err := flattenRelatedLogStreams([]apilogs.RelatedLogStream{{Values: [][]string{{"bad", "x"}}}}); err == nil {
		t.Fatal("expected error for invalid timestamp")
	}
	if _, err := flattenRelatedLogStreams([]apilogs.RelatedLogStream{{Values: [][]string{{"1"}}}}); err == nil {
		t.Fatal("expected error for malformed value")
	}
}
