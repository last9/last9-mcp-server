package traces

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func buildQueryRangeBenchmarkPayload(includeNestedMetricKey, aggregate bool) []byte {
	var b strings.Builder
	b.Grow(6 << 20)
	b.WriteString(`{"data":{"result":[`)
	for i := range 5000 {
		if i > 0 {
			b.WriteByte(',')
		}
		if aggregate {
			fmt.Fprintf(&b, `{"metric":{"service":"web-%d","route":"/orders/:id","p75":%d,"count":%d},"values":[[1700000000,"12"]]}`, i%20, 100+i%500, i+1)
			continue
		}
		nested := ""
		if includeNestedMetricKey {
			nested = `,"metric":"nested-attr-value"`
		}
		fmt.Fprintf(&b, `{"TraceId":"%032x","SpanId":"%016x","SpanName":"HTTP GET /orders/:id","ServiceName":"web-%d","StatusCode":"STATUS_CODE_OK","Duration":%d,"Timestamp":1700000000000000000,"attributes":{"http.method":"GET","http.route":"/orders/:id","http.status_code":200,"user.agent":"Mozilla/5.0 Benchmark","page.url":"https://example.invalid/orders/%d","session.id":"sess-%08x","view.id":"view-%08x"%s},"events":[{"name":"fetch.start","timestamp":1700000000000000000,"attributes":{"cache":"miss","attempt":1}},{"name":"fetch.end","timestamp":1700000000015000000,"attributes":{"bytes":4096,"reused":true}}]}`, i, i, i%20, 1000000+i*10, i, i, i, nested)
	}
	b.WriteString(`]}}`)
	return []byte(b.String())
}

func BenchmarkQueryRangeDecode(b *testing.B) {
	cases := []struct {
		name                   string
		includeNestedMetricKey bool
		aggregate              bool
	}{
		{name: "spans_no_metric"},
		{name: "spans_nested_metric_attr", includeNestedMetricKey: true},
		{name: "aggregate_metric", aggregate: true},
	}
	for _, tc := range cases {
		payload := buildQueryRangeBenchmarkPayload(tc.includeNestedMetricKey, tc.aggregate)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload)))
			for b.Loop() {
				var resp struct {
					Data *struct {
						Result []QueryRangeRow `json:"result"`
					} `json:"data"`
				}
				if err := json.Unmarshal(payload, &resp); err != nil {
					b.Fatal(err)
				}
				if resp.Data == nil || len(resp.Data.Result) != 5000 {
					b.Fatalf("unexpected row count: %+v", resp.Data)
				}
			}
		})
	}
}
