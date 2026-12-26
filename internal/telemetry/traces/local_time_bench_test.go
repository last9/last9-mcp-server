package traces

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func benchmarkTZRequest() *mcp.CallToolRequest {
	return &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{
			Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"},
		},
	}
}

func makeBenchmarkSpanRawMessages(n int, mode string) ([]json.RawMessage, []byte) {
	items := make([]json.RawMessage, n)
	var full bytes.Buffer
	full.WriteString(`{"status":"success","data":{"resultType":"traces","result":[`)
	for i := range n {
		if i > 0 {
			full.WriteByte(',')
		}
		var raw string
		switch mode {
		case "no_trace_id":
			raw = fmt.Sprintf(
				`{"ServiceName":"checkout","count":%d,"p95_ms":%d,"attributes":{"http.method":"GET","http.route":"/cart","http.status_code":200,"env":"prod"}}`,
				100+i, 12+(i%50),
			)
		case "single_trace":
			raw = fmt.Sprintf(
				`{"TraceId":"0123456789abcdef0123456789abcdef","SpanId":"%016x","ServiceName":"checkout","SpanName":"GET /cart","Duration":%d,"Timestamp":%d,"attributes":{"http.method":"GET","http.route":"/cart","http.status_code":200,"env":"prod"}}`,
				i+1, 1000+i, 1761550000000000000+int64(i)*1000,
			)
		default:
			raw = fmt.Sprintf(
				`{"TraceId":"%032x","SpanId":"%016x","ServiceName":"checkout","SpanName":"GET /cart","Duration":%d,"Timestamp":%d,"attributes":{"http.method":"GET","http.route":"/cart","http.status_code":200,"net.peer.name":"db.internal","rpc.system":"grpc","db.system":"postgresql","k8s.pod.name":"checkout-7f9d"},"events":[{"Timestamp":"2025-10-27T07:26:40.123456789Z","Name":"exception","attributes":{"exception.type":"timeout"}}]}`,
				i+1, i+1, 1000+i, 1761550000000000000+int64(i)*1000,
			)
		}
		items[i] = json.RawMessage(raw)
		full.WriteString(raw)
	}
	full.WriteString(`]}}`)
	return items, full.Bytes()
}

func makeBenchmarkServiceTraceResponse(n int) TraceQueryResponse {
	data := make([]TraceData, n)
	for i := range n {
		data[i] = TraceData{
			TraceID:     fmt.Sprintf("%032x", i+1),
			SpanID:      fmt.Sprintf("%016x", i+1),
			SpanKind:    "SPAN_KIND_SERVER",
			SpanName:    "GET /cart",
			ServiceName: "checkout",
			Duration:    int64(1000 + i),
			Timestamp:   1761550000 + int64(i),
			StatusCode:  "STATUS_CODE_OK",
			URL:         fmt.Sprintf("https://app.last9.io/v2/organizations/org/traces/%032x", i+1),
		}
	}
	return TraceQueryResponse{
		Data:    data,
		Success: true,
		Message: fmt.Sprintf("Retrieved %d traces for service: checkout", n),
	}
}

func BenchmarkProjectTraceTimes_5000(b *testing.B) {
	req := benchmarkTZRequest()
	base, _ := makeBenchmarkSpanRawMessages(5000, "full")
	statusRaw := json.RawMessage(`"success"`)
	resultTypeRaw := json.RawMessage(`"traces"`)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		items := make([]json.RawMessage, len(base))
		copy(items, base)
		result := map[string]any{
			"status": statusRaw,
			"data": map[string]any{
				"resultType": resultTypeRaw,
				"result":     items,
			},
		}
		b.StartTimer()
		projectTraceTimes(req, result)
	}
}

func BenchmarkExtractUniqueTraceIDs_5000NoTraceID(b *testing.B) {
	items, _ := makeBenchmarkSpanRawMessages(5000, "no_trace_id")
	result := map[string]any{"data": map[string]any{"result": items}}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ids := extractUniqueTraceIDs(result, maxTraceLinksPerResponse)
		if len(ids) != 0 {
			b.Fatalf("expected 0 IDs, got %d", len(ids))
		}
	}
}

func BenchmarkExtractUniqueTraceIDs_5000SingleTrace(b *testing.B) {
	items, _ := makeBenchmarkSpanRawMessages(5000, "single_trace")
	result := map[string]any{"data": map[string]any{"result": items}}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		ids := extractUniqueTraceIDs(result, maxTraceLinksPerResponse)
		if len(ids) != 1 {
			b.Fatalf("expected 1 ID, got %d", len(ids))
		}
	}
}

func BenchmarkProjectServiceTraceJSON(b *testing.B) {
	req := benchmarkTZRequest()
	resp := makeBenchmarkServiceTraceResponse(100)

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		out, err := marshalServiceTraceResponse(req, resp)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) == 0 {
			b.Fatal("empty output")
		}
	}
}

func BenchmarkDecodeTraceQueryResponse_5000(b *testing.B) {
	_, body := makeBenchmarkSpanRawMessages(5000, "full")

	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for range b.N {
		result, err := decodeTraceQueryResponse(bytes.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		if result["data"] == nil {
			b.Fatal("missing data")
		}
	}
}
