package traces

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/telemetry/guardrail/guardrailtest"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newGuardrailServer answers every query with one span.
func newGuardrailServer(t *testing.T, estimateStatus int, estimate string) *guardrailtest.Server {
	return guardrailtest.NewServer(t, estimateStatus, estimate, traceAPIResponse(1))
}

func guardrailConfig(url, mode string) models.Config {
	cfg := testChunkTracesConfig(url)
	cfg.QueryGuardrail = guardrailtest.Limits(mode)
	return cfg
}

var serviceSpanFilter = []map[string]interface{}{
	{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}},
}

const twoDaysMinutes = 48 * 60

func callGuardedGetTraces(t *testing.T, s *guardrailtest.Server, mode string, args GetTracesArgs) *mcp.CallToolResult {
	t.Helper()
	result, _, err := NewGetTracesHandler(s.Client(), guardrailConfig(s.URL, mode))(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestGetTracesGuardrailEnforceRejectNeverQueries(t *testing.T) {
	tests := []struct {
		name     string
		estimate string
		args     GetTracesArgs
		reason   string
	}{
		{"unscoped window over the cap", `{"data":{"bytes":10}}`,
			GetTracesArgs{TracejsonQuery: nonEmptyServiceFilter(), LookbackMinutes: twoDaysMinutes}, guardrail.ReasonRangeTooWide},
		{"unscoped scan over the scope threshold", `{"data":{"bytes":1001}}`,
			GetTracesArgs{TracejsonQuery: nonEmptyServiceFilter(), LookbackMinutes: 60}, guardrail.ReasonUnscopedQuery},
		{"scoped scan over the budget", `{"data":{"bytes":5001}}`,
			GetTracesArgs{TracejsonQuery: serviceSpanFilter, LookbackMinutes: 60}, guardrail.ReasonScanBudgetExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newGuardrailServer(t, http.StatusOK, tt.estimate)
			result := callGuardedGetTraces(t, s, guardrail.ModeEnforce, tt.args)

			if n := s.QueryCalls.Load(); n != 0 {
				t.Fatalf("upstream query called %d times on an enforce reject", n)
			}
			if !result.IsError || !strings.Contains(utils.GetTextContent(t, result), tt.reason) {
				t.Fatalf("isError=%v text=%q", result.IsError, utils.GetTextContent(t, result))
			}
			if guardrailtest.EnvelopeHint(t, result, "query_guardrail["+tt.reason+"] rejected") == "" {
				t.Errorf("envelope lacks the %s hint", tt.reason)
			}
		})
	}
}

func TestGetTracesGuardrailShadowRunsAndHints(t *testing.T) {
	s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":5001}}`)
	result := callGuardedGetTraces(t, s, guardrail.ModeShadow, GetTracesArgs{TracejsonQuery: serviceSpanFilter, LookbackMinutes: 60})

	if result.IsError || s.QueryCalls.Load() == 0 {
		t.Fatalf("shadow blocked the query: isError=%v queries=%d", result.IsError, s.QueryCalls.Load())
	}
	if guardrailtest.EnvelopeHint(t, result, "query_guardrail["+guardrail.ReasonScanBudgetExceeded+"] would be rejected") == "" {
		t.Fatalf("hints = %v", utils.GetResultEnvelope(t, result).Hints)
	}
}

func TestGetTracesGuardrailOffSkipsEstimate(t *testing.T) {
	s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":5001}}`)
	result := callGuardedGetTraces(t, s, guardrail.ModeOff, GetTracesArgs{TracejsonQuery: nonEmptyServiceFilter(), LookbackMinutes: twoDaysMinutes})

	if result.IsError || s.EstimateCalls.Load() != 0 || s.QueryCalls.Load() == 0 {
		t.Fatalf("isError=%v estimates=%d queries=%d", result.IsError, s.EstimateCalls.Load(), s.QueryCalls.Load())
	}
}

func callGuardedGetServiceTraces(t *testing.T, s *guardrailtest.Server, mode string, args GetServiceTracesArgs) *mcp.CallToolResult {
	t.Helper()
	result, _, err := GetServiceTracesHandler(s.Client(), guardrailConfig(s.URL, mode))(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	return result
}

func TestGetServiceTracesGuardrailEnforceRejectNeverQueries(t *testing.T) {
	s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":5001}}`)
	result := callGuardedGetServiceTraces(t, s, guardrail.ModeEnforce, GetServiceTracesArgs{ServiceName: "api", LookbackMinutes: 60})

	if n := s.QueryCalls.Load(); n != 0 {
		t.Fatalf("upstream query called %d times on an enforce reject", n)
	}
	if !result.IsError || guardrailtest.EnvelopeHint(t, result, "query_guardrail["+guardrail.ReasonScanBudgetExceeded+"] rejected") == "" {
		t.Fatalf("isError=%v hints=%v", result.IsError, utils.GetResultEnvelope(t, result).Hints)
	}
}

func TestGetServiceTracesGuardrailShadowRunsAndHints(t *testing.T) {
	s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":5001}}`)
	result := callGuardedGetServiceTraces(t, s, guardrail.ModeShadow, GetServiceTracesArgs{ServiceName: "api", LookbackMinutes: twoDaysMinutes})

	if result.IsError || s.QueryCalls.Load() != 1 {
		t.Fatalf("shadow blocked the query: isError=%v queries=%d", result.IsError, s.QueryCalls.Load())
	}
	if !strings.HasPrefix(utils.GetTextContent(t, result), `{"data":[{"trace_id":"trace-0"`) {
		t.Errorf("payload text changed: %s", utils.GetTextContent(t, result))
	}
	if guardrailtest.EnvelopeHint(t, result, "query_guardrail["+guardrail.ReasonScanBudgetExceeded+"] would be rejected") == "" {
		t.Fatalf("hints = %v", utils.GetResultEnvelope(t, result).Hints)
	}
	if guardrailtest.EnvelopeHint(t, result, "query_guardrail["+guardrail.ReasonRangeTooWide+"]") != "" {
		t.Error("a service-scoped query was held to the unscoped range cap")
	}
}

// An exact trace lookup reads one trace by id from its own endpoint; there is
// no scan to estimate.
func TestGetServiceTracesGuardrailSkipsTraceIDLookup(t *testing.T) {
	s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":5001}}`)
	result := callGuardedGetServiceTraces(t, s, guardrail.ModeEnforce, GetServiceTracesArgs{TraceID: "ea8148dece205073096e4ad48145b08a"})

	if result.IsError || s.EstimateCalls.Load() != 0 || s.QueryCalls.Load() != 1 {
		t.Fatalf("isError=%v estimates=%d queries=%d", result.IsError, s.EstimateCalls.Load(), s.QueryCalls.Load())
	}
}

// The tracejson sanitizer accepts `where` as a `filter` alias, so a scoped
// `where` must escape the unscoped range cap when no estimate is available.
func TestGetTracesGuardrailScopedStageAliasesSkipRangeCap(t *testing.T) {
	for _, stage := range []string{"filter", "where"} {
		t.Run(stage, func(t *testing.T) {
			s := newGuardrailServer(t, http.StatusNotFound, `404 page not found`)
			pipeline := []map[string]interface{}{
				{"type": stage, "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}}},
			}
			result := callGuardedGetTraces(t, s, guardrail.ModeEnforce, GetTracesArgs{TracejsonQuery: pipeline, LookbackMinutes: twoDaysMinutes})

			if result.IsError || s.QueryCalls.Load() == 0 {
				t.Fatalf("service-scoped %s query blocked: isError=%v queries=%d text=%q",
					stage, result.IsError, s.QueryCalls.Load(), utils.GetTextContent(t, result))
			}
		})
	}
}

func TestGetTracesGuardrailEstimateUnavailableStillRuns(t *testing.T) {
	s := newGuardrailServer(t, http.StatusBadRequest, `{"error":"bad pipeline"}`)
	result := callGuardedGetTraces(t, s, guardrail.ModeEnforce, GetTracesArgs{TracejsonQuery: serviceSpanFilter, LookbackMinutes: 60})

	if result.IsError || s.QueryCalls.Load() == 0 {
		t.Fatalf("estimate failure blocked the query: isError=%v queries=%d", result.IsError, s.QueryCalls.Load())
	}
	if guardrailtest.EnvelopeHint(t, result, "query_guardrail["+guardrail.ReasonEstimateUnavailable+"]") == "" {
		t.Fatalf("hints = %v", utils.GetResultEnvelope(t, result).Hints)
	}
}

// A region override must price the scan in the region the query reads.
func TestTraceGuardrailEstimatesInRequestedRegion(t *testing.T) {
	regionConfig := func(url string) models.Config {
		cfg := guardrailConfig(url, guardrail.ModeShadow)
		cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1"}}
		return cfg
	}
	calls := map[string]func(s *guardrailtest.Server) error{
		"get_traces": func(s *guardrailtest.Server) error {
			_, _, err := NewGetTracesHandler(s.Client(), regionConfig(s.URL))(context.Background(), &mcp.CallToolRequest{},
				GetTracesArgs{TracejsonQuery: serviceSpanFilter, LookbackMinutes: 60, Region: "eu-west-1"})
			return err
		},
		"get_service_traces": func(s *guardrailtest.Server) error {
			_, _, err := GetServiceTracesHandler(s.Client(), regionConfig(s.URL))(context.Background(), &mcp.CallToolRequest{},
				GetServiceTracesArgs{ServiceName: "api", LookbackMinutes: 60, Region: "eu-west-1"})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			s := newGuardrailServer(t, http.StatusOK, `{"data":{"bytes":10}}`)
			if err := call(s); err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if got, _ := s.EstimateRegion.Load().(string); got != "eu-west-1" {
				t.Errorf("estimate region = %q, want eu-west-1", got)
			}
		})
	}
}
