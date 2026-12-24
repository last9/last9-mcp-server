package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var wideParsePipeline = []map[string]interface{}{
	{"type": "filter", "query": map[string]interface{}{"$and": []interface{}{
		map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}},
	}}},
	{"type": "parse", "parser": "logfmt", "field": "Body"},
	{"type": "aggregate", "aggregates": []interface{}{
		map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "n"},
	}, "groupby": map[string]interface{}{"attributes['route']": "route"}},
}

func statusLogServer(t *testing.T, status int) *httptest.Server {
	return statusLogServerWithBody(t, status, `{"error":"internal"}`)
}

func statusLogServerWithBody(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGetLogsHandler_ConfigurationFailureNamesCodeAndRegionWithoutScanGuidance(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if got := body["region"]; got != "eu-west-1" {
			t.Errorf("request region = %v, want eu-west-1", got)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"ERR_S3_CONFIG_MISSING"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := apiModeCfg(srv.URL)
	cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1", ClusterID: "cluster-eu"}}
	result, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: wideParsePipeline, LookbackMinutes: 60, Region: "eu-west-1",
	})
	if err != nil {
		t.Fatalf("handler returned a bare error: %v", err)
	}
	if result.Meta[utils.ErrorTypeMetaKey] != utils.SystemErrorType {
		t.Errorf("meta = %v, want the system_error tag kept", result.Meta)
	}
	text := utils.GetTextContent(t, result)
	for _, want := range []string{"ERR_S3_CONFIG_MISSING", "eu-west-1", "configuration error", "retrying will not help", "pass `region`"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q missing %q", text, want)
		}
	}
	if strings.Contains(text, scanCauseFailed) || strings.Contains(text, "shorten the window") {
		t.Errorf("configuration error has scan guidance: %s", text)
	}
	if _, ok := GetLogsInputSchema()["properties"].(map[string]interface{})["region"]; !ok {
		t.Fatal("configuration guidance recommends region, but get_logs schema does not accept it")
	}
}

func hangingLogServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv
}

func assertScanGuidance(t *testing.T, result *mcp.CallToolResult, err error, wantCause string, wantSteps ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("handler returned a bare error, want a result with l9_guidance: %v", err)
	}
	if !result.IsError {
		t.Fatal("result must be an error result")
	}
	if result.Meta[utils.ErrorTypeMetaKey] != utils.SystemErrorType {
		t.Errorf("meta = %v, want the system_error tag kept", result.Meta)
	}
	assertGuidancePayload(t, result, wantCause, wantSteps...)
}

// A 429 is the caller's load to shed, not a system fault, so its result
// carries guidance without the system_error tag.
func assertRateLimitGuidance(t *testing.T, result *mcp.CallToolResult, err error, wantSteps ...string) {
	t.Helper()
	if err != nil {
		t.Fatalf("handler returned a bare error, want a result with l9_guidance: %v", err)
	}
	if !result.IsError {
		t.Fatal("result must be an error result")
	}
	if result.Meta[utils.GuidanceCauseMetaKey] != scanCauseRateLimited {
		t.Errorf("meta = %v, want l9_guidance_cause=%s", result.Meta, scanCauseRateLimited)
	}
	assertGuidancePayload(t, result, scanCauseRateLimited, wantSteps...)
}

func assertGuidancePayload(t *testing.T, result *mcp.CallToolResult, wantCause string, wantSteps ...string) {
	t.Helper()
	payload := parseToolJSONResult(t, result)
	if msg, _ := payload["error"].(string); msg == "" {
		t.Errorf("payload %v must keep the upstream error text", payload)
	}
	guidance, ok := payload["l9_guidance"].(map[string]any)
	if !ok {
		t.Fatalf("payload %v has no l9_guidance", payload)
	}
	if guidance["cause"] != wantCause {
		t.Errorf("cause = %v, want %s", guidance["cause"], wantCause)
	}
	text := guidanceText(guidance)
	for _, want := range append(wantSteps, "unchanged") {
		if !strings.Contains(text, want) {
			t.Errorf("guidance %q missing %q", text, want)
		}
	}
}

func TestGetLogsHandler_ScanFailureCarriesGuidance(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := statusLogServer(t, status)
			result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery: wideParsePipeline,
				StartTimeISO: "2026-10-09T00:00:00Z",
				EndTimeISO:   "2026-10-16T00:00:00Z",
			})
			assertScanGuidance(t, result, err, "scan_failed", "`$containsWords`", "before", "`parse`", "shorten the window")
		})
	}
}

func TestGetLogsHandler_ScanTimeoutCarriesGuidance(t *testing.T) {
	srv := hangingLogServer(t)
	cfg := apiModeCfg(srv.URL)
	cfg.LogSearchTimeout = 50 * time.Millisecond

	result, _, err := NewGetLogsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: wideParsePipeline,
		StartTimeISO: "2026-10-09T00:00:00Z",
		EndTimeISO:   "2026-10-16T00:00:00Z",
	})
	assertScanGuidance(t, result, err, "timeout", "`$containsWords`", "`parse`", "shorten the window")
}

func TestGetLogsHandler_GatewayTimeoutCarriesTimeoutGuidance(t *testing.T) {
	srv := statusLogServer(t, http.StatusGatewayTimeout)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: wideParsePipeline, LookbackMinutes: 60,
	})
	assertScanGuidance(t, result, err, "timeout", "shorten the window")
}

func TestGetLogsHandler_RateLimitCarriesGuidance(t *testing.T) {
	srv := statusLogServer(t, http.StatusTooManyRequests)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: wideParsePipeline, LookbackMinutes: 60,
	})
	assertRateLimitGuidance(t, result, err, "`$containsWords`", "shorten the window")
}

func TestGetLogsHandler_BadRequestStaysAPlainError(t *testing.T) {
	srv := statusLogServer(t, http.StatusBadRequest)
	result, _, err := NewGetLogsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: wideParsePipeline, LookbackMinutes: 60,
	})
	if err == nil || result != nil {
		t.Fatalf("a 400 is the caller's to fix and keeps its plain error; got result=%v err=%v", result, err)
	}
}

func TestGetLogPatterns_ScanFailureCarriesGuidance(t *testing.T) {
	srv := statusLogServer(t, http.StatusInternalServerError)
	result, _, err := NewGetLogPatternsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
		LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "checkout", LookbackMinutes: 7 * 24 * 60, SampleSize: 5000},
	})
	assertScanGuidance(t, result, err, "scan_failed", "`body_filters`", "shorten the window", "`sample_size`")
}

func TestGetLogPatternsConfigurationGuidanceUsesAcceptedRegionArgument(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if got := body["region"]; got != "eu-west-1" {
			t.Errorf("request region = %v, want eu-west-1", got)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"ERR_S3_CONFIG_MISSING"}`))
	}))
	t.Cleanup(srv.Close)
	cfg := apiModeCfg(srv.URL)
	cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1", ClusterID: "cluster-eu"}}
	result, _, err := NewGetLogPatternsHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
		LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "checkout", LookbackMinutes: 60, Region: "eu-west-1"},
	})
	if err != nil {
		t.Fatalf("handler returned a bare error: %v", err)
	}
	text := utils.GetTextContent(t, result)
	if !strings.Contains(text, "pass `region`") {
		t.Fatalf("configuration guidance does not recommend region: %s", text)
	}
	if !strings.Contains(text, "eu-west-1") {
		t.Fatalf("configuration guidance does not name the attempted region: %s", text)
	}
	if _, ok := GetLogPatternsInputSchema().Properties["region"]; !ok {
		t.Fatal("configuration guidance recommends region, but get_log_patterns schema does not accept it")
	}
}

func TestGetLogPatterns_ScanTimeoutCarriesGuidance(t *testing.T) {
	srv := statusLogServer(t, http.StatusGatewayTimeout)
	result, _, err := NewGetLogPatternsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
		LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "checkout", LookbackMinutes: 7 * 24 * 60, SampleSize: 5000},
	})
	assertScanGuidance(t, result, err, "timeout", "`body_filters`", "shorten the window", "`sample_size`")
}

// The 429 message is shared by every scan tool, so only a tool's own steps may
// name filter operators: get_log_patterns has no pipeline filters.
func TestGetLogPatterns_RateLimitGuidanceNamesOnlyItsOwnFilters(t *testing.T) {
	srv := statusLogServer(t, http.StatusTooManyRequests)
	result, _, err := NewGetLogPatternsHandler(srv.Client(), apiModeCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
		LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "checkout", LookbackMinutes: 7 * 24 * 60, SampleSize: 5000},
	})
	assertRateLimitGuidance(t, result, err, "`body_filters`", "shorten the window", "`sample_size`")
	if text := utils.GetTextContent(t, result); strings.Contains(text, "$contains") {
		t.Errorf("get_log_patterns guidance names a get_logs operator it does not accept: %s", text)
	}
}
