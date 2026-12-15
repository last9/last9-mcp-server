package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentskills "last9-mcp/skills"
)

// A verbatim copy of the endpoint's published example response. Shared artifact: if
// the API renames a field, refreshing this file fails the assertions below instead of
// silently turning the tool description into a wrong manual.
const deviationEndpointFixturePath = "../../../contracts/fixtures/evidence-attribute-deviations-endpoint.json"

func deviationEndpointFixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(deviationEndpointFixturePath))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func callDeviationsHandler(t *testing.T, status int, body []byte) (*mcp.CallToolResult, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer server.Close()

	handler := NewGetTraceAttributeDeviationsHandler(server.Client(), tracesTestConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTraceAttributeDeviationsArgs{
		ComparisonMode: "errors", ServiceName: "checkout", Environment: "production",
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func deviationResultBytes(t *testing.T, result *mcp.CallToolResult) ([]byte, []byte) {
	t.Helper()
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("unexpected content type %T", result.Content[0])
	}
	structured, ok := result.StructuredContent.(json.RawMessage)
	if !ok {
		t.Fatalf("StructuredContent type = %T, want json.RawMessage", result.StructuredContent)
	}
	return []byte(text.Text), []byte(structured)
}

// The upstream body is what reaches the model, so hold it to the same schema the
// waterfall producer is held to.
func TestDeviationEndpointFixtureSatisfiesEvidenceContract(t *testing.T) {
	schema := resolvedEvidenceSchema(t)
	result, err := callDeviationsHandler(t, http.StatusOK, deviationEndpointFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	forwarded, _ := deviationResultBytes(t, result)
	var payload map[string]any
	if err := json.Unmarshal(forwarded, &payload); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(payload); err != nil {
		t.Fatalf("endpoint response does not satisfy %s: %v", evidenceSchemaPath, err)
	}
	if payload["contract_version"] != investigationEvidenceVersion {
		t.Fatalf("contract_version=%v", payload["contract_version"])
	}
	if payload["analysis_version"] != attributeDeviationsVersion {
		t.Fatalf("analysis_version=%v", payload["analysis_version"])
	}
	interpretation := payload["interpretation"].(map[string]any)
	if interpretation["claim_type"] == "cause" {
		t.Fatal("causal claim type is forbidden")
	}
}

func TestDeviationResultPreservesExactBytesAndUnknownAdditiveFields(t *testing.T) {
	body := bytes.Replace(deviationEndpointFixture(t), []byte("{\n"), []byte("{\n  \"future_field\": {\"kept\": true},\n  \"DATA\": \"extension\",\n"), 1)
	result, err := callDeviationsHandler(t, http.StatusOK, body)
	if err != nil {
		t.Fatal(err)
	}
	text, structured := deviationResultBytes(t, result)
	if string(text) != string(body) || string(structured) != string(body) {
		t.Fatalf("response bytes changed:\ntext=%q\nstructured=%q\nwant=%q", text, structured, body)
	}
	if !strings.Contains(string(structured), `"future_field"`) {
		t.Fatal("unknown additive field was dropped")
	}
}

func TestDeviationResponseValidatesOnlyExactFieldNames(t *testing.T) {
	fixture := deviationEndpointFixture(t)
	cases := map[string][]byte{
		"top-level alias before": bytes.Replace(fixture, []byte(`"data": {`), []byte(`"DATA": {"deviations": []}, "data": {`), 1),
		"nested alias before":    bytes.Replace(fixture, []byte(`"deviations": [`), []byte(`"DEVIATIONS": [], "deviations": [`), 1),
	}
	topEnd := bytes.LastIndexByte(fixture, '}')
	cases["top-level alias after"] = append(append(append([]byte{}, fixture[:topEnd]...), []byte(`, "DATA": {"deviations": []}`)...), fixture[topEnd:]...)
	deviationsEnd := bytes.LastIndex(fixture, []byte("\n  }"))
	cases["nested alias after"] = append(append(append([]byte{}, fixture[:deviationsEnd]...), []byte(`, "DEVIATIONS": []`)...), fixture[deviationsEnd:]...)
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := callDeviationsHandler(t, http.StatusOK, body); err != nil {
				t.Fatalf("additive alias rejected: %v", err)
			}
		})
	}

	var payload map[string]any
	if err := json.Unmarshal(fixture, &payload); err != nil {
		t.Fatal(err)
	}
	deviations := payload["data"].(map[string]any)["deviations"].([]any)
	for len(deviations) < 6 {
		deviations = append(deviations, deviations[0])
	}
	payload["data"].(map[string]any)["deviations"] = deviations
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	end := bytes.LastIndexByte(body, '}')
	body = append(append(append([]byte{}, body[:end]...), []byte(`, "DATA":{"deviations":[]}`)...), body[end:]...)
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil || !strings.Contains(traceLogCause(err).Error(), "returned 6 deviations") {
		t.Fatalf("lowercase deviations must determine the count, got %v", err)
	}

	for name, aliased := range map[string][]byte{
		"valid alias before invalid exact": bytes.Replace(fixture, []byte(`"data": {`), []byte(`"DATA":{"deviations":[]}, "data": null, "ignored_data": {`), 1),
		"valid alias after invalid exact":  append(append(append([]byte{}, bytes.Replace(fixture, []byte(`"data": {`), []byte(`"data": null, "ignored_data": {`), 1)[:topEnd]...), []byte(`, "DATA":{"deviations":[]}`)...), fixture[topEnd:]...),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := callDeviationsHandler(t, http.StatusOK, aliased); err == nil {
				t.Fatal("invalid exact data field must be rejected")
			}
		})
	}
}

func TestDeviationResponseWithMoreThanFiveResultsFailsClosed(t *testing.T) {
	var payload map[string]any
	if err := json.Unmarshal(deviationEndpointFixture(t), &payload); err != nil {
		t.Fatal(err)
	}
	data := payload["data"].(map[string]any)
	deviations := data["deviations"].([]any)
	for len(deviations) < 6 {
		deviations = append(deviations, deviations[0])
	}
	data["deviations"] = deviations
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil || !strings.Contains(traceLogCause(err).Error(), "returned 6 deviations") {
		t.Fatalf("over-5 response must hit the result-count guard, got %v", err)
	}
}

func TestDeviationResponseWithFiveResultsIsAccepted(t *testing.T) {
	var payload map[string]any
	if err := json.Unmarshal(deviationEndpointFixture(t), &payload); err != nil {
		t.Fatal(err)
	}
	data := payload["data"].(map[string]any)
	deviations := data["deviations"].([]any)
	for len(deviations) < 5 {
		deviations = append(deviations, deviations[0])
	}
	data["deviations"] = deviations
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err != nil {
		t.Fatalf("five-result response: %v", err)
	}
}

func TestDeviationResponseMissingRequiredSectionsFailsClosed(t *testing.T) {
	body := []byte(`{"contract_version":"investigation-evidence/v1","analysis_version":"trace-attribute-deviations/v1"}`)
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil {
		t.Fatal("version-only response must be rejected")
	}
}

func TestDeviationResponseRejectsWrongTypedRequiredSections(t *testing.T) {
	body := bytes.Replace(deviationEndpointFixture(t), []byte(`"request": {`), []byte(`"request": [] , "ignored_request": {`), 1)
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil {
		t.Fatal("wrong-typed request section must be rejected")
	}
}

// The body is relayed as validated structured content, so every field the evidence
// schema requires or types must fail closed when missing, null, wrong-typed, off-enum
// or holding an invalid item.
func TestDeviationResponseRejectsEnvelopeOutsideEvidenceSchema(t *testing.T) {
	const missing = "<missing>"
	invalid := map[string][]any{
		"request.scope":                     {missing, nil, []any{}, "checkout", map[string]any{}},
		"request.scope.service_name":        {missing, nil, 1, ""},
		"request.scope.environment":         {missing, nil, 1, ""},
		"request.scope.operation":           {1, true},
		"request.scope.trace_id":            {testValidTraceID},
		"request.requested_window":          {missing, nil, []any{}, map[string]any{}},
		"request.requested_window.start":    {missing, nil, 1},
		"request.requested_window.end":      {missing, nil, 1},
		"request.requested_window.boundary": {missing, nil, "closed"},
		"request.effective_window":          {missing, nil, []any{}, map[string]any{}},
		"request.effective_window.start":    {missing, nil, 1},
		"request.effective_window.end":      {missing, nil, 1},
		"request.effective_window.boundary": {missing, nil, "closed"},
		"evidence.partial":                  {missing, nil, "false", 0},
		"evidence.truncated":                {missing, nil, "false", 0},
		"evidence.warnings":                 {missing, nil, "none", map[string]any{}, []any{nil}, []any{1}},
		"evidence.partial_errors":           {nil, []any{"timeout"}},
		"evidence.provenance":               {missing, nil, []any{}, "trace-analytics"},
		"evidence.provenance.source":        {missing, nil, 1, ""},
		"evidence.provenance.observed_at":   {missing, nil, 1},
		"evidence.provenance.query_id":      {1, true},
		"interpretation.evidence_quality":   {missing, nil, 1, true, "", "HIGH", "unknown"},
		"interpretation.claim_type":         {missing, nil, 1, true, "", "Correlation", "cause"},
		"interpretation.summary":            {missing, nil, 1, true, []any{}},
		"interpretation.limitations":        {missing, nil, "none", map[string]any{}, []any{nil}, []any{1}},
		"data":                              {missing, nil, []any{}},
		"follow_ups":                        {nil, []any{nil}, []any{1}},
	}
	for path, values := range invalid {
		for _, value := range values {
			t.Run(fmt.Sprintf("%s=%v", path, value), func(t *testing.T) {
				if _, err := callDeviationsHandler(t, http.StatusOK, mutateDeviationFixture(t, path, value)); err == nil {
					t.Fatal("expected the out-of-schema envelope to be rejected")
				}
			})
		}
	}

	valid := map[string]any{
		"interpretation.evidence_quality": "insufficient",
		"request.scope.operation":         nil,
		"evidence.warnings":               []any{"candidate_attributes_capped"},
		"evidence.provenance.query_id":    "q-1",
		"interpretation.limitations":      []any{},
		"follow_ups":                      []any{},
	}
	for path, value := range valid {
		t.Run(fmt.Sprintf("control %s=%v", path, value), func(t *testing.T) {
			if _, err := callDeviationsHandler(t, http.StatusOK, mutateDeviationFixture(t, path, value)); err != nil {
				t.Fatalf("valid re-encoded response must be accepted: %v", err)
			}
		})
	}
}

// Each ranked deviation is relayed as validated structured content, so an item
// missing or mistyping a field the trace service always emits must fail closed.
func TestDeviationResponseRejectsDeviationsOutsideSchema(t *testing.T) {
	const missing = "<missing>"
	invalid := map[string][]any{
		"data.deviations":                          {[]any{nil}, []any{"service.version"}, []any{1}, []any{[]any{}}},
		"data.deviations.0.attribute":              {missing, nil, 1, ""},
		"data.deviations.0.value":                  {missing, nil, 2, map[string]any{}},
		"data.deviations.0.target_count":           {missing, nil, "60", -1, 1.5},
		"data.deviations.0.control_count":          {missing, nil, "20", -1, 1.5},
		"data.deviations.0.target_share":           {missing, nil, "0.6", -0.1, 1.1},
		"data.deviations.0.control_share":          {missing, nil, "0.2", -0.1, 1.1},
		"data.deviations.0.percentage_point_delta": {missing, nil, "40"},
		"data.deviations.0.ratio":                  {missing, "3"},
		"data.deviations.0.direction":              {missing, nil, 1, ""},
		"data.deviations.0.score":                  {missing, nil, "40"},
		"data.deviations.0.rank":                   {missing, nil, "1", 0, 1.5},
		"data.deviations.0.interpretation":         {missing, nil, 1},
	}
	for path, values := range invalid {
		for _, value := range values {
			t.Run(fmt.Sprintf("%s=%v", path, value), func(t *testing.T) {
				if _, err := callDeviationsHandler(t, http.StatusOK, mutateDeviationFixture(t, path, value)); err == nil {
					t.Fatal("expected the out-of-schema deviation to be rejected")
				}
			})
		}
	}

	valid := map[string]any{
		"data.deviations":                  []any{},
		"data.deviations.0.ratio":          nil,
		"data.deviations.0.added_in_v1_1":  "additive fields survive",
		"data.deviations.0.interpretation": "",
	}
	for path, value := range valid {
		t.Run(fmt.Sprintf("control %s=%v", path, value), func(t *testing.T) {
			body := mutateDeviationFixture(t, path, value)
			result, err := callDeviationsHandler(t, http.StatusOK, body)
			if err != nil {
				t.Fatalf("valid re-encoded response must be accepted: %v", err)
			}
			if got := result.StructuredContent.(json.RawMessage); !bytes.Equal(got, body) {
				t.Fatal("accepted response must be relayed byte for byte")
			}
		})
	}
}

// mutateDeviationFixture sets the dot-separated path in the endpoint fixture to
// value, or deletes it when value is "<missing>". Numeric keys index arrays.
func mutateDeviationFixture(t *testing.T, path string, value any) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(deviationEndpointFixture(t)))
	decoder.UseNumber()
	var envelope map[string]any
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	keys := strings.Split(path, ".")
	var cursor any = envelope
	for _, key := range keys[:len(keys)-1] {
		if index, err := strconv.Atoi(key); err == nil {
			cursor = cursor.([]any)[index]
		} else {
			cursor = cursor.(map[string]any)[key]
		}
	}
	parent := cursor.(map[string]any)
	if last := keys[len(keys)-1]; value == "<missing>" {
		delete(parent, last)
	} else {
		parent[last] = value
	}
	body, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestDeviationResponseBodyLimit(t *testing.T) {
	body := append([]byte{}, deviationEndpointFixture(t)...)
	body = append(body, bytes.Repeat([]byte{' '}, deviationMaxResponseBodyBytes-len(body))...)
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err != nil {
		t.Fatalf("response at limit must be accepted: %v", err)
	}
	body = append(body, ' ')
	if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil || !strings.Contains(traceLogCause(err).Error(), "exceeds 4194304 bytes") {
		t.Fatalf("over-limit response must hit the size guard, got %v", err)
	}
}

// Each entry is a field the tool description promises the model it will receive.
func TestDeviationDescriptionClaimsMatchEndpointFixture(t *testing.T) {
	fixture := string(deviationEndpointFixture(t))
	descriptionBytes, err := os.ReadFile(filepath.Clean("../../prompts/descriptions/get_trace_attribute_deviations.md"))
	if err != nil {
		t.Fatal(err)
	}
	description := string(descriptionBytes)
	for _, field := range []string{
		`"target_share"`, `"control_share"`, `"percentage_point_delta"`,
		// Nullable upstream, so the description must not promise a finite one.
		`"ratio"`,
		`"target_missing"`, `"control_missing"`, `"rank"`,
		`"partial"`, `"truncated"`, `"warnings"`, `"evidence_quality"`,
		`"population"`, `"target_cohort"`, `"control_cohort"`,
		`"normalized_population_count"`, `"candidate_coverage"`,
		`"threshold"`, `"backend_duration_ms"`,
	} {
		if !strings.Contains(fixture, field) {
			t.Fatalf("description promises %s but the endpoint fixture has no such field", field)
		}
		if !strings.Contains(description, strings.Trim(field, `"`)) {
			t.Fatalf("endpoint field %s is not documented in the served description", field)
		}
	}
	// The description tells the model the endpoint never claims cause.
	if strings.Contains(fixture, `"claim_type": "cause"`) {
		t.Fatal("endpoint fixture claims cause")
	}
}

// These strings live in the endpoint, so pin them: a rename must fail here rather
// than leave the description pointing the model at a string that is gone.
func TestDeviationDescriptionWarningStringsAreDocumented(t *testing.T) {
	description, err := os.ReadFile(filepath.Clean("../../prompts/descriptions/get_trace_attribute_deviations.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, warning := range []string{
		"candidate_limit_reached",
		"minimum_cohort_size_not_met",
		"attribute_value_limit_reached",
		"ranked_result_limit_reduced_to_five",
	} {
		if !strings.Contains(string(description), warning) {
			t.Fatalf("description must document the %q warning", warning)
		}
	}
	lowerDescription := strings.ToLower(string(description))
	if strings.Contains(lowerDescription, "fall back to get_traces") || strings.Contains(lowerDescription, "fallback to get_traces") {
		t.Fatal("description must not reintroduce client-side cohort reconstruction")
	}
	if !strings.Contains(lowerDescription, "never reconstruct") {
		t.Fatal("description must make the no-reconstruction boundary explicit")
	}
	// excluded_reason values, not warnings — the description must not conflate them.
	for _, reason := range []string{
		"distinct_value_limit_exceeded",
		"sensitive_or_high_cardinality_policy",
	} {
		if !strings.Contains(string(description), reason) {
			t.Fatalf("description must document the %q exclusion reason", reason)
		}
	}
}

func TestDeviationDescriptionDistinguishesComparisonWindows(t *testing.T) {
	description, err := os.ReadFile(filepath.Clean("../../prompts/descriptions/get_trace_attribute_deviations.md"))
	if err != nil {
		t.Fatal(err)
	}
	recipes, err := agentskills.Files.ReadFile("on-call-runbook/references/tool_recipes.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"description": string(description), "recipes": string(recipes)} {
		for _, want := range []string{
			"`latency` and `errors` split spans within the same target window",
			"Only `time` compares separate target and baseline windows",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s must state %q", name, want)
			}
		}
	}
}

func TestDeviationNonConformingResponseIsRejected(t *testing.T) {
	fixture := deviationEndpointFixture(t)
	cases := map[string][]byte{
		"wrong contract version": bytes.Replace(fixture,
			[]byte(`"contract_version": "investigation-evidence/v1"`),
			[]byte(`"contract_version": "investigation-evidence/v2"`), 1),
		"contract key in another case": bytes.Replace(fixture,
			[]byte(`"contract_version": "investigation-evidence/v1"`),
			[]byte(`"CONTRACT_VERSION": "investigation-evidence/v1"`), 1),
		"contract key duplicated": bytes.Replace(fixture,
			[]byte(`"contract_version": "investigation-evidence/v1"`),
			[]byte(`"contract_version": "investigation-evidence/v2", "CONTRACT_VERSION": "investigation-evidence/v1"`), 1),
		"exact contract key duplicated": bytes.Replace(fixture,
			[]byte(`"contract_version": "investigation-evidence/v1"`),
			[]byte(`"contract_version": "investigation-evidence/v2", "contract_version": "investigation-evidence/v1"`), 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := callDeviationsHandler(t, http.StatusOK, body); err == nil {
				t.Fatal("expected a non-conforming response to be rejected")
			}
		})
	}
}
