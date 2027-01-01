package logs

import (
	"context"
	"sync"

	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// scanAdmission admits log scans a tool generates while it runs, such as
// attribute-discovery samples, through the planned query's guardrail, charging
// only scans that run. A nil admission allows every scan.
type scanAdmission struct {
	guard *guardrail.Guard
	req   *mcp.CallToolRequest
	tool  string

	mu    sync.Mutex
	hints []string
}

func newScanAdmission(guard *guardrail.Guard, req *mcp.CallToolRequest, tool string) *scanAdmission {
	return &scanAdmission{guard: guard, req: req, tool: tool}
}

// admitSample reports whether an optional discovery sample may run. A blocked
// sample is skipped rather than failing the tool call, because discovery is
// best-effort and the requested query was already admitted.
func (a *scanAdmission) admitSample(ctx context.Context, pipeline []map[string]interface{}, startMs, endMs int64, index string) bool {
	if a == nil {
		return true
	}
	v := a.guard.Check(ctx, a.req, guardrail.Query{
		Tool: a.tool, Signal: guardrail.Logs, Pipeline: pipeline,
		StartMs: startMs, EndMs: endMs, Index: index,
	})
	hints := v.Hints
	if v.Blocked {
		// The verdict's own hint says the query was rejected; the requested one was not.
		hints = []string{"query_guardrail[" + v.Decision.Reason + "] attribute discovery skipped its log sample; body-derived field hints may be missing: " + v.Decision.Guidance}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hints = append(a.hints, hints...)
	return !v.Blocked
}

// addHints copies the hints of every admitted or skipped scan into env.
func (a *scanAdmission) addHints(env *utils.ResultEnvelope) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, h := range a.hints {
		env.Hint(h)
	}
}
