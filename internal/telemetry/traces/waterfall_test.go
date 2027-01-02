package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apitraces "last9-mcp/internal/last9api/traces"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type waterfallRoundTripFunc func(*http.Request) (*http.Response, error)

func waterfallFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(waterfallFixturePath))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func waterfallFixtureWith(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(waterfallFixture(t), &payload); err != nil {
		t.Fatal(err)
	}
	edit(payload)
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func paddedWaterfall(t *testing.T, size int) []byte {
	t.Helper()
	base := waterfallFixtureWith(t, func(p map[string]any) { p["padding"] = "" })
	pad := size - len(base)
	if pad < 0 {
		t.Fatalf("fixture is already %d bytes", len(base))
	}
	return waterfallFixtureWith(t, func(p map[string]any) { p["padding"] = strings.Repeat("a", pad) })
}

type waterfallCall struct {
	result  *mcp.CallToolResult
	err     error
	request *http.Request
}

func callWaterfallHandler(t *testing.T, status int, body []byte, args GetTraceWaterfallArgs) waterfallCall {
	return callWaterfallHandlerWithRequest(t, status, body, &mcp.CallToolRequest{}, args)
}

func callWaterfallHandlerWithRequest(t *testing.T, status int, body []byte, req *mcp.CallToolRequest, args GetTraceWaterfallArgs) waterfallCall {
	t.Helper()
	var call waterfallCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call.request = r
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	handler := NewGetTraceWaterfallHandler(server.Client(), verifyTraceCfg(server.URL))
	call.result, _, call.err = handler(context.Background(), req, args)
	return call
}

func TestGetTraceWaterfallPreservesContentAddressedEvidenceWithClientTimezone(t *testing.T) {
	fixture := waterfallFixture(t)
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	call := callWaterfallHandlerWithRequest(t, http.StatusOK, fixture, req, GetTraceWaterfallArgs{TraceID: testValidTraceID})
	if call.err != nil {
		t.Fatal(call.err)
	}
	if got := waterfallText(t, call.result); got != string(fixture) {
		t.Fatalf("tool output with client timezone differs from content-addressed evidence:\n%s", got)
	}
}

func waterfallText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) != 1 {
		t.Fatalf("want one content item, got %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content type %T", result.Content[0])
	}
	return text.Text
}

func TestTraceWaterfallHandlerPreservesOrganizationRedaction(t *testing.T) {
	const redacted = "[REDACTED]"
	var payload map[string]any
	if err := json.Unmarshal(waterfallFixture(t), &payload); err != nil {
		t.Fatal(err)
	}
	payload["data"].(map[string]any)["selected_span"] = map[string]any{
		"span_id": "0123456789abcdef", "span_attributes": map[string]any{"account.reference": redacted},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/waterfall/") {
			_, _ = w.Write(body)
			return
		}
		_, _ = io.WriteString(w, `{"traces":[{"TraceId":"0123456789abcdef0123456789abcdef","SpanId":"0123456789abcdef","Timestamp":"2026-07-15T08:30:00Z","Duration":1000,"attributes":{"account.reference":"synthetic-account-42"}}]}`)
	}))
	defer server.Close()
	handler := NewGetTraceWaterfallHandler(server.Client(), verifyTraceCfg(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTraceWaterfallArgs{
		TraceID: "0123456789abcdef0123456789abcdef", SelectedSpanID: "0123456789abcdef",
		StartTimeISO: "2026-07-15T08:30:00Z", EndTimeISO: "2026-07-15T08:45:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	got := waterfallText(t, result)
	if !strings.Contains(got, `"account.reference":"`+redacted+`"`) || strings.Contains(got, "synthetic-account-42") {
		t.Fatalf("organization redaction was not preserved: %s", got)
	}
	structured, ok := result.StructuredContent.(json.RawMessage)
	if !ok || !bytes.Equal(structured, body) || got != string(body) {
		t.Fatalf("service bytes changed between MCP outputs: text=%q structured=%q", got, structured)
	}
}

func (f waterfallRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestTraceWaterfallHandlerRejectsOversizedUpstreamBodyBeforeDecode(t *testing.T) {
	validBody := paddedWaterfall(t, apitraces.MaxWaterfallBytes+1)
	client := &http.Client{Transport: waterfallRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(bytes.NewReader(validBody)),
			Header:     make(http.Header),
		}, nil
	})}
	handler := NewGetTraceWaterfallHandler(client, tracesTestConfig("https://example.test"))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTraceWaterfallArgs{TraceID: "0123456789abcdef0123456789abcdef"})
	if err == nil || !strings.Contains(err.Error(), "exceeds the 524288-byte output cap") {
		t.Fatalf("expected bounded-body error, got %v", err)
	}
}

func TestTraceWaterfallHandlerAcceptsBodyAtUpstreamLimit(t *testing.T) {
	validBody := paddedWaterfall(t, apitraces.MaxWaterfallBytes)
	client := &http.Client{Transport: waterfallRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(validBody)), Header: make(http.Header)}, nil
	})}
	handler := NewGetTraceWaterfallHandler(client, tracesTestConfig("https://example.test"))
	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTraceWaterfallArgs{TraceID: "0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatalf("body at limit: %v", err)
	}
}

func TestTraceWaterfallHandlerPreservesEmptySpanArrays(t *testing.T) {
	body := waterfallFixtureWith(t, func(payload map[string]any) {
		data := payload["data"].(map[string]any)
		data["spans"] = []any{}
		data["slowest_spans"] = []any{}
		data["largest_self_time_contributors"] = []any{}
	})
	client := &http.Client{Transport: waterfallRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
	})}
	handler := NewGetTraceWaterfallHandler(client, tracesTestConfig("https://example.test"))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTraceWaterfallArgs{TraceID: "0123456789abcdef0123456789abcdef"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent)
	var payload struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"spans", "slowest_spans", "largest_self_time_contributors"} {
		if string(payload.Data[field]) != "[]" {
			t.Errorf("data.%s = %s, want []", field, payload.Data[field])
		}
	}
}

// The trace service encodes the span arrays of a trace with no spans (unknown
// ID or wrong environment) as null; that insufficient evidence is terminal.
func TestTraceWaterfallHandlerRelaysNullSpanArraysWhenNoSpansReturned(t *testing.T) {
	noSpans := func(p map[string]any) {
		p["evidence"].(map[string]any)["returned_spans"] = 0
		interpretation := p["interpretation"].(map[string]any)
		interpretation["evidence_quality"], interpretation["claim_type"] = "insufficient", "observation"
		data := p["data"].(map[string]any)
		data["summary"] = map[string]any{
			"duration_ms": 0, "span_count": 0, "service_count": 0, "error_count": 0, "max_depth": 0, "root_span_ids": nil,
		}
		data["spans"], data["slowest_spans"], data["largest_self_time_contributors"] = nil, nil, nil
	}
	body := waterfallFixtureWith(t, noSpans)
	call := callWaterfallHandler(t, http.StatusOK, body, GetTraceWaterfallArgs{TraceID: testValidTraceID})
	if call.err != nil {
		t.Fatalf("zero-span waterfall must be relayed: %v", call.err)
	}
	structured, ok := call.result.StructuredContent.(json.RawMessage)
	if text := waterfallText(t, call.result); !ok || !bytes.Equal(structured, body) || text != string(body) {
		t.Fatalf("service bytes changed between MCP outputs: text=%q structured=%q", text, structured)
	}

	// The service judges a trace with no spans insufficient and observational;
	// any stronger interpretation of it must be withheld.
	overclaims := map[string]func(map[string]any){
		"high quality":       func(i map[string]any) { i["evidence_quality"] = "high" },
		"medium quality":     func(i map[string]any) { i["evidence_quality"] = "medium" },
		"contribution claim": func(i map[string]any) { i["claim_type"] = "contribution" },
	}
	for name, overclaim := range overclaims {
		t.Run(name, func(t *testing.T) {
			body := waterfallFixtureWith(t, func(p map[string]any) {
				noSpans(p)
				overclaim(p["interpretation"].(map[string]any))
			})
			if call := callWaterfallHandler(t, http.StatusOK, body, GetTraceWaterfallArgs{TraceID: testValidTraceID}); call.err == nil {
				t.Fatal("zero-span waterfall with a stronger interpretation must be withheld")
			}
		})
	}
}

func TestTraceWaterfallHandlerRejectsEnvelopeOutsideEvidenceSchema(t *testing.T) {
	section := func(p map[string]any, key string) map[string]any { return p[key].(map[string]any) }
	cases := map[string]func(map[string]any){
		"warnings item":      func(p map[string]any) { section(p, "evidence")["warnings"] = []any{nil} },
		"limitations item":   func(p map[string]any) { section(p, "interpretation")["limitations"] = []any{1} },
		"empty provenance":   func(p map[string]any) { section(p, "evidence")["provenance"] = map[string]any{} },
		"window boundary":    func(p map[string]any) { section(section(p, "request"), "effective_window")["boundary"] = "closed" },
		"scope without form": func(p map[string]any) { section(p, "request")["scope"] = map[string]any{} },
		"scope with both forms": func(p map[string]any) {
			scope := section(section(p, "request"), "scope")
			scope["service_name"], scope["environment"] = "checkout", "production"
		},
		"trace scope with service": func(p map[string]any) { section(section(p, "request"), "scope")["service_name"] = "checkout" },
	}
	args := GetTraceWaterfallArgs{TraceID: testValidTraceID}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			if call := callWaterfallHandler(t, http.StatusOK, waterfallFixtureWith(t, edit), args); call.err == nil {
				t.Fatal("schema-invalid waterfall evidence must be withheld")
			}
		})
	}
	t.Run("re-encoded fixture control", func(t *testing.T) {
		valid := waterfallFixtureWith(t, func(p map[string]any) { section(p, "evidence")["warnings"] = []any{"spans_truncated"} })
		if call := callWaterfallHandler(t, http.StatusOK, valid, args); call.err != nil {
			t.Fatalf("valid re-encoded waterfall must be accepted: %v", call.err)
		}
	})
	t.Run("trace scope with environment control", func(t *testing.T) {
		valid := waterfallFixtureWith(t, func(p map[string]any) { section(section(p, "request"), "scope")["environment"] = "production" })
		if call := callWaterfallHandler(t, http.StatusOK, valid, args); call.err != nil {
			t.Fatalf("trace scope qualified by environment must be accepted: %v", call.err)
		}
	})
}

func TestTraceWaterfallHandlerRejectsDataOutsideWaterfallSchema(t *testing.T) {
	data := func(p map[string]any) map[string]any { return p["data"].(map[string]any) }
	firstSpan := func(p map[string]any) map[string]any { return data(p)["spans"].([]any)[0].(map[string]any) }
	cases := map[string]func(map[string]any){
		"missing data":          func(p map[string]any) { delete(p, "data") },
		"null data":             func(p map[string]any) { p["data"] = nil },
		"missing summary":       func(p map[string]any) { delete(data(p), "summary") },
		"null spans":            func(p map[string]any) { data(p)["spans"] = nil },
		"spans wrong type":      func(p map[string]any) { data(p)["spans"] = map[string]any{} },
		"missing slowest spans": func(p map[string]any) { delete(data(p), "slowest_spans") },
		"null contributors":     func(p map[string]any) { data(p)["largest_self_time_contributors"] = nil },
		"null slowest spans":    func(p map[string]any) { data(p)["slowest_spans"] = nil },
		"null root span ids":    func(p map[string]any) { data(p)["summary"].(map[string]any)["root_span_ids"] = nil },
		"span item not object":  func(p map[string]any) { data(p)["spans"] = []any{"span"} },
		"span missing span_id":  func(p map[string]any) { delete(firstSpan(p), "span_id") },
		"span duration string":  func(p map[string]any) { firstSpan(p)["duration_ms"] = "12" },
		"summary count null":    func(p map[string]any) { data(p)["summary"].(map[string]any)["span_count"] = nil },
		"root span id item":     func(p map[string]any) { data(p)["summary"].(map[string]any)["root_span_ids"] = []any{1} },
		"selected span null":    func(p map[string]any) { data(p)["selected_span"] = nil },
		"selected span no id":   func(p map[string]any) { data(p)["selected_span"] = map[string]any{} },
	}
	args := GetTraceWaterfallArgs{TraceID: testValidTraceID}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			if call := callWaterfallHandler(t, http.StatusOK, waterfallFixtureWith(t, edit), args); call.err == nil {
				t.Fatal("waterfall evidence without a valid data section must be withheld")
			}
		})
	}
	t.Run("selected span control", func(t *testing.T) {
		valid := waterfallFixtureWith(t, func(p map[string]any) {
			data(p)["selected_span"] = map[string]any{"span_id": firstSpan(p)["span_id"], "events": []any{}}
		})
		if call := callWaterfallHandler(t, http.StatusOK, valid, args); call.err != nil {
			t.Fatalf("valid waterfall with a selected span must be accepted: %v", call.err)
		}
	})
}

func TestTraceWaterfallHandlerRejectsSanitizerMetadataOutsideWaterfallSchema(t *testing.T) {
	object := func(p map[string]any, keys ...string) map[string]any {
		for _, key := range keys {
			p = p[key].(map[string]any)
		}
		return p
	}
	sanitization := func(p map[string]any) map[string]any { return object(p, "evidence", "sanitization") }
	cases := map[string]func(map[string]any){
		"missing sanitization":       func(p map[string]any) { delete(object(p, "evidence"), "sanitization") },
		"null sanitization":          func(p map[string]any) { object(p, "evidence")["sanitization"] = nil },
		"sanitization wrong type":    func(p map[string]any) { object(p, "evidence")["sanitization"] = "redacted" },
		"sanitization version other": func(p map[string]any) { sanitization(p)["version"] = "trace-evidence-sanitizer/v2" },
		"redacted string":            func(p map[string]any) { sanitization(p)["redacted"] = "false" },
		"missing truncated":          func(p map[string]any) { delete(sanitization(p), "truncated") },
		"null redactions":            func(p map[string]any) { sanitization(p)["redactions"] = nil },
		"redaction item not object":  func(p map[string]any) { sanitization(p)["redactions"] = []any{"emails"} },
		"redaction item no count":    func(p map[string]any) { sanitization(p)["redactions"] = []any{map[string]any{"kind": "emails"}} },
		"truncation count negative": func(p map[string]any) {
			sanitization(p)["truncations"] = []any{map[string]any{"kind": "serialized_spans", "count": -1}}
		},
		"sanitization limits null":   func(p map[string]any) { sanitization(p)["limits"] = nil },
		"sanitization limit string":  func(p map[string]any) { object(p, "evidence", "sanitization", "limits")["max_depth"] = "12" },
		"missing returned spans":     func(p map[string]any) { delete(object(p, "evidence"), "returned_spans") },
		"applied limit null":         func(p map[string]any) { object(p, "evidence")["applied_limit"] = nil },
		"missing categories applied": func(p map[string]any) { delete(object(p, "sanitizer"), "categories_applied") },
		"category item not string":   func(p map[string]any) { object(p, "sanitizer")["categories_applied"] = []any{1} },
		"sanitizer partial null":     func(p map[string]any) { object(p, "sanitizer")["partial"] = nil },
		"missing sanitizer limits":   func(p map[string]any) { delete(object(p, "sanitizer"), "limits") },
		"sanitizer limit wrong type": func(p map[string]any) { object(p, "sanitizer", "limits")["include_events"] = "true" },
	}
	args := GetTraceWaterfallArgs{TraceID: testValidTraceID}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			if call := callWaterfallHandler(t, http.StatusOK, waterfallFixtureWith(t, edit), args); call.err == nil {
				t.Fatal("waterfall evidence with malformed sanitizer metadata must be withheld")
			}
		})
	}
	t.Run("additive fields and populated counts control", func(t *testing.T) {
		valid := waterfallFixtureWith(t, func(p map[string]any) {
			sanitization(p)["redactions"] = []any{map[string]any{"kind": "emails", "count": 2, "note": "additive"}}
			sanitization(p)["truncations"] = []any{map[string]any{"kind": "serialized_spans", "count": 0}}
			sanitization(p)["policy_id"] = "additive"
			object(p, "sanitizer")["policy_revision"] = 3
			object(p, "sanitizer", "limits")["max_events"] = 32
		})
		call := callWaterfallHandler(t, http.StatusOK, valid, args)
		if call.err != nil {
			t.Fatalf("additive sanitizer fields must be accepted: %v", call.err)
		}
		structured, ok := call.result.StructuredContent.(json.RawMessage)
		if text := waterfallText(t, call.result); !ok || !bytes.Equal(structured, valid) || text != string(valid) {
			t.Fatalf("service bytes changed between MCP outputs: text=%q structured=%q", text, structured)
		}
	})
}

func TestGetTraceWaterfallGatewayTimeoutGivesNarrowingGuidance(t *testing.T) {
	t.Run("omitted window calls out default 72h", func(t *testing.T) {
		call := callWaterfallHandler(t, http.StatusGatewayTimeout, []byte(`{"code":"query_timeout"}`), GetTraceWaterfallArgs{TraceID: testValidTraceID})
		if call.err == nil {
			t.Fatal("expected error for HTTP 504")
		}
		if !utils.IsSystemError(call.err) {
			t.Fatalf("want system error for HTTP 504, got %T", call.err)
		}
		msg := call.err.Error()
		for _, want := range []string{"504", "default 72h", "start_time_iso", "end_time_iso", "lookback_minutes", "environment", "get_service_traces", "Do not retry unchanged"} {
			if !strings.Contains(msg, want) {
				t.Errorf("504 error %q missing %q", msg, want)
			}
		}
		if strings.Contains(msg, "temporarily unavailable") {
			t.Errorf("504 error still advises temporarily unavailable: %s", msg)
		}
	})

	t.Run("explicit lookback reports requested window", func(t *testing.T) {
		call := callWaterfallHandler(t, http.StatusGatewayTimeout, []byte(`{"code":"query_timeout"}`), GetTraceWaterfallArgs{
			TraceID:         testValidTraceID,
			LookbackMinutes: 30,
		})
		if call.err == nil {
			t.Fatal("expected error for HTTP 504")
		}
		msg := call.err.Error()
		for _, want := range []string{"504", "30m", "start_time_iso", "get_service_traces", "Do not retry unchanged"} {
			if !strings.Contains(msg, want) {
				t.Errorf("504 error %q missing %q", msg, want)
			}
		}
		if strings.Contains(msg, "default 72h") {
			t.Errorf("explicit window 504 error mentioned default 72h: %s", msg)
		}
	})
}
