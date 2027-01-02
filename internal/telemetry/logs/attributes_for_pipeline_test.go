package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func decodeLogAttributes(t *testing.T, res *mcp.CallToolResult) []LogAttribute {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("expected non-empty tool result content")
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var discovery logAttributeDiscovery
	if err := json.Unmarshal([]byte(text.Text), &discovery); err != nil {
		t.Fatalf("failed to unmarshal result: %v\nraw: %s", err, text.Text)
	}
	return discovery.Attributes
}

// TestLogFieldFilterField locks the raw-name -> filter_field convention. In
// particular, a real attribute whose name starts with "log_" must keep its full
// name (log_level -> attributes['log_level']), not be stripped to attributes['level'].
func TestLogFieldFilterField(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"service", "ServiceName"},
		{"severity", "SeverityText"},
		{"body", "Body"},
		{"trace_id", "TraceId"},
		{"Trace_Id", "attributes['Trace_Id']"}, // attribute names are case-sensitive: only exact trace_id is the column
		{"foo_id", "attributes['foo_id']"},
		{"span_id", "attributes['span_id']"}, // logs API rejects SpanId: HTTP 400 "invalid JSON pipeline"
		{"status_code", "attributes['status_code']"},
		{"http.status_code", "attributes['http.status_code']"},
		{"log_level", "attributes['log_level']"}, // must NOT become attributes['level']
		{"log_id", "attributes['log_id']"},       // must NOT become attributes['id']
		{"resource_container_name", "resources['container_name']"},
		{"resource_k8s.namespace.name", "resources['k8s.namespace.name']"},
	}
	for _, c := range cases {
		if got := logFieldFilterField(c.name); got != c.want {
			t.Errorf("logFieldFilterField(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestGetLogAttributesForPipeline_UsesSeriesEndpoint verifies the tool POSTs the
// pipeline to /logs/api/v2/series/json and returns the union of field names from
// all label-sets, each mapped to the correct filter_field.
func TestGetLogAttributesForPipeline_UsesSeriesEndpoint(t *testing.T) {
	var capturedPath, capturedMethod string
	var capturedBody map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if !strings.Contains(r.URL.Path, "/logs/api/v2/series/json") {
			// Body-sampling request — irrelevant to this test, return no rows.
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
			return
		}
		capturedPath = r.URL.Path
		capturedMethod = r.Method
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)

		// Two label-sets with overlapping + distinct keys to exercise the union.
		_, _ = w.Write([]byte(`{"status":"success","data":[` +
			`{"service":"checkout-service","status_code":"500","resource_k8s.namespace.name":"prod"},` +
			`{"service":"checkout-service","uri":"/v1/orders"}` +
			`]}`))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	pipeline := []map[string]interface{}{
		{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout-service"}}},
	}
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline:        pipeline,
		LookbackMinutes: 30,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	// Must POST to the series endpoint.
	if capturedMethod != "POST" || !strings.Contains(capturedPath, "/logs/api/v2/series/json") {
		t.Errorf("expected POST /logs/api/v2/series/json, got: %s %s", capturedMethod, capturedPath)
	}

	// Must forward the pipeline in the request body.
	if capturedBody == nil || capturedBody["pipeline"] == nil {
		t.Fatalf("expected pipeline forwarded in request body, got: %v", capturedBody)
	}

	// Union of keys, sorted, each with the correct filter_field.
	got := map[string]string{}
	for _, a := range decodeLogAttributes(t, res) {
		got[a.Name] = a.FilterField
	}

	want := map[string]string{
		"service":                     "ServiceName",
		"status_code":                 "attributes['status_code']",
		"resource_k8s.namespace.name": "resources['k8s.namespace.name']",
		"uri":                         "attributes['uri']",
	}
	if len(got) != len(want) {
		t.Errorf("expected %d unioned fields, got %d: %v", len(want), len(got), got)
	}
	for name, ff := range want {
		if got[name] != ff {
			t.Errorf("field %q: expected filter_field %q, got %q", name, ff, got[name])
		}
	}
}

// TestGetLogAttributesForPipeline_RequiresPipeline verifies the tool errors when
// no pipeline is provided.
func TestGetLogAttributesForPipeline_RequiresPipeline(t *testing.T) {
	cfg := testAttrConfig("http://unused.example")
	handler := NewGetLogAttributesForPipelineHandler(http.DefaultClient, cfg)

	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{})
	if err == nil {
		t.Fatal("expected error when pipeline is empty, got nil")
	}
	if !strings.Contains(err.Error(), "pipeline parameter is required") {
		t.Errorf("expected pipeline-required error, got: %v", err)
	}
}

// bodySamplingServer builds an httptest server that serves a fixed series
// response and a fixed query_range (body-sampling) response, capturing the
// sampling request's pipeline, limit, and time window.
func bodySamplingServer(t *testing.T, seriesJSON string, sampleLines []string, capture *sampleCapture) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/logs/api/v2/series/json") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(seriesJSON))
			return
		}
		if capture != nil {
			capture.requested = true
			capture.limit = r.URL.Query().Get("limit")
			capture.start = r.URL.Query().Get("start")
			capture.end = r.URL.Query().Get("end")
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capture.body)
		}
		w.WriteHeader(http.StatusOK)
		values := make([]string, 0, len(sampleLines))
		for i, line := range sampleLines {
			enc, _ := json.Marshal(line)
			values = append(values, `["`+fmt.Sprintf("%d", 1700000000000000000+i)+`",`+string(enc)+`]`)
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[{"stream":{},"values":[` +
			strings.Join(values, ",") + `]}]}}`))
	}))
}

type sampleCapture struct {
	requested         bool
	limit, start, end string
	body              map[string]any
}

func attrByName(attrs []LogAttribute, name string) *LogAttribute {
	for i := range attrs {
		if attrs[i].Name == name {
			return &attrs[i]
		}
	}
	return nil
}

// TestGetLogAttributesForPipeline_BodyDerivedFields verifies that top-level keys
// of a JSON Body are reported as derived fields with source "body", a
// sample_coverage ratio, and a hint embedding the required parse stage — while
// keys already present as indexed attributes are reported once (indexed wins).
func TestGetLogAttributesForPipeline_BodyDerivedFields(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","status_code":"500"}]}`
	samples := []string{
		`{"uri":"/v1/orders","status_code":500,"http_method":"GET"}`,
		`{"uri":"/v2/carts"}`,
	}
	var capture sampleCapture
	server := bodySamplingServer(t, series, samples, &capture)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	pipeline := []map[string]interface{}{
		{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "gw"}}},
	}
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline:        pipeline,
		LookbackMinutes: 30,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	// Sampling request shape: caller's pipeline forwarded, bounded limit.
	if !capture.requested {
		t.Fatal("expected a body-sampling query_range request")
	}
	if capture.limit != "5" {
		t.Errorf("expected sampling limit 5, got %q", capture.limit)
	}
	if capture.body == nil || capture.body["pipeline"] == nil {
		t.Errorf("expected caller's pipeline forwarded in sampling request, got: %v", capture.body)
	}

	// Indexed key that also appears in Body: reported once, as indexed.
	var statusCount int
	for _, a := range attrs {
		if a.Name == "status_code" {
			statusCount++
			if a.Source == "body" {
				t.Errorf("status_code must stay indexed (indexed wins), got source %q", a.Source)
			}
		}
	}
	if statusCount != 1 {
		t.Errorf("expected exactly 1 status_code entry, got %d", statusCount)
	}

	// Body-derived keys with coverage.
	uri := attrByName(attrs, "uri")
	if uri == nil {
		t.Fatalf("expected body-derived field 'uri', got: %v", attrs)
	}
	if uri.Source != "body" {
		t.Errorf("uri: expected source \"body\", got %q", uri.Source)
	}
	if uri.SampleCoverage != "2/2" {
		t.Errorf("uri: expected sample_coverage \"2/2\", got %q", uri.SampleCoverage)
	}
	if uri.FilterField != "attributes['uri']" {
		t.Errorf("uri: expected filter_field attributes['uri'], got %q", uri.FilterField)
	}
	for _, frag := range []string{`"type":"parse"`, `"field":"Body"`, `attributes['uri']`} {
		if !strings.Contains(uri.Hint, frag) {
			t.Errorf("uri hint missing %q; hint: %s", frag, uri.Hint)
		}
	}

	method := attrByName(attrs, "http_method")
	if method == nil || method.Source != "body" || method.SampleCoverage != "1/2" {
		t.Errorf("expected http_method body-derived with coverage 1/2, got: %+v", method)
	}
}

// TestGetLogAttributesForPipeline_GloballySorted locks the documented contract:
// the combined indexed + body-derived array is sorted by name.
func TestGetLogAttributesForPipeline_GloballySorted(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","status_code":"500"}]}`
	samples := []string{`{"uri":"/v1/a","latency":12}`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	for i := 1; i < len(attrs); i++ {
		if attrs[i-1].Name > attrs[i].Name {
			t.Fatalf("result not sorted by name: %q before %q", attrs[i-1].Name, attrs[i].Name)
		}
	}
}

// TestGetLogAttributesForPipeline_SamplingUsesRegionOverride verifies the body
// sampling request honors the args.Region override, like the series request.
func TestGetLogAttributesForPipeline_SamplingUsesRegionOverride(t *testing.T) {
	var sampleRegion string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if strings.Contains(r.URL.Path, "/logs/api/v2/series/json") {
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"gw"}]}`))
			return
		}
		sampleRegion = r.URL.Query().Get("region")
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
		Region:   "eu-west-1",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if sampleRegion != "eu-west-1" {
		t.Errorf("sampling request region = %q, want eu-west-1 (args.Region override)", sampleRegion)
	}
}

// TestGetLogAttributesForPipeline_UnsafeBodyKeysSkipped verifies keys that
// cannot be safely embedded in a JSON hint or attributes['<key>'] accessor are
// dropped rather than emitted broken.
func TestGetLogAttributesForPipeline_UnsafeBodyKeysSkipped(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw"}]}`
	samples := []string{`{"good_key":1,"bad\"quote":2,"bad'apostrophe":3,"bad key":4}`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	if attrByName(attrs, "good_key") == nil {
		t.Error("expected safe key 'good_key' to be reported")
	}
	for _, bad := range []string{`bad"quote`, `bad'apostrophe`, "bad key"} {
		if attrByName(attrs, bad) != nil {
			t.Errorf("unsafe key %q must be skipped, not emitted into hints/accessors", bad)
		}
	}
	// The surviving hint must be valid JSON.
	good := attrByName(attrs, "good_key")
	var hintPipeline []map[string]interface{}
	if err := json.Unmarshal([]byte(good.Hint), &hintPipeline); err != nil {
		t.Errorf("body-derived hint is not valid JSON: %v\nhint: %s", err, good.Hint)
	}
}

// TestGetLogAttributesForPipeline_SeverityFamilyDedup verifies that a
// body-derived severity-family field (level/severity) is suppressed when an
// indexed severity-family field is already present — semantic dedup, not just
// exact filter_field match. Indexed severity is the directly-filterable signal;
// a parallel body-derived level that needs a regexp/json parse is inferior.
func TestGetLogAttributesForPipeline_SeverityFamilyDedup(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","severity":"INFO","status_code":"500"}]}`
	samples := []string{
		`trace_id= span_id= [main] 2026-07-08 08:34:00.267 INFO  com.example.Foo - starting up`,
		`{"severity":"warn","status_code":500,"uri":"/v1/a"}`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	// Indexed severity -> SeverityText must be present.
	var sawIndexedSeverity bool
	for _, a := range attrs {
		if a.Name == "severity" && a.FilterField == "SeverityText" && a.Source != "body" {
			sawIndexedSeverity = true
		}
		if a.Source == "body" && isSeverityFamilyName(a.Name) {
			t.Errorf("body-derived severity-family field %q must be suppressed when indexed severity exists; got %+v", a.Name, a)
		}
	}
	if !sawIndexedSeverity {
		t.Fatal("expected indexed severity (SeverityText) to remain")
	}

	// Non-severity body key from the JSON sample must still surface (JSON path
	// wins the cascade for this mixed sample).
	if uri := attrByName(attrs, "uri"); uri == nil || uri.Source != "body" {
		t.Errorf("expected non-severity body key 'uri' to remain, got: %v", attrs)
	}

	// status_code: indexed filter_field IS attributes['status_code'] — true
	// duplicate, body copy stays suppressed.
	var statusCount int
	for _, a := range attrs {
		if a.Name == "status_code" {
			statusCount++
		}
	}
	if statusCount != 1 {
		t.Errorf("expected exactly 1 status_code entry (true duplicate), got %d", statusCount)
	}
}

// Indexed and logfmt trace_id are distinct filter sources, while indexed and
// logfmt span_id share the same filter field and are listed once.
func TestGetLogAttributesForPipeline_TraceContextSources(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736","span_id":"00f067aa0ba902b7"}]}`
	samples := []string{
		`level=info trace_id=4bf92f3577b34da6a3ce929d0e0e4736 span_id=00f067aa0ba902b7 msg="served"`,
		`level=info trace_id=5bf92f3577b34da6a3ce929d0e0e4736 span_id=10f067aa0ba902b7 msg="served"`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	handler := NewGetLogAttributesForPipelineHandler(server.Client(), testAttrConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	wantFields := map[string]map[string]string{
		"trace_id": {
			"TraceId":                `{"$eq": ["TraceId", "<value>"]}`,
			"attributes['trace_id']": `"parser":"logfmt"`,
		},
		"span_id": {
			"attributes['span_id']": `{"$eq": ["attributes['span_id']", "<value>"]}`,
		},
	}
	for name, fields := range wantFields {
		got := make(map[string]LogAttribute)
		for _, a := range attrs {
			if a.Name == name {
				got[a.FilterField] = a
			}
		}
		if len(got) != len(fields) {
			t.Errorf("%s: fields = %v, want %v", name, got, fields)
			continue
		}
		for field, hint := range fields {
			if !strings.Contains(got[field].Hint, hint) {
				t.Errorf("%s %s: hint = %q, want fragment %q", name, field, got[field].Hint, hint)
			}
		}
	}
	if msg := attrByName(attrs, "msg"); msg == nil || msg.Source != "body" {
		t.Errorf("expected body-derived 'msg', got: %v", attrs)
	}
}

func TestGetLogAttributesForPipeline_TraceIDDiscoveryPreservesDistinctSources(t *testing.T) {
	tests := []struct {
		name       string
		series     string
		samples    []string
		wantFields map[string]string
	}{
		{
			name:       "native only",
			series:     `{"status":"success","data":[{"service":"gw","trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}]}`,
			samples:    []string{`{"message":"served"}`},
			wantFields: map[string]string{"TraceId": ""},
		},
		{
			name:       "body only",
			series:     `{"status":"success","data":[{"service":"gw"}]}`,
			samples:    []string{`{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`},
			wantFields: map[string]string{"attributes['trace_id']": `"parser":"json"`},
		},
		{
			name:       "native and body",
			series:     `{"status":"success","data":[{"service":"gw","trace_id":""}]}`,
			samples:    []string{`{"trace_id":"4bf92f3577b34da6a3ce929d0e0e4736"}`},
			wantFields: map[string]string{"TraceId": "", "attributes['trace_id']": `"parser":"json"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := bodySamplingServer(t, tt.series, tt.samples, nil)
			defer server.Close()

			handler := NewGetLogAttributesForPipelineHandler(server.Client(), testAttrConfig(server.URL))
			res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
				Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			got := make(map[string]LogAttribute)
			for _, attr := range decodeLogAttributes(t, res) {
				if attr.Name == "trace_id" {
					got[attr.FilterField] = attr
				}
			}
			if len(got) != len(tt.wantFields) {
				t.Fatalf("trace_id fields = %v, want %v", got, tt.wantFields)
			}
			for field, hintFragment := range tt.wantFields {
				attr, ok := got[field]
				if !ok {
					t.Errorf("missing trace_id field %q; got %v", field, got)
					continue
				}
				if hintFragment != "" && !strings.Contains(attr.Hint, hintFragment) {
					t.Errorf("%s hint = %q, want fragment %q", field, attr.Hint, hintFragment)
				}
				if field == "attributes['trace_id']" && attr.Source != "body" {
					t.Errorf("%s source = %q, want body", field, attr.Source)
				}
			}
		})
	}
}

func TestGetLogAttributesForPipeline_SameNameDifferentFieldKept(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","resource_http_status_code":"200"}]}`
	server := bodySamplingServer(t, series, []string{`{"resource_http_status_code":500}`}, nil)
	defer server.Close()

	handler := NewGetLogAttributesForPipelineHandler(server.Client(), testAttrConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	fields := map[string]bool{}
	for _, a := range decodeLogAttributes(t, res) {
		if a.Name == "resource_http_status_code" {
			fields[a.FilterField] = true
		}
	}
	for _, want := range []string{"resources['http_status_code']", "attributes['resource_http_status_code']"} {
		if !fields[want] {
			t.Errorf("missing resource_http_status_code entry with filter_field %s; got %v", want, fields)
		}
	}
}

// TestGetLogAttributesForPipeline_BodyNotJSON verifies a plain-text Body that
// is neither JSON, logfmt, nor carries a severity token falls through to the
// plaintext fallback: exactly one "body" entry with a redacted sample_body
// and a $regex-on-Body hint (no parse stage) — never a silent zero-shape
// response and never a fabricated parser hint.
func TestGetLogAttributesForPipeline_BodyNotJSON(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","status_code":"500"}]}`
	samples := []string{`100.65.18.112 GET /v1/orders 500`, `plain text line`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	var bodyEntries []LogAttribute
	for _, a := range attrs {
		if a.Source == "body" {
			bodyEntries = append(bodyEntries, a)
		}
	}
	if len(bodyEntries) != 1 {
		t.Fatalf("expected exactly one plaintext body-fallback entry, got %d: %+v", len(bodyEntries), bodyEntries)
	}
	entry := bodyEntries[0]
	if entry.Name != "body" || entry.FilterField != "Body" {
		t.Errorf("expected fallback entry name=body filter_field=Body, got: %+v", entry)
	}
	if len(entry.SampleBodies) == 0 {
		t.Errorf("expected non-empty sample_bodies, got: %+v", entry)
	}
	if !strings.Contains(entry.Hint, "$regex") {
		t.Errorf("expected hint to contain $regex, got: %s", entry.Hint)
	}
	if strings.Contains(entry.Hint, "parser") {
		t.Errorf("expected hint to NOT contain a parse stage, got: %s", entry.Hint)
	}
}

// TestGetLogAttributesForPipeline_IndexedLevelFieldNotHijackedBySeverityToken
// verifies the merge's enrich exception is scoped to the plaintext Body
// fallback entry (FilterField == "Body"), not any entry with a non-empty
// SampleBodies. A service whose indexed series contains a field literally
// named "level" AND whose sampled Body matches a plaintext severity token must
// keep its indexed level entry's bare $eq hint — not have it overwritten with
// the severity-token entry's two-stage parse+filter regexp hint/Source:"body"/
// sample_bodies.
func TestGetLogAttributesForPipeline_IndexedLevelFieldNotHijackedBySeverityToken(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","level":"INFO"}]}`
	samples := []string{
		`trace_id= span_id= [main] 2026-07-08 08:34:00.267 INFO com.example.Foo - starting up`,
		`trace_id= span_id= [main] 2026-07-08 08:34:01.900 ERROR com.example.Foo - failed to connect`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	level := attrByName(attrs, "level")
	if level == nil {
		t.Fatalf("expected indexed 'level' entry, got: %v", attrs)
	}
	if level.Hint != `{"$eq": ["attributes['level']", "<value>"]}` {
		t.Errorf("indexed level entry must keep its bare $eq hint, got: %s", level.Hint)
	}
	if level.Source == "body" {
		t.Errorf("indexed level entry must not be tagged source=body, got: %+v", level)
	}
	if len(level.SampleBodies) != 0 {
		t.Errorf("indexed level entry must not carry sample_bodies, got: %+v", level)
	}

	// Exactly one "level" entry — the body-derived duplicate is dropped
	// entirely, not appended alongside the indexed one.
	var levelCount int
	for _, a := range attrs {
		if a.Name == "level" {
			levelCount++
		}
	}
	if levelCount != 1 {
		t.Errorf("expected exactly 1 'level' entry, got %d", levelCount)
	}
}

// TestGetLogAttributesForPipeline_LogfmtBody verifies logfmt-encoded Bodies
// (key=value pairs, not JSON) surface their keys as body-derived fields with
// a logfmt parse hint.
func TestGetLogAttributesForPipeline_LogfmtBody(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{
		`level=info msg="hi" status=200`,
		`level=error msg="boom" status=500`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	level := attrByName(attrs, "level")
	if level == nil || level.Source != "body" {
		t.Fatalf("expected body-derived 'level', got: %v", attrs)
	}
	if level.SampleCoverage != "2/2" {
		t.Errorf("level: expected sample_coverage 2/2, got %q", level.SampleCoverage)
	}
	if !strings.Contains(level.Hint, `"parser":"logfmt"`) {
		t.Errorf("level hint missing logfmt parser: %s", level.Hint)
	}

	status := attrByName(attrs, "status")
	if status == nil || status.Source != "body" {
		t.Fatalf("expected body-derived 'status', got: %v", attrs)
	}
	if !strings.Contains(status.Hint, `"parser":"logfmt"`) || !strings.Contains(status.Hint, "attributes['status']") {
		t.Errorf("status hint missing logfmt parser/filter field: %s", status.Hint)
	}

	// "msg" contains a quoted value with a space; it must still be captured
	// since the key itself is safe.
	if attrByName(attrs, "msg") == nil {
		t.Errorf("expected body-derived 'msg', got: %v", attrs)
	}
}

// TestGetLogAttributesForPipeline_SeverityTokenSampleBodyIsMatchedLine
// verifies that when the first non-blank sampled line does NOT carry a
// severity token but a later line does, sample_bodies on the severity-token
// entry is a single-element slice containing the line that actually matched
// the emitted pattern — not just the first non-blank line (which could
// visibly contain no level at all).
func TestGetLogAttributesForPipeline_SeverityTokenSampleBodyIsMatchedLine(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{
		`just some free text with no severity token here`,
		`trace_id= span_id= [main] 2026-07-08 08:34:01.900 ERROR com.example.Foo - failed to connect`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	level := attrByName(attrs, "level")
	if level == nil {
		t.Fatalf("expected body-derived 'level', got: %v", attrs)
	}
	if len(level.SampleBodies) != 1 || level.SampleBodies[0] != samples[1] {
		t.Errorf("expected sample_bodies to be [the line that matched the level pattern], got: %v, want: [%q]", level.SampleBodies, samples[1])
	}
}

// TestGetLogAttributesForPipeline_PlaintextInlineLevel verifies a plaintext
// Body with an inline, timestamp-anchored severity token (neither JSON nor
// logfmt) surfaces "level" via a regexp parse hint whose pattern actually
// matches the sampled lines.
func TestGetLogAttributesForPipeline_PlaintextInlineLevel(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{
		`trace_id= span_id= [main] 2026-07-08 08:34:00.267 INFO  com.example.Foo - starting up`,
		`trace_id= span_id= [main] 2026-07-08 08:34:01.900 ERROR com.example.Foo - failed to connect`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	level := attrByName(attrs, "level")
	if level == nil {
		t.Fatalf("expected body-derived 'level', got: %v", attrs)
	}
	if level.Source != "body" {
		t.Errorf("level: expected source \"body\", got %q", level.Source)
	}
	if level.SampleCoverage != "2/2" {
		t.Errorf("level: expected sample_coverage 2/2, got %q", level.SampleCoverage)
	}
	if level.FilterField != "attributes['level']" {
		t.Errorf("level: expected filter_field attributes['level'], got %q", level.FilterField)
	}
	if len(level.SampleBodies) != 1 {
		t.Errorf("level: expected exactly one sample_body on the severity-token entry, got: %+v", level)
	}

	// Extract the pattern from the hint and confirm it actually matches an
	// ERROR line from the sample, and that the hint is a ready-to-use
	// two-stage parse+filter pipeline.
	var stages []map[string]interface{}
	if err := json.Unmarshal([]byte(level.Hint), &stages); err != nil {
		t.Fatalf("level hint is not valid JSON: %v\nhint: %s", err, level.Hint)
	}
	if len(stages) != 2 || stages[0]["type"] != "parse" || stages[0]["parser"] != "regexp" || stages[1]["type"] != "filter" {
		t.Fatalf("expected a 2-stage parse+filter pipeline, got: %s", level.Hint)
	}
	pattern, _ := stages[0]["pattern"].(string)
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("hint pattern does not compile: %v (%s)", err, pattern)
	}
	m := re.FindStringSubmatch(samples[1])
	if m == nil {
		t.Fatalf("hint pattern %q did not match sample ERROR line: %s", pattern, samples[1])
	}
	idx := re.SubexpIndex("level")
	if idx < 0 || !strings.EqualFold(m[idx], "ERROR") {
		t.Errorf("hint pattern did not capture level=ERROR, got match: %v", m)
	}
	// Filter stage must use the <value> placeholder (not a hardcoded severity
	// that may be absent from the sample). The pattern string itself may still
	// contain ERROR as a regex alternation — that is fine.
	filterQuery, _ := stages[1]["query"].(map[string]interface{})
	eq, _ := filterQuery["$eq"].([]interface{})
	if len(eq) < 2 || eq[1] != "<value>" {
		t.Errorf("level filter hint must use <value> placeholder, got: %v", eq)
	}
}

// TestGetLogAttributesForPipeline_PlaintextLowercaseLevel verifies the
// timestamp-anchored pattern is case-insensitive (common in Go/Python/Node).
func TestGetLogAttributesForPipeline_PlaintextLowercaseLevel(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{`2026-07-08 12:00:00.123 error something failed`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	level := attrByName(attrs, "level")
	if level == nil || level.Source != "body" {
		t.Fatalf("expected body-derived 'level' for lowercase severity, got: %v", attrs)
	}
}

// TestGetLogAttributesForPipeline_PlaintextBracketOrStartLevel verifies the
// conservative non-timestamp fallback: severity at line-start or in [].
func TestGetLogAttributesForPipeline_PlaintextBracketOrStartLevel(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{`[ERROR] failed to connect`, `INFO starting worker`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	level := attrByName(decodeLogAttributes(t, res), "level")
	if level == nil || level.Source != "body" {
		t.Fatalf("expected body-derived 'level' for bracket/start severity, got: %v", decodeLogAttributes(t, res))
	}
	if !strings.Contains(level.Hint, `"parser":"regexp"`) {
		t.Errorf("level hint missing regexp parser: %s", level.Hint)
	}
}

// TestGetLogAttributesForPipeline_UnstructuredNoLevel verifies a plaintext
// Body with no logfmt pairs and no recognizable severity token yields no
// fabricated "level" field — including URL path segments and prose that
// contain severity words mid-line (the old bare-token false-positive surface)
// — and instead falls through to the plaintext $regex-on-Body fallback.
func TestGetLogAttributesForPipeline_UnstructuredNoLevel(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{
		`100.65.18.112 GET /v1/INFO 200`,
		`no ERROR occurred during the run`,
		`just some free text here`,
	}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	if attrByName(attrs, "level") != nil {
		t.Errorf("expected no fabricated 'level' field, got: %+v", attrs)
	}
	entry := attrByName(attrs, "body")
	if entry == nil || entry.Source != "body" {
		t.Fatalf("expected plaintext body fallback entry, got: %+v", attrs)
	}
	if len(entry.SampleBodies) == 0 {
		t.Errorf("expected non-empty sample_bodies, got: %+v", entry)
	}
}

// TestGetLogAttributesForPipeline_PlaintextFallbackSurvivesIndexedBodyDup
// verifies the plaintext fallback is not silently dropped in production,
// where the series catalog for a plaintext-Body service already returns a
// "body" field (-> filter_field "Body", same as the fallback's filter_field).
// The merge must enrich that single indexed entry with the fallback's
// Source/SampleBodies/$regex hint rather than treat it as a redundant
// duplicate — exactly one "Body" entry must survive, carrying the $regex
// hint (not the bare $eq hint).
func TestGetLogAttributesForPipeline_PlaintextFallbackSurvivesIndexedBodyDup(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw","body":"..."}]}`
	samples := []string{`100.65.18.112 GET /v1/orders 500`, `plain text line`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)

	var bodyFieldEntries []LogAttribute
	for _, a := range attrs {
		if a.FilterField == "Body" {
			bodyFieldEntries = append(bodyFieldEntries, a)
		}
	}
	if len(bodyFieldEntries) != 1 {
		t.Fatalf("expected exactly one filter_field=Body entry, got %d: %+v", len(bodyFieldEntries), bodyFieldEntries)
	}
	entry := bodyFieldEntries[0]
	if len(entry.SampleBodies) == 0 {
		t.Errorf("expected non-empty sample_bodies on the merged Body entry, got: %+v", entry)
	}
	if !strings.Contains(entry.Hint, "$regex") {
		t.Errorf("expected merged Body entry hint to contain $regex, got: %s", entry.Hint)
	}
	if strings.Contains(entry.Hint, "$eq") {
		t.Errorf("expected merged Body entry hint to NOT be the bare $eq hint, got: %s", entry.Hint)
	}
}

// TestGetLogAttributesForPipeline_PlaintextFallbackBlankLinesSkipped verifies
// that when every sampled line is blank/whitespace-only, the plaintext
// fallback still yields no entry (guards against an empty sample_body).
func TestGetLogAttributesForPipeline_PlaintextFallbackBlankLinesSkipped(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{" ", "   "}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	for _, a := range decodeLogAttributes(t, res) {
		if a.Source == "body" {
			t.Errorf("expected no body-derived fields for blank-only samples, got: %+v", a)
		}
	}
}

// TestGetLogAttributesForPipeline_LogfmtProseRejected verifies incidental
// key=value fragments in prose are not classified as logfmt (no "a"/"b" keys
// surfaced) — the line instead falls through to the plaintext $regex-on-Body
// fallback rather than being fabricated as logfmt fields.
func TestGetLogAttributesForPipeline_LogfmtProseRejected(t *testing.T) {
	series := `{"status":"success","data":[{"service":"foo-service"}]}`
	samples := []string{`set a=1 where b=2 in prose`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	for _, key := range []string{"a", "b"} {
		if attrByName(attrs, key) != nil {
			t.Errorf("prose with incidental key=value must not yield logfmt-derived field %q, got: %+v", key, attrs)
		}
	}
	// Regression guard: no Source=="body" entry may be a fabricated
	// parse-hint body-derived key (empty SampleBodies) — a future regression
	// fabricating a DIFFERENTLY-NAMED logfmt key must still be caught here.
	// The legitimate plaintext fallback entry (also Source=="body") is
	// exempted because it carries non-empty SampleBodies.
	for _, a := range attrs {
		if a.Source == "body" && len(a.SampleBodies) == 0 {
			t.Errorf("prose with incidental key=value must not yield any body-derived parse-hint field, got: %+v", a)
		}
	}
	entry := attrByName(attrs, "body")
	if entry == nil || entry.Source != "body" {
		t.Fatalf("expected plaintext body fallback entry, got: %+v", attrs)
	}
	if len(entry.SampleBodies) == 0 {
		t.Errorf("expected plaintext fallback entry to carry non-empty sample_bodies, got: %+v", entry)
	}
}

// TestGetLogAttributesForPipeline_SamplingFailureGraceful verifies a failing
// sampling request degrades to the indexed-only response without error.
func TestGetLogAttributesForPipeline_SamplingFailureGraceful(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/logs/api/v2/series/json") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"gw","status_code":"500"}]}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("expected graceful degradation, got error: %v", err)
	}
	attrs := decodeLogAttributes(t, res)
	if len(attrs) != 2 {
		t.Fatalf("expected the 2 indexed attributes, got: %v", attrs)
	}
}

// TestGetLogAttributesForPipeline_BodyKeyCap verifies body-derived keys are
// capped at 20, ranked by sample frequency then name.
func TestGetLogAttributesForPipeline_BodyKeyCap(t *testing.T) {
	series := `{"status":"success","data":[{"service":"gw"}]}`
	var sb strings.Builder
	sb.WriteString(`{"frequent":1`)
	for i := 0; i < 24; i++ {
		fmt.Fprintf(&sb, `,"key_%02d":%d`, i, i)
	}
	sb.WriteString(`}`)
	samples := []string{sb.String(), `{"frequent":2}`}
	server := bodySamplingServer(t, series, samples, nil)
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	var derived []LogAttribute
	for _, a := range decodeLogAttributes(t, res) {
		if a.Source == "body" {
			derived = append(derived, a)
		}
	}
	if len(derived) != 20 {
		t.Fatalf("expected body-derived keys capped at 20, got %d", len(derived))
	}
	// Highest-frequency key (present in both samples) must survive the cap.
	if attrByName(derived, "frequent") == nil {
		t.Error("expected highest-frequency key 'frequent' to survive the cap")
	}
}

// TestGetLogAttributesForPipeline_EmptyData verifies an empty series response
// yields an empty attribute list (not an error).
func TestGetLogAttributesForPipeline_EmptyData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if strings.Contains(r.URL.Path, "/logs/api/v2/series/json") {
			_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
			return
		}
		_, _ = w.Write([]byte(streamsAPIResponse(nil)))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
		Pipeline: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{}}},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if attrs := decodeLogAttributes(t, res); len(attrs) != 0 {
		t.Errorf("expected empty attribute list, got: %v", attrs)
	}
}

// TestGetLogAttributesForPipeline_InvalidPipelineRejectsBeforeHTTP verifies that
// invalid pipelines (SpanKind filter, window_minutes WA) are rejected by
// prepareLogJSONQuery before any HTTP request is made.
func TestGetLogAttributesForPipeline_InvalidPipelineRejectsBeforeHTTP(t *testing.T) {
	cases := []struct {
		name      string
		pipeline  []map[string]interface{}
		errSubstr string
	}{
		{
			name: "SpanKind filter",
			pipeline: []map[string]interface{}{
				{
					"type": "filter",
					"query": map[string]interface{}{
						"$and": []interface{}{
							map[string]interface{}{"$eq": []interface{}{"SpanKind", "SPAN_KIND_SERVER"}},
						},
					},
				},
			},
			errSubstr: "SpanKind",
		},
		{
			name: "window_minutes on window_aggregate",
			pipeline: []map[string]interface{}{
				{
					"type":           "window_aggregate",
					"function":       map[string]interface{}{"$count": []interface{}{}},
					"as":             "errors",
					"window_minutes": 1,
				},
			},
			errSubstr: "window_minutes",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			requestCount := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requestCount++
				http.Error(w, "should not be called", http.StatusBadRequest)
			}))
			defer server.Close()

			cfg := testAttrConfig(server.URL)
			handler := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)

			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
				Pipeline: c.pipeline,
			})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if c.errSubstr != "" && !strings.Contains(err.Error(), c.errSubstr) {
				t.Errorf("error %q missing expected substring %q", err.Error(), c.errSubstr)
			}
			if requestCount != 0 {
				t.Errorf("expected 0 HTTP requests for invalid pipeline, got %d", requestCount)
			}
		})
	}
}

// TestFirstNonEmptySampleBody_URLRedacted verifies the returned sample body
// runs through sampleBodyForModel — a scheme://URL is replaced with the
// redaction marker and the original URL never appears. This test must fail
// if the URL redaction is removed from collectSampleBodies.
func TestFirstNonEmptySampleBody_URLRedacted(t *testing.T) {
	lines := []string{"GET https://example.com/secret?token=abc 200"}
	samples, _ := collectSampleBodies(lines, 1)
	if len(samples) != 1 {
		t.Fatalf("expected exactly one sample, got: %v", samples)
	}
	got := samples[0]
	if !strings.Contains(got, "[redacted-url]") {
		t.Errorf("expected sample body to contain the redacted-url marker, got: %q", got)
	}
	if strings.Contains(got, "https://example.com") {
		t.Errorf("expected the original URL to be stripped, got: %q", got)
	}
}

// TestFirstNonEmptySampleBody_SkipsLineThatSanitizesToEmpty verifies that a
// line which is non-blank per strings.TrimSpace but transforms to "" (e.g. a
// bare control character) is skipped in favor of a later, usable line —
// rather than returning "" and suppressing the entry.
func TestFirstNonEmptySampleBody_SkipsLineThatSanitizesToEmpty(t *testing.T) {
	lines := []string{"\x01", "usable later line"}
	samples, _ := collectSampleBodies(lines, 1)
	if len(samples) != 1 || samples[0] != "usable later line" {
		t.Errorf("expected fallback to the later usable line, got: %v", samples)
	}
}
