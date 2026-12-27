package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCredentialAlternationMatchesFastScanner(t *testing.T) {
	const want = `token|api[_.-]?key|secret|password|authorization`
	if utils.CredentialKeyAlternation != want {
		t.Fatalf("utils.CredentialKeyAlternation = %q, update mayContainCredentialText and this pin", utils.CredentialKeyAlternation)
	}
}

func TestRedactAndBoundEvidenceMatchesLegacyPath(t *testing.T) {
	const maxBytes = DefaultMaxEvidenceBytes
	cases := []struct {
		name  string
		value any
	}{
		{
			name:  "nil value",
			value: nil,
		},
		{
			name:  "unmarshalable value",
			value: map[string]any{"bad": func() {}},
		},
		{
			name: "small nested secrets",
			value: map[string]any{
				"api_key": "secret-1",
				"nested": map[string]any{
					"x-api-key":  "secret-2",
					"Set-Cookie": "session=secret-3",
					"msg":        `password=\"secret one two\"`,
				},
				"items": []any{"Bearer abcdefghijkl", "Basic dXNlcjpwYXNzMTIzNA==", "kept"},
			},
		},
		{
			name: "huge secret shrinks under limit",
			value: map[string]any{
				"api_key": strings.Repeat("s", maxBytes+2000),
				"ok":      true,
			},
		},
		{
			name:  "unicode escaped secret key shrinks under limit",
			value: json.RawMessage(`{"\u0061pi_key":"` + strings.Repeat("x", maxBytes+1000) + `","ok":true}`),
		},
		{
			name:  "escaped slash and unicode value",
			value: json.RawMessage(`{"msg":"https:\/\/example.com\/path \u0070assword=leak-val"}`),
		},
		{
			name: "escaped secret inside long string stays exact",
			value: map[string]any{
				"msg": `authorization: "Bearer ` + strings.Repeat("t", maxBytes+1000) + `"`,
			},
		},
		{
			name: "non-ascii kelvin sign fold in string",
			value: map[string]any{
				"msg": strings.Repeat("a", maxBytes+100) + ` api_Key=secret`,
			},
		},
		{
			name: "many secret keys stay under limit",
			value: func() map[string]any {
				m := make(map[string]any, 20)
				for i := range 20 {
					m[fmt.Sprintf("api_key_%02d", i)] = strings.Repeat("z", 400)
				}
				return m
			}(),
		},
		{
			name:  "mixed 1MiB logs with nested secrets",
			value: benchLogPayload1MiB(),
		},
		{
			name: "string right at boundary with credential expansion",
			value: map[string]any{
				"body":  strings.Repeat("a", maxBytes-15),
				"token": "x",
			},
		},
		{
			name:  "top-level large plain string",
			value: strings.Repeat("x", maxBytes+500),
		},
		{
			name: "typed struct with secret field",
			value: typedWorkerEvidence{
				Body:     strings.Repeat("b", maxBytes+100),
				Password: "typed-secret-value",
			},
		},
		{
			name: "typed struct whose secret shrinks under limit",
			value: typedWorkerEvidence{
				Body:     "ok",
				Password: strings.Repeat("p", maxBytes+1000),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantVal, wantTrunc := boundEvidence(redactValue(tc.value), maxBytes)
			gotVal, gotTrunc := redactAndBoundEvidence(tc.value, maxBytes)
			if gotTrunc != wantTrunc || !reflect.DeepEqual(gotVal, wantVal) {
				t.Fatalf("got (%#v, %v), want (%#v, %v)", gotVal, gotTrunc, wantVal, wantTrunc)
			}
		})
	}
}

func TestRedactAndBoundMapMatchesLegacyPath(t *testing.T) {
	const maxBytes = DefaultMaxArgumentsBytes
	cases := []struct {
		name  string
		value map[string]any
	}{
		{name: "nil map", value: nil},
		{name: "unmarshalable", value: map[string]any{"fn": func() {}}},
		{name: "oversized secret shrinks under limit", value: map[string]any{"password": strings.Repeat("s", maxBytes+1000), "env": "prod"}},
		{name: "oversized non-secret truncates", value: map[string]any{"query": strings.Repeat("q", maxBytes+1000), "token": "secret"}},
		{name: "small secret expands past limit", value: map[string]any{"query": strings.Repeat("q", maxBytes-16), "token": "a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := boundArguments(redactMap(tc.value))
			got := redactAndBoundMap(tc.value, maxBytes)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %#v, want %#v", got, want)
			}
		})
	}
}

func TestRedactAndBoundOversized10MiBPayload(t *testing.T) {
	payload := map[string]any{
		"rows": []any{
			map[string]any{"api_key": "must-not-leak", "body": strings.Repeat("log line ", 1<<20)},
			map[string]any{"nested": map[string]any{"authorization": "Bearer must-not-leak-2"}},
		},
	}
	got, truncated := redactAndBoundEvidence(payload, DefaultMaxEvidenceBytes)
	if !truncated {
		t.Fatal("expected 10 MiB payload to be truncated")
	}
	want := fmt.Sprintf("[evidence truncated at %d bytes]", DefaultMaxEvidenceBytes)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestParallelFailureCancelsContextAwareSiblings(t *testing.T) {
	// Latency is measured from the failure to each sibling's cancellation, not
	// over the whole run: a -race worker sleeps ~1s at exit before Run returns.
	var failedAt atomic.Int64
	cancelLatencies := make(chan time.Duration, 2)
	reg := NewRegistry([]ToolEntry{
		{
			Name: "fail_now",
			Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
				time.Sleep(10 * time.Millisecond)
				failedAt.Store(time.Now().UnixNano())
				return errResult("boom"), nil
			},
		},
		{
			Name: "wait_ctx",
			Call: func(ctx context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
				select {
				case <-ctx.Done():
					if errors.Is(ctx.Err(), context.Canceled) {
						cancelLatencies <- time.Since(time.Unix(0, failedAt.Load()))
					}
					return nil, ctx.Err()
				case <-time.After(5 * time.Second):
					return textResult(`{"late":true}`), nil
				}
			},
		},
	})
	exec := NewExecutor(reg, Limits{MaxConcurrency: 3})
	_, err := exec.Run(context.Background(), `return last9.parallel([
		{tool: "fail_now", args: {}},
		{tool: "wait_ctx", args: {}},
		{tool: "wait_ctx", args: {}},
	]);`)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("parallel error = %v, want boom", err)
	}
	if got := len(cancelLatencies); got != 2 {
		t.Fatalf("canceled siblings = %d, want 2", got)
	}
	for range 2 {
		if latency := <-cancelLatencies; latency > time.Second {
			t.Fatalf("sibling canceled %s after the failure, want well under the 5s it would otherwise wait", latency)
		}
	}
}

func TestPrepareRunsExactlyOncePerInnerCall(t *testing.T) {
	var prepareCalls atomic.Int32
	var callPreparedRuns atomic.Int32
	var legacyCallRuns atomic.Int32
	entry := ToolEntry{
		Name: "get_once",
		PrepareCall: func(args map[string]any) (PreparedArgs, error) {
			prepareCalls.Add(1)
			raw, err := json.Marshal(args)
			return PreparedArgs{Args: map[string]any{"prepared": true}, Raw: raw}, err
		},
		CallPrepared: func(_ context.Context, prepared PreparedArgs) (*mcp.CallToolResult, error) {
			callPreparedRuns.Add(1)
			if prepared.Args["prepared"] != true || len(prepared.Raw) == 0 {
				t.Errorf("unexpected prepared args: %+v", prepared)
			}
			return textResult(`{"ok":true}`), nil
		},
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			legacyCallRuns.Add(1)
			return textResult(`{"ok":true}`), nil
		},
	}
	reg := NewRegistry([]ToolEntry{entry})
	exec := NewExecutor(reg, Limits{})

	relay := &parentRelay{executor: exec}
	resp := relay.call(context.Background(), workerMessage{Type: "call", ID: 1, Tool: "get_once", Args: map[string]any{"n": 1}}, true)
	if resp.Error != "" {
		t.Fatalf("relay.call error = %q", resp.Error)
	}
	if prepareCalls.Load() != 1 || callPreparedRuns.Load() != 1 || legacyCallRuns.Load() != 0 {
		t.Fatalf("after relay.call: prepare=%d callPrepared=%d legacyCall=%d, want 1/1/0",
			prepareCalls.Load(), callPreparedRuns.Load(), legacyCallRuns.Load())
	}

	if _, err := exec.runInProcess(context.Background(), `return last9.get_once({n: 2});`); err != nil {
		t.Fatalf("runInProcess: %v", err)
	}
	if prepareCalls.Load() != 2 || callPreparedRuns.Load() != 2 || legacyCallRuns.Load() != 0 {
		t.Fatalf("after runInProcess: prepare=%d callPrepared=%d legacyCall=%d, want 2/2/0",
			prepareCalls.Load(), callPreparedRuns.Load(), legacyCallRuns.Load())
	}
}

// The Linux worker's entries have only Call, which relays to the parent and
// rewrites args in place with the validated arguments; evidence must record those.
func TestCallOnlyEntryRecordsArgumentsRewrittenByCall(t *testing.T) {
	entry := ToolEntry{
		Name: "get_example",
		Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
			clear(args)
			args["count"] = 42
			return textResult(`{"ok":true}`), nil
		},
	}
	exec := NewExecutor(NewRegistry([]ToolEntry{entry}), Limits{})
	result, err := exec.runInProcess(context.Background(), `return last9.get_example({count: "42"});`)
	if err != nil {
		t.Fatalf("runInProcess: %v", err)
	}
	if len(result.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(result.Calls))
	}
	// Redaction may round-trip through JSON, so 42 can come back as float64.
	if got := result.Calls[0].Arguments["count"]; got != 42 && got != float64(42) {
		t.Fatalf("recorded count = %#v, want the number 42", got)
	}
}

func TestRegistryPrecomputedViewsAreImmutable(t *testing.T) {
	reg := benchRegistry(3)
	names := reg.Names()
	sigs := reg.Signatures()
	first := names[0]
	wantSig := sigs[first]
	names[0] = "mutated"
	sigs[first] = "mutated"
	if reg.Names()[0] != first {
		t.Fatalf("mutating Names() leaked into registry: %v", reg.Names())
	}
	if reg.Signatures()[first] != wantSig {
		t.Fatalf("mutating Signatures() leaked into registry: %v", reg.Signatures())
	}
	if got := reg.Search("OBSERVABILITY", 10, SearchDetailSignatures); len(got) != 3 {
		t.Fatalf("case-insensitive search returned %d matches, want 3", len(got))
	}
}

func TestBoundExecuteCodeEvidenceExactSizes(t *testing.T) {
	cases := []struct {
		name     string
		evidence ExecuteCodeEvidence
		maxBytes int
	}{
		{name: "fits unchanged", evidence: ExecuteCodeEvidence{Version: "last9.execute_code/v1", Output: "ok", Calls: []CallRecord{{Sequence: 1, Tool: "t"}}}, maxBytes: 1024},
		{name: "trims evidence and args", evidence: benchLargeEvidence(), maxBytes: DefaultMaxOutputBytes},
		{name: "trims output and drops calls", evidence: benchLargeEvidence(), maxBytes: 1024},
		{name: "utf8 output truncation", evidence: ExecuteCodeEvidence{Version: "last9.execute_code/v1", Output: strings.Repeat("🙂", 400), Calls: []CallRecord{{Sequence: 1, Tool: "get_logs", Arguments: map[string]any{"q": "x"}}}}, maxBytes: 512},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStruct, gotJSON, err := boundExecuteCodeEvidence(tc.evidence, tc.maxBytes)
			if err != nil {
				t.Fatalf("boundExecuteCodeEvidence: %v", err)
			}
			if len(gotJSON) > tc.maxBytes {
				t.Fatalf("encoded length = %d, want <= %d", len(gotJSON), tc.maxBytes)
			}
			roundTrip, err := json.Marshal(gotStruct)
			if err != nil {
				t.Fatal(err)
			}
			if string(roundTrip) != string(gotJSON) {
				t.Fatalf("returned bytes differ from marshaled struct")
			}
		})
	}
}

func TestWithoutSuccessfulCallEvidenceReportsUnchanged(t *testing.T) {
	unchanged := ExecuteCodeEvidence{
		Version: "last9.execute_code/v1",
		Output:  "err",
		Calls:   []CallRecord{{Sequence: 1, Tool: "get_fail", Executed: true, IsError: true, Evidence: "boom"}},
	}
	if _, stripped := withoutSuccessfulCallEvidence(unchanged); stripped {
		t.Fatal("expected stripped=false for failed call without links")
	}
	changed := ExecuteCodeEvidence{
		Version: "last9.execute_code/v1",
		Output:  "ok",
		Calls:   []CallRecord{{Sequence: 1, Tool: "get_ok", Executed: true, Evidence: map[string]any{"a": 1}}},
	}
	out, stripped := withoutSuccessfulCallEvidence(changed)
	if !stripped || out.Calls[0].Evidence != nil {
		t.Fatalf("expected stripped=true and nil evidence, got stripped=%v calls=%+v", stripped, out.Calls)
	}
}
