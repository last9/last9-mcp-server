package utils

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func buildLogSearchBenchmarkPayload(numericCounts, includeMalformed bool) []byte {
	var b strings.Builder
	b.Grow(4 << 20)
	b.WriteString(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[`)
	for i := range 5000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"stream":{"service":"api-%d","env":"prod","level":"info"},"values":[["1700000000000000000","{\"msg\":\"request handled\",\"status\":200,\"path\":\"/v1/items/%d\",\"latency_ms\":12.4}"]]}`, i%20, i)
	}
	b.WriteString(`]}},"total_matching_lines":5000,"logs_truncated":true,"search_stats":{"bucket_seconds":60,"chunks_planned":4},"volume":[`)
	for s := range 200 {
		if s > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"metric":{"service":"api-%d","level":"info"},"values":[`, s%20)
		for k := range 120 {
			if k > 0 {
				b.WriteByte(',')
			}
			ts := 1700000000 + k*60
			count := (s+1)*(k%17) + 1
			if includeMalformed && s%20 == 19 && k == 119 {
				fmt.Fprintf(&b, `[%d,"bad","extra"]`, ts)
			} else if numericCounts {
				fmt.Fprintf(&b, `[%d,%d]`, ts, count)
			} else {
				b.WriteByte('[')
				b.WriteString(strconv.Itoa(ts))
				b.WriteString(`,"`)
				b.WriteString(strconv.Itoa(count))
				b.WriteString(`.000000"]`)
			}
		}
		b.WriteString(`]}`)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func BenchmarkDecodeLogSearchResponse(b *testing.B) {
	cases := []struct {
		name             string
		numericCounts    bool
		includeMalformed bool
	}{
		{name: "string_counts", numericCounts: false},
		{name: "numeric_counts", numericCounts: true},
		{name: "string_counts_with_malformed_series", numericCounts: false, includeMalformed: true},
	}
	for _, tc := range cases {
		payload := buildLogSearchBenchmarkPayload(tc.numericCounts, tc.includeMalformed)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			for b.Loop() {
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(payload)),
				}
				out, err := DecodeLogSearchResponse(resp)
				if err != nil {
					b.Fatal(err)
				}
				if out["volume_summary"] == nil {
					b.Fatal("missing volume_summary")
				}
			}
		})
	}
}

func build422Payload() []byte {
	var b strings.Builder
	b.WriteString(`{"error":"invalid pipeline query against https://example.invalid/v1/logs?token=SECRET_VALUE_123456 with Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U: `)
	for b.Len() < 3950 {
		b.WriteString("unexpected field in filter stage; ")
	}
	b.WriteString(`","error_details":{"code":"alerting_not_enabled"}}`)
	return []byte(b.String())
}

func BenchmarkNewUpstreamHTTPError422(b *testing.B) {
	payload := build422Payload()
	b.ReportAllocs()
	b.SetBytes(int64(len(payload)))
	for b.Loop() {
		resp := &http.Response{
			StatusCode: http.StatusUnprocessableEntity,
			Body:       io.NopCloser(bytes.NewReader(payload)),
		}
		if err := NewUpstreamHTTPError(resp, "logs query"); err == nil {
			b.Fatal("expected error")
		}
	}
}
