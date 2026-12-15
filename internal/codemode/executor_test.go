package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ctxKey struct{}

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: s}},
	}
}

func errResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: s}},
	}
}

func testRegistry(t *testing.T) *Registry {
	t.Helper()
	return NewRegistry([]ToolEntry{
		{
			Name:        "get_logs",
			Title:       "Get Logs",
			Description: "Query logs using logjson pipeline.\nSecond line of detail.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []any{"query"},
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer"},
					"order": map[string]any{"type": "string", "enum": []any{"asc", "desc"}},
				},
			},
			Call: func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
				tok, _ := ctx.Value(ctxKey{}).(string)
				b, _ := json.Marshal(map[string]any{
					"token_seen": tok,
					"query":      args["query"],
					"rows": []map[string]any{
						{"level": "error", "msg": "timeout"},
						{"level": "info", "msg": "ok"},
						{"level": "error", "msg": "conn refused"},
					},
				})
				return textResult(string(b)), nil
			},
		},
		{
			Name:        "get_service_summary",
			Title:       "Get Service Summary",
			Description: "Returns RED metrics summary for services.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"env": map[string]any{"type": "string"},
				},
			},
			Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
				b, _ := json.Marshal([]map[string]any{
					{"service": "checkout", "error_rate": 0.12, "env": args["env"]},
					{"service": "payments", "error_rate": 0.01, "env": args["env"]},
				})
				return textResult(string(b)), nil
			},
		},
		{
			Name:        "failing_tool",
			Title:       "Failing Tool",
			Description: "Always returns a tool error.",
			InputSchema: map[string]any{"type": "object"},
			Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
				return errResult("bad query syntax"), nil
			},
		},
	})
}

func TestRegistrySearchAndSignature(t *testing.T) {
	reg := testRegistry(t)

	all := reg.Search("", 10, searchDetailDefault)
	if len(all) != 3 {
		t.Fatalf("empty query returned %d tools, want 3", len(all))
	}

	exact := reg.Search("get_logs", 10, searchDetailDefault)
	if len(exact) != 1 || exact[0].Name != "get_logs" {
		t.Fatalf("exact search = %+v, want get_logs", exact)
	}
	if exact[0].InputSchema == nil || !strings.Contains(exact[0].Description, "Second line") {
		t.Fatalf("exact match should include full description and schema: %+v", exact[0])
	}
	wantSig := `last9.get_logs({ limit?: number, order?: "asc" | "desc", query: string })`
	if exact[0].Signature != wantSig {
		t.Fatalf("signature = %q, want %q", exact[0].Signature, wantSig)
	}

	kw := reg.Search("metrics RED", 5, searchDetailDefault)
	if len(kw) == 0 || kw[0].Name != "get_service_summary" {
		t.Fatalf("keyword search = %+v, want get_service_summary first", kw)
	}
}

func TestRegistrySearchAppliesLimitToEveryQuery(t *testing.T) {
	entries := make([]ToolEntry, 12)
	for i := range entries {
		entries[i] = ToolEntry{
			Name:        fmt.Sprintf("get_matching_tool_%02d", i),
			Description: "Returns matching test data.",
		}
	}
	reg := NewRegistry(entries)

	tests := []struct {
		name  string
		query string
		limit int
		want  int
	}{
		{name: "empty query default", want: 10},
		{name: "empty query explicit", limit: 3, want: 3},
		{name: "non-empty query explicit", query: "matching", limit: 4, want: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := len(reg.Search(tt.query, tt.limit, searchDetailDefault)); got != tt.want {
				t.Fatalf("Search(%q, %d) returned %d tools, want %d", tt.query, tt.limit, got, tt.want)
			}
		})
	}
}

func TestRegistrySearchDetailLevels(t *testing.T) {
	reg := NewRegistry([]ToolEntry{
		{Name: "get_logs", Description: "Query logs.\nFull details.", InputSchema: map[string]any{"type": "object"}},
		{Name: "get_metrics", Description: "Query metrics.\nFull details.", InputSchema: map[string]any{"type": "object"}},
	})
	for _, tt := range []struct {
		level           SearchDetailLevel
		wantSignature   bool
		wantDescription bool
		wantInputSchema bool
	}{
		{level: SearchDetailNames},
		{level: SearchDetailSignatures, wantSignature: true},
		{level: SearchDetailFull, wantSignature: true, wantDescription: true, wantInputSchema: true},
	} {
		for _, query := range []string{"metrics", "get_metrics"} {
			t.Run(string(tt.level)+"/"+query, func(t *testing.T) {
				matches := reg.Search(query, 1, tt.level)
				if len(matches) != 1 {
					t.Fatalf("Search returned %d matches, want 1", len(matches))
				}
				got := matches[0]
				if (got.Signature != "") != tt.wantSignature || (got.Description != "") != tt.wantDescription || (got.InputSchema != nil) != tt.wantInputSchema {
					t.Fatalf("Search detail %q = %+v", tt.level, got)
				}
			})
		}
	}
}

func TestExecutorRunSyncAndAwait(t *testing.T) {
	reg := testRegistry(t)
	exec := NewExecutor(reg, Limits{})
	ctx := context.WithValue(context.Background(), ctxKey{}, "req-tok-123")

	res, err := exec.Run(ctx, `
		const data = await last9.get_logs({ query: "service=checkout" });
		const errors = data.rows.filter(r => r.level === "error");
		return { count: errors.length, token: data.token_seen };
	`)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if len(res.Calls) != 1 || res.Calls[0].Tool != "get_logs" {
		t.Fatalf("Calls = %+v, want 1 get_logs call", res.Calls)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(res.Output), &got); err != nil {
		t.Fatalf("unmarshal output %q: %v", res.Output, err)
	}
	if got["count"] != float64(2) || got["token"] != "req-tok-123" {
		t.Fatalf("got = %+v, want count=2 and token=req-tok-123", got)
	}
}

func TestRecordedCallFieldsStayJSONSafeAndByteBounded(t *testing.T) {
	for _, size := range []int{DefaultMaxEvidenceBytes - 1, DefaultMaxEvidenceBytes, DefaultMaxEvidenceBytes + 1} {
		got, truncated := boundEvidence(strings.Repeat("x", size), DefaultMaxEvidenceBytes)
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatalf("marshal bounded evidence: %v", err)
		}
		if len(encoded) > DefaultMaxEvidenceBytes+64 {
			t.Fatalf("bounded evidence encoded to %d bytes", len(encoded))
		}
		if truncated != (size+2 > DefaultMaxEvidenceBytes) {
			t.Fatalf("size %d truncated = %v", size, truncated)
		}
	}

	got := boundArguments(map[string]any{"unsupported": func() {}})
	if truncated, _ := got["_truncated"].(bool); !truncated {
		t.Fatalf("recordArgs returned unmarshalable args: %#v", got)
	}
}

func TestExecutorContainsInnerToolPanics(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	reg := NewRegistry([]ToolEntry{{
		Name:        "panicking_tool",
		InputSchema: map[string]any{"type": "object"},
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			panic("handler exploded")
		},
	}})
	exec := NewExecutor(reg, Limits{})

	_, err := exec.Run(context.Background(), `return last9.panicking_tool({});`)
	if err == nil || !strings.Contains(err.Error(), `panicking_tool failed unexpectedly`) {
		t.Fatalf("Run error = %v, want contained inner-tool panic", err)
	}
	logOutput := logs.String()
	for _, want := range []string{`"msg":"code mode inner tool panicked"`, `"tool":"panicking_tool"`, `"panic_type":"string"`, `"stack":`} {
		if !strings.Contains(logOutput, want) {
			t.Errorf("panic log = %q, want %q", logOutput, want)
		}
	}
	if strings.Contains(logOutput, "handler exploded") {
		t.Errorf("panic log exposed panic value: %q", logOutput)
	}

	reg = NewRegistry([]ToolEntry{{
		Name:        "healthy_tool",
		InputSchema: map[string]any{"type": "object"},
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return textResult("healthy"), nil
		},
	}})
	res, err := NewExecutor(reg, Limits{}).Run(context.Background(), `return last9.healthy_tool({});`)
	if err != nil {
		t.Fatalf("healthy run after panic failed: %v", err)
	}
	if res.Output != "healthy" {
		t.Fatalf("healthy output = %q, want healthy", res.Output)
	}
}

func TestWorkerPreservesPlainTextToolResults(t *testing.T) {
	reg := NewRegistry([]ToolEntry{
		{
			Name: "recommend_alert_config",
			Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
				return textResult("first line\nsecond line"), nil
			},
		},
	})
	exec := NewExecutor(reg, Limits{})

	res, err := exec.Run(context.Background(), `return last9.recommend_alert_config({});`)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Output != "first line\nsecond line" {
		t.Fatalf("output = %q, want original plain text", res.Output)
	}
}

func TestExecutorUsesFirstToolResultTextBlock(t *testing.T) {
	const payload = `{"service":"checkout"}`
	reg := NewRegistry([]ToolEntry{{
		Name: "get_service",
		Call: func(_ context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{
				&mcp.TextContent{Text: payload},
				&mcp.TextContent{Text: "Datasource: prod-us"},
			}}, nil
		},
	}})

	res, err := NewExecutor(reg, Limits{}).Run(context.Background(), `return last9.get_service({});`)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res.Output != `{"service":"checkout"}` {
		t.Fatalf("output = %q, want parsed payload only", res.Output)
	}
	wantEvidence := map[string]any{"service": "checkout"}
	if len(res.Calls) != 1 || !reflect.DeepEqual(res.Calls[0].Evidence, wantEvidence) {
		t.Fatalf("calls = %+v, want payload-only evidence %v", res.Calls, wantEvidence)
	}
}

func TestExecutorParallel(t *testing.T) {
	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var releaseOnce sync.Once
	concurrent := make(chan struct{})
	reg := NewRegistry([]ToolEntry{
		{
			Name: "slow_read",
			Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				if cur == 2 {
					releaseOnce.Do(func() { close(concurrent) })
				}
				select {
				case <-concurrent:
				case <-time.After(5 * time.Second):
				}
				b, _ := json.Marshal(args)
				return textResult(string(b)), nil
			},
		},
	})
	exec := NewExecutor(reg, Limits{MaxConcurrency: 4})
	res, err := exec.Run(context.Background(), `
		const out = last9.parallel({
			a: { tool: "slow_read", args: { id: 1 } },
			b: { tool: "slow_read", args: { id: 2 } },
			c: { tool: "slow_read", args: { id: 3 } },
		});
		return [out.a.id, out.b.id, out.c.id];
	`)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if maxInFlight.Load() < 2 {
		t.Fatalf("maxInFlight = %d, expected concurrent execution >= 2", maxInFlight.Load())
	}
	if len(res.Calls) != 3 {
		t.Fatalf("Calls = %d, want 3", len(res.Calls))
	}
	for _, call := range res.Calls {
		id := call.Arguments["id"]
		wantEvidence := map[string]any{"id": id}
		if !reflect.DeepEqual(call.Evidence, wantEvidence) {
			t.Errorf("call with arguments %v has evidence %#v, want %#v", call.Arguments, call.Evidence, wantEvidence)
		}
	}
}

func TestExecutorParallelBoundsTraceAtCallLimit(t *testing.T) {
	var executions atomic.Int32
	reg := NewRegistry([]ToolEntry{{
		Name: "bounded_read",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			executions.Add(1)
			return textResult(`{"ok":true}`), nil
		},
	}})
	exec := NewExecutor(reg, Limits{MaxCalls: 2})

	res, err := exec.Run(context.Background(), `
		const specs = Array.from({length: 1000}, () => ({tool: "bounded_read", args: {}}));
		return last9.parallel(specs);
	`)
	if err == nil || !strings.Contains(err.Error(), "exceeded maximum of 2 tool calls") {
		t.Fatalf("expected max-calls error, got: %v", err)
	}
	if got := executions.Load(); got != 2 {
		t.Fatalf("executions = %d, want 2", got)
	}
	if len(res.Calls) != 2 {
		t.Fatalf("Calls = %d, want 2", len(res.Calls))
	}
}

func TestExecutorSequentialBoundsTraceAtCallLimit(t *testing.T) {
	var executions atomic.Int32
	reg := NewRegistry([]ToolEntry{{
		Name: "bounded_read",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			executions.Add(1)
			return textResult(`{"ok":true}`), nil
		},
	}})
	exec := NewExecutor(reg, Limits{MaxCalls: 2})

	res, err := exec.Run(context.Background(), `
		for (let i = 0; i < 1000; i++) {
			try { last9.bounded_read({}); } catch (_) {}
		}
	`)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if got := executions.Load(); got != 2 {
		t.Fatalf("executions = %d, want 2", got)
	}
	if len(res.Calls) > 3 {
		t.Fatalf("Calls = %d, want at most 3", len(res.Calls))
	}
}

func TestExecutorSecurityAndLimits(t *testing.T) {
	reg := testRegistry(t)

	t.Run("sandbox has no host globals", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{})
		res, err := exec.Run(context.Background(), `
			return {
				req: typeof require,
				proc: typeof process,
				fetch: typeof fetch,
				fs: typeof fs,
			};
		`)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if !strings.Contains(res.Output, `"req":"undefined"`) || !strings.Contains(res.Output, `"proc":"undefined"`) {
			t.Fatalf("unexpected globals: %s", res.Output)
		}
	})

	t.Run("constructor cannot reach host objects or environment", func(t *testing.T) {
		const canary = "code-mode-env-canary"
		t.Setenv("LAST9_CODE_MODE_TEST_CANARY", canary)
		exec := NewExecutor(reg, Limits{})
		attacks := []string{
			`return this.constructor.constructor("return process")().env.LAST9_CODE_MODE_TEST_CANARY;`,
			`return ({}).constructor.constructor("return process")().env.LAST9_CODE_MODE_TEST_CANARY;`,
		}
		for _, attack := range attacks {
			res, err := exec.Run(context.Background(), attack)
			if err == nil {
				t.Fatalf("constructor escape succeeded with output %q", res.Output)
			}
			if strings.Contains(err.Error(), canary) || (res != nil && strings.Contains(res.Output, canary)) {
				t.Fatalf("constructor escape exposed environment canary: result=%+v err=%v", res, err)
			}
		}
		if os.Getenv("LAST9_CODE_MODE_TEST_CANARY") != canary {
			t.Fatal("test process environment canary was not set")
		}
	})

	t.Run("blocks unknown or write tools", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{})
		attacks := []string{
			`return last9.call("create_dashboard", {});`,
			`return last9.parallel([{tool: "create_dashboard", args: {}}]);`,
		}
		for _, attack := range attacks {
			_, err := exec.Run(context.Background(), attack)
			if err == nil || !strings.Contains(err.Error(), "not available in code mode") {
				t.Fatalf("write-tool attack %q: expected not-available error, got: %v", attack, err)
			}
		}
	})

	t.Run("enforces max calls", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{MaxCalls: 2})
		_, err := exec.Run(context.Background(), `
			last9.get_service_summary({});
			last9.get_service_summary({});
			last9.get_service_summary({});
		`)
		if err == nil || !strings.Contains(err.Error(), "exceeded maximum of 2 tool calls") {
			t.Fatalf("expected max-calls error, got: %v", err)
		}
	})

	t.Run("enforces max raw bytes", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{MaxRawBytes: 50})
		_, err := exec.Run(context.Background(), `return last9.get_logs({ query: "x" });`)
		if err == nil || !strings.Contains(err.Error(), "exceeded maximum cumulative tool payload") {
			t.Fatalf("expected max-raw-bytes error, got: %v", err)
		}
	})

	t.Run("enforces concurrency and call cap under parallel", func(t *testing.T) {
		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		var completed atomic.Int32
		parallelReg := NewRegistry([]ToolEntry{{
			Name: "bounded_read",
			Call: func(ctx context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
				current := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					seen := maxInFlight.Load()
					if current <= seen || maxInFlight.CompareAndSwap(seen, current) {
						break
					}
				}
				select {
				case <-time.After(20 * time.Millisecond):
					completed.Add(1)
					return textResult(`{"ok":true}`), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}})
		exec := NewExecutor(parallelReg, Limits{MaxCalls: 20, MaxConcurrency: 5})
		_, err := exec.Run(context.Background(), `
			return last9.parallel(Array.from({length: 21}, () => ({tool: "bounded_read", args: {}})));
		`)
		if err == nil || !strings.Contains(err.Error(), "exceeded maximum of 20 tool calls") {
			t.Fatalf("parallel call-cap error = %v", err)
		}
		if got := maxInFlight.Load(); got != 5 {
			t.Fatalf("maximum parallel calls = %d, want 5", got)
		}
		if got := completed.Load(); got != 20 {
			t.Fatalf("completed parallel calls = %d, want 20", got)
		}
	})

	t.Run("enforces byte cap under parallel", func(t *testing.T) {
		payloadReg := NewRegistry([]ToolEntry{{
			Name: "payload_read",
			Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				return textResult(strings.Repeat("x", 32)), nil
			},
		}})
		exec := NewExecutor(payloadReg, Limits{MaxRawBytes: 63})
		_, err := exec.Run(context.Background(), `return last9.parallel([
			{tool: "payload_read", args: {}},
			{tool: "payload_read", args: {}},
		]);`)
		if err == nil || !strings.Contains(err.Error(), "exceeded maximum cumulative tool payload") {
			t.Fatalf("parallel byte-cap error = %v", err)
		}
	})

	t.Run("truncates oversized output", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{MaxOutputBytes: 40})
		res, err := exec.Run(context.Background(), `return "a".repeat(200);`)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if !res.Truncated || !strings.Contains(res.Output, "output truncated at 128 bytes") {
			t.Fatalf("expected truncated output, got: %+v", res)
		}
	})

	t.Run("interrupts infinite loop at timeout", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{Timeout: 80 * time.Millisecond})
		_, err := exec.Run(context.Background(), `while (true) {}`)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("expected timeout error, got: %v", err)
		}
	})

	t.Run("interrupts pathological regexp and cleans up worker", func(t *testing.T) {
		timeoutExec := NewExecutor(reg, Limits{Timeout: 80 * time.Millisecond})
		_, err := timeoutExec.Run(context.Background(), `return /^(a+)+$/.test("a".repeat(30) + "!");`)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("pathological regexp error = %v, want timeout", err)
		}
		recoveryExec := NewExecutor(reg, Limits{Timeout: 5 * time.Second})
		res, err := recoveryExec.Run(context.Background(), `return "worker recovered";`)
		if err != nil || res.Output != "worker recovered" {
			t.Fatalf("run after regexp timeout: result=%+v err=%v", res, err)
		}
	})

	t.Run("parallel failure waits for siblings and discards their results", func(t *testing.T) {
		var completed atomic.Int32
		var started sync.WaitGroup
		started.Add(2)
		parallelReg := NewRegistry([]ToolEntry{
			{Name: "failed_read", Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				return errResult("expected failure"), nil
			}},
			{Name: "sibling_read", Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				started.Done()
				time.Sleep(40 * time.Millisecond)
				completed.Add(1)
				return textResult(`{"ok":true}`), nil
			}},
		})
		exec := NewExecutor(parallelReg, Limits{MaxConcurrency: 3})
		start := time.Now()
		res, err := exec.Run(context.Background(), `return last9.parallel([
			{tool: "failed_read", args: {}},
			{tool: "sibling_read", args: {}},
			{tool: "sibling_read", args: {}},
		]);`)
		started.Wait()
		if err == nil || !strings.Contains(err.Error(), "expected failure") {
			t.Fatalf("parallel failure error = %v", err)
		}
		if time.Since(start) < 40*time.Millisecond || completed.Load() != 2 {
			t.Fatalf("parallel failure canceled siblings: elapsed=%s completed=%d", time.Since(start), completed.Load())
		}
		if res == nil || res.Output != "" || len(res.Calls) != 3 {
			t.Fatalf("parallel failure result = %+v, want empty output and all three call records", res)
		}
	})

	t.Run("tool error can be caught in try/catch", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{})
		res, err := exec.Run(context.Background(), `
			try {
				last9.failing_tool({});
				return "unexpected";
			} catch (e) {
				return "caught:" + e.message;
			}
		`)
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if !strings.Contains(res.Output, "caught:") || !strings.Contains(res.Output, "bad query syntax") {
			t.Fatalf("output = %q, want caught error", res.Output)
		}
		if !strings.Contains(res.Output, "Expected signature: last9.failing_tool()") {
			t.Fatalf("output = %q, want Expected signature hint", res.Output)
		}
	})

	t.Run("unknown tool suggests matching signatures", func(t *testing.T) {
		exec := NewExecutor(reg, Limits{})
		_, err := exec.Run(context.Background(), `return last9.call("logs", {});`)
		if err == nil || !strings.Contains(err.Error(), "Did you mean:") || !strings.Contains(err.Error(), "last9.get_logs(") {
			t.Fatalf("expected Did you mean hint with get_logs signature, got: %v", err)
		}
	})
}

func TestExecutorWorkerMemoryLimit(t *testing.T) {
	exec := NewExecutor(NewRegistry(nil), Limits{Timeout: 5 * time.Second, MaxMemoryBytes: 16 << 20})
	result, err := exec.Run(context.Background(), `return new Array(1000).fill("x").length;`)
	if err != nil {
		t.Fatalf("small allocation: %v", err)
	}
	if result.Output != "1000" {
		t.Fatalf("small allocation output = %q, want 1000", result.Output)
	}

	_, err = exec.Run(context.Background(), `return new Array(500_000_000).fill("x").length;`)
	// Race builds report address-space exhaustion as collisions, without the
	// heap figure the budget check reads.
	if err == nil || !strings.Contains(err.Error(), "script exceeded its 16 MiB memory budget") && !strings.Contains(err.Error(), "too many address space collisions for -race mode") {
		t.Fatalf("large allocation error = %v, want exceeded memory budget", err)
	}

	result, err = exec.Run(context.Background(), `return "still running";`)
	if err != nil || result.Output != "still running" {
		t.Fatalf("server after rejected allocation: result=%+v err=%v", result, err)
	}
}
