package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestResourceProjectionUsesRawResourceLabel(t *testing.T) {
	queryResult := `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"resource_k8s.container.name":"checkout","msg":"attribute message"},"values":[["1700000000000000000","fallback body"]]}]}}`
	for _, searchAPI := range []bool{false, true} {
		t.Run(fmt.Sprintf("search_api=%t", searchAPI), func(t *testing.T) {
			body := queryResult
			if searchAPI {
				body = `{"query_result":` + queryResult + `}`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(srv.Close)
			cfg := apiModeCfg(srv.URL)
			cfg.UseLogSearchAPI = searchAPI

			result, _, err := NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:       "api",
				StartTimeISO:      "2023-11-14T22:13:20Z",
				EndTimeISO:        "2023-11-14T22:23:20Z",
				ResponseMode:      "raw",
				MessageField:      `resources['k8s.container.name']`,
				IncludeAttributes: []string{`resources['k8s.container.name']`, `attributes['msg']`},
			})
			if err != nil {
				t.Fatal(err)
			}
			var response struct {
				Rows []LogEntry `json:"rows"`
			}
			if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
				t.Fatal(err)
			}
			if got := response.Rows[0].Message; got != "checkout" {
				t.Fatalf("resource message = %q", got)
			}
			if got := response.Rows[0].Attributes; got["resource_k8s.container.name"] != "checkout" || got["msg"] != "attribute message" {
				t.Fatalf("attributes = %#v", got)
			}
		})
	}
}

func TestProjectedMessageDistinguishesMissingFromExactValues(t *testing.T) {
	queryResult := `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"msg":"  first line\n\tsecond line  "},"values":[["1700000000000000000","padded fallback"]]},{"stream":{"msg":" \t\n "},"values":[["1700000001000000000","whitespace fallback"]]},{"stream":{"msg":"<nil>"},"values":[["1700000002000000000","literal fallback"]]},{"stream":{"msg":null},"values":[["1700000003000000000","null fallback"]]},{"stream":{},"values":[["1700000004000000000","missing fallback"]]}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(queryResult))
	}))
	t.Cleanup(srv.Close)
	cfg := apiModeCfg(srv.URL)
	cfg.UseLogSearchAPI = false

	result, _, err := NewGetServiceLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:  "api",
		StartTimeISO: "2023-11-14T22:13:20Z",
		EndTimeISO:   "2023-11-14T22:23:20Z",
		ResponseMode: "raw",
		MessageField: `attributes['msg']`,
	})
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Rows []LogEntry `json:"rows"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"  first line\n\tsecond line  ",
		"whitespace fallback",
		"<nil>",
		"null fallback",
		"missing fallback",
	}
	for i, expected := range want {
		if got := response.Rows[i].Message; got != expected {
			t.Errorf("row %d projected message = %q, want %q", i, got, expected)
		}
	}
}

func TestParseServiceLogEntriesProjectsMessageAndAttributes(t *testing.T) {
	response := map[string]any{"data": map[string]any{"resultType": "streams", "result": []any{
		map[string]any{"stream": map[string]any{"severity": "INFO", "msg": "order 42 failed", "status": "500", "ignored": "secret"}, "values": []any{
			[]any{"1700000000000000000", "prod_api"},
		}},
		map[string]any{"stream": map[string]any{"msg": "", "status": "200"}, "values": []any{
			[]any{"1700000001000000000", "fallback body"},
		}},
	}}}

	entries := parseServiceLogEntries(response, "api", serviceLogProjection{
		messageField: `attributes['msg']`,
		attributes:   []string{"msg", "status"},
	})
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if entries[0].Message != "order 42 failed" || entries[1].Message != "fallback body" {
		t.Fatalf("messages = %q, %q", entries[0].Message, entries[1].Message)
	}
	if entries[0].Attributes["status"] != "500" || len(entries[0].Attributes) != 2 {
		t.Fatalf("attributes = %#v", entries[0].Attributes)
	}
}

func TestGetServiceLogsRejectsInvalidProjectionBeforeRequest(t *testing.T) {
	handler := NewGetServiceLogsHandler(nil, apiModeCfg("http://unused"))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:  "api",
		MessageField: `attributes["msg"]`,
	})
	if err == nil || !strings.Contains(err.Error(), "single quotes") {
		t.Fatalf("error = %v", err)
	}
}

func TestLogProjectionErrorsNameOnlySupportedSelectors(t *testing.T) {
	for _, field := range []string{"user.id", `attributes['`} {
		_, err := compileLogProjectionField(field, "message_field")
		if err == nil {
			t.Fatalf("compileLogProjectionField(%q) succeeded", field)
		}
		if strings.Contains(err.Error(), "ServiceName") || !strings.Contains(err.Error(), "attribute or resource selector") {
			t.Errorf("compileLogProjectionField(%q) error = %q", field, err)
		}
	}
}

func TestMessageProjectionRejectsCanonicalFieldsAcrossTools(t *testing.T) {
	tests := map[string]func() error{
		"get_logs": func() error {
			_, _, err := NewGetLogsHandler(nil, apiModeCfg("http://unused"))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
				MessageField: "SeverityText",
			})
			return err
		},
		"get_service_logs": func() error {
			_, _, err := NewGetServiceLogsHandler(nil, apiModeCfg("http://unused"))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:  "api",
				MessageField: "SeverityText",
			})
			return err
		},
		"get_service_logs_include_attributes": func() error {
			_, _, err := NewGetServiceLogsHandler(nil, apiModeCfg("http://unused"))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:       "api",
				IncludeAttributes: []string{"SeverityText"},
			})
			return err
		},
		"get_log_patterns": func() error {
			_, _, err := NewGetLogPatternsHandler(nil, apiModeCfg("http://unused"))(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
				LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "api"},
				MessageField:        "SeverityText",
			})
			return err
		},
	}

	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			err := run()
			if err == nil || !strings.Contains(err.Error(), "attribute or resource selector") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestValidateIncludedAttributesBoundsProjection(t *testing.T) {
	tooMany := make([]string, maxIncludedLogAttributes+1)
	for i := range tooMany {
		tooMany[i] = "field"
	}
	if _, err := validateIncludedAttributes(tooMany); err == nil {
		t.Fatal("expected count limit error")
	}
	if _, err := validateIncludedAttributes([]string{strings.Repeat("x", maxIncludedLogAttributeBytes+1)}); err == nil {
		t.Fatal("expected byte limit error")
	}
}

func TestProjectStreamAttributesSkipsOversizedValues(t *testing.T) {
	stream := map[string]any{
		"first": strings.Repeat("x", maxProjectedAttributeBytes),
		"last":  "kept",
	}

	got := projectStreamAttributes(stream, []string{"first", "last"})
	if len(got) != 1 || got["last"] != "kept" {
		t.Fatalf("attributes = %#v, want only later fitting attribute", got)
	}
}

func TestGetServiceLogsInputSchemaDocumentsAttributeProjection(t *testing.T) {
	properties := GetServiceLogsInputSchema()["properties"].(map[string]interface{})
	description := properties["include_attributes"].(map[string]interface{})["description"].(string)
	for _, want := range []string{"bare simple names", "attributes['x']", "resources['x']", "1024", "raw mode"} {
		if !strings.Contains(description, want) {
			t.Errorf("include_attributes description %q does not contain %q", description, want)
		}
	}
}

func TestLogSummaryUsesMessageFieldAndSuggestsItByDefault(t *testing.T) {
	values := make([]any, 25)
	for i := range values {
		values[i] = []any{"1700000000000000000", "prod_api"}
	}
	result := map[string]any{"data": map[string]any{"resultType": "streams", "result": []any{
		map[string]any{"stream": map[string]any{"msg": "request 42 failed"}, "values": values},
	}}}

	defaultSummary := summarizeLogResultForWire(result, logSummaryScope{})
	if !strings.Contains(defaultSummary["message_field_hint"].(string), `attributes['msg']`) {
		t.Fatalf("hint = %#v", defaultSummary["message_field_hint"])
	}
	selected := summarizeLogResultForWire(result, logSummaryScope{messageField: `attributes['msg']`})
	summary := selected["summary"].(logSummary)
	if got := summary.Patterns[0].Template; got != "request <*> failed" {
		t.Fatalf("template = %q", got)
	}
}

func TestSummaryHintRespectsMaxSummaryChars(t *testing.T) {
	entries := make([]LogEntry, 25)
	values := make([]any, len(entries))
	for i := range entries {
		entries[i] = LogEntry{Message: "constant body", suggestedMessageField: `attributes['msg']`}
		values[i] = []any{"1700000000000000000", "constant body"}
	}

	for name, summarize := range map[string]func(string) map[string]any{
		"get_logs": func(padding string) map[string]any {
			result := map[string]any{
				"padding": padding,
				"data": map[string]any{"resultType": "streams", "result": []any{
					map[string]any{"stream": map[string]any{"msg": "selected message"}, "values": values},
				}},
			}
			return summarizeLogResultForWire(result, logSummaryScope{})
		},
		"get_service_logs": func(padding string) map[string]any {
			logs := &ServiceLogsResponse{Service: padding, Logs: entries}
			result, ok := summarizeServiceLogs(logs, serviceLogsSummaryScope{})
			if !ok {
				t.Fatal("service logs were not summarized")
			}
			return result
		},
	} {
		t.Run(name, func(t *testing.T) {
			largest := 0
			for paddingBytes := maxSummaryChars; paddingBytes >= 0; paddingBytes-- {
				result := summarize(strings.Repeat("x", paddingBytes))
				if _, ok := result["message_field_hint"]; !ok {
					continue
				}
				largest = max(largest, len(formatJSON(result)))
			}
			if largest > maxSummaryChars {
				t.Fatalf("summary with hint is %d characters, want <= %d", largest, maxSummaryChars)
			}
		})
	}
}

func TestMessageProjectionTreatsBodyAsDefault(t *testing.T) {
	for _, field := range []string{"Body", " Body ", "body"} {
		projection, err := compileLogProjection(field, nil)
		if err != nil {
			t.Fatalf("compileLogProjection(%q) error = %v", field, err)
		}
		if projection.messageField != "" {
			t.Errorf("compileLogProjection(%q).messageField = %q, want default", field, projection.messageField)
		}
	}
}
