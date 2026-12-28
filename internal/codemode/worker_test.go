package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestParentRelayEnforcesCallLimit(t *testing.T) {
	responses := runFakeWorker(t, fakeWorkerFixture{"calls", Limits{MaxCalls: 2}, textResult("ok")})
	if got := responses[2].Error; !strings.Contains(got, "maximum of 2 tool calls") {
		t.Fatalf("third response error = %q, want parent call-limit error", got)
	}
	if responses[2].Executed {
		t.Fatal("call rejected by the parent limit reported executed")
	}
}

func TestParentRelayEnforcesCumulativeByteLimit(t *testing.T) {
	responses := runFakeWorker(t, fakeWorkerFixture{"bytes", Limits{MaxRawBytes: 5}, textResult("abc")})
	if got := responses[1].Error; !strings.Contains(got, "maximum cumulative tool payload (5 bytes)") {
		t.Fatalf("second response error = %q, want parent byte-limit error", got)
	}
}

func TestParentRelayRejectsOversizedSingleResult(t *testing.T) {
	responses := runFakeWorker(t, fakeWorkerFixture{"single", Limits{MaxRawBytes: 5}, textResult("abcdef")})
	if got := responses[0].Error; !strings.Contains(got, "result too large") || !strings.Contains(got, "narrow the query or time range") {
		t.Fatalf("response error = %q, want explicit oversized-result guidance", got)
	}
	if !responses[0].Executed {
		t.Fatal("oversized result reported not executed, though the tool ran")
	}
}

func TestParentRelayEmitsPrivateInnerCallSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})

	ctx, outer := provider.Tracer("test").Start(context.Background(), "execute_code")
	secret := "customer-secret"
	responses := runFakeWorkerContext(t, ctx, fakeWorkerFixture{"single", Limits{}, textResult(secret)})
	outer.End()
	if responses[0].Error != "" {
		t.Fatalf("response error = %q", responses[0].Error)
	}

	var inner *tracetest.SpanStub
	for _, span := range exporter.GetSpans() {
		if span.Name == "code_mode inner tool call" {
			copy := span
			inner = &copy
		}
	}
	if inner == nil {
		t.Fatal("inner tool call span was not emitted")
	}
	if inner.Parent.SpanID() != outer.SpanContext().SpanID() {
		t.Fatalf("inner parent = %s, want execute_code span %s", inner.Parent.SpanID(), outer.SpanContext().SpanID())
	}
	attrs := map[string]attribute.Value{}
	for _, attr := range inner.Attributes {
		attrs[string(attr.Key)] = attr.Value
	}
	if attrs["last9.code_mode.tool"].AsString() != "fake_read" || attrs["last9.code_mode.is_error"].AsBool() {
		t.Fatalf("inner attributes = %#v", attrs)
	}
	if attrs["last9.code_mode.result_bytes"].AsInt64() != int64(len(secret)) {
		t.Fatalf("result bytes = %d, want %d", attrs["last9.code_mode.result_bytes"].AsInt64(), len(secret))
	}
	if _, ok := attrs["last9.code_mode.duration_ms"]; !ok {
		t.Fatalf("inner attributes = %#v, want duration", attrs)
	}
	for key, value := range attrs {
		if strings.Contains(key, "arg") || strings.Contains(key, "result") && key != "last9.code_mode.result_bytes" || strings.Contains(value.Emit(), secret) {
			t.Errorf("span exposed call data: %s=%s", key, value.Emit())
		}
	}
}

type fakeWorkerFixture struct {
	scenario string
	limits   Limits
	result   *mcp.CallToolResult
}

func runFakeWorker(t *testing.T, fixture fakeWorkerFixture) []workerMessage {
	return runFakeWorkerContext(t, context.Background(), fixture)
}

func runFakeWorkerContext(t *testing.T, ctx context.Context, fixture fakeWorkerFixture) []workerMessage {
	t.Helper()
	originalCommand := workerCommand
	workerCommand = func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFakeCodeModeWorker$", "--", fixture.scenario)
		cmd.Env = append(os.Environ(), "LAST9_FAKE_CODE_MODE_WORKER=1")
		return cmd
	}
	t.Cleanup(func() { workerCommand = originalCommand })

	var responses []workerMessage
	reg := NewRegistry([]ToolEntry{{Name: "fake_read", Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
		return fixture.result, nil
	}}})
	_, err := NewExecutor(reg, fixture.limits).Run(ctx, "return null")
	if err == nil {
		t.Fatal("fake worker run unexpectedly succeeded")
	}
	if decodeErr := json.Unmarshal([]byte(strings.TrimPrefix(err.Error(), "fake responses: ")), &responses); decodeErr != nil {
		t.Fatalf("decode fake responses from %q: %v", err, decodeErr)
	}
	return responses
}

func TestFakeCodeModeWorker(t *testing.T) {
	if os.Getenv("LAST9_FAKE_CODE_MODE_WORKER") != "1" {
		return
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	var init workerMessage
	if err := dec.Decode(&init); err != nil {
		os.Exit(2)
	}
	count := 1
	if os.Args[len(os.Args)-1] == "calls" {
		count = 3
	} else if os.Args[len(os.Args)-1] == "bytes" {
		count = 2
	}
	responses := make([]workerMessage, 0, count)
	for i := range count {
		if err := enc.Encode(workerMessage{Type: "call", ID: int64(i + 1), Tool: "fake_read", Args: map[string]any{"secret": "not-on-span"}}); err != nil {
			os.Exit(2)
		}
		var response workerMessage
		if err := dec.Decode(&response); err != nil {
			os.Exit(2)
		}
		responses = append(responses, response)
	}
	b, _ := json.Marshal(responses)
	_ = enc.Encode(workerMessage{Type: "done", Error: "fake responses: " + string(b)})
}

type typedWorkerEvidence struct {
	Body     string `json:"body"`
	Password string `json:"password"`
}

func TestExecutorReturnsCompletedCallsWhenWorkerExits(t *testing.T) {
	if os.Args[len(os.Args)-1] == "worker-exit-after-call" {
		workerExitAfterCall()
	}

	originalCommand := workerCommand
	workerCommand = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExecutorReturnsCompletedCallsWhenWorkerExits$", "--", "worker-exit-after-call")
	}
	defer func() { workerCommand = originalCommand }()

	executor := NewExecutor(NewRegistry([]ToolEntry{{
		Name: "get_ok",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: []typedWorkerEvidence{{
				Body: strings.Repeat("x", 600), Password: "typed-leak-456",
			}}}, nil
		},
	}}), Limits{})
	result, err := executor.Run(context.Background(), `return last9.get_ok({});`)
	if err == nil || !strings.Contains(err.Error(), "exited unexpectedly") {
		t.Fatalf("worker exit error = %v, want exited unexpectedly", err)
	}
	if result == nil || len(result.Calls) != 1 || result.Calls[0].Tool != "get_ok" || result.Calls[0].IsError {
		t.Fatalf("worker exit calls = %+v, want one successful get_ok call", result)
	}
	encoded, err := json.Marshal(result.Calls)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "typed-leak-456") {
		t.Fatalf("worker exit calls leaked typed credential: %s", encoded)
	}
}

func TestExecutorReapsWorkerItKills(t *testing.T) {
	if os.Args[len(os.Args)-1] == "worker-unknown-message" {
		workerSendsUnknownMessage()
	}

	tests := []struct {
		name    string
		args    []string
		code    string
		wantErr string
	}{
		// The worker exits without reading, so a script larger than the pipe
		// buffer makes the parent's send fail.
		{"send fails", []string{"-test.run=^$"}, "return " + strings.Repeat(" ", 1<<20) + "null;", "send script to worker"},
		{"unknown message", []string{"-test.run=^TestExecutorReapsWorkerItKills$", "--", "worker-unknown-message"}, "return null;", "unknown message"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cmd *exec.Cmd
			originalCommand := workerCommand
			workerCommand = func(ctx context.Context) *exec.Cmd {
				cmd = exec.CommandContext(ctx, os.Args[0], tt.args...)
				return cmd
			}
			defer func() { workerCommand = originalCommand }()

			_, err := NewExecutor(NewRegistry(nil), Limits{Timeout: 10 * time.Second}).Run(context.Background(), tt.code)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("run error = %v, want %q", err, tt.wantErr)
			}
			if cmd.ProcessState == nil {
				t.Fatal("killed worker was not waited for, leaving a zombie")
			}
		})
	}
}

func workerSendsUnknownMessage() {
	dec := json.NewDecoder(os.Stdin)
	var msg workerMessage
	if dec.Decode(&msg) != nil {
		os.Exit(2)
	}
	if json.NewEncoder(os.Stdout).Encode(workerMessage{Type: "bogus"}) != nil {
		os.Exit(2)
	}
	// Block until the parent kills this worker.
	_ = dec.Decode(&msg)
	os.Exit(0)
}

func TestExecutorTimeoutRedactsTypedCompletedCallEvidence(t *testing.T) {
	registry := NewRegistry([]ToolEntry{{
		Name: "get_ok",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: typedWorkerEvidence{
				Body: strings.Repeat("x", 600), Password: "typed-timeout-leak-789",
			}}, nil
		},
	}})
	executor := NewExecutor(registry, Limits{Timeout: 500 * time.Millisecond})

	result, err := executor.Run(context.Background(), `last9.get_ok({}); while (true) {}`)
	if !errors.Is(err, errExecutionTimeout) {
		t.Fatalf("run error = %v, want execution timeout", err)
	}
	encoded, marshalErr := json.Marshal(result.Calls)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(string(encoded), "typed-timeout-leak-789") {
		t.Fatalf("timeout calls leaked typed credential: %s", encoded)
	}
}

func workerExitAfterCall() {
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	var msg workerMessage
	if dec.Decode(&msg) != nil {
		os.Exit(2)
	}
	if enc.Encode(workerMessage{Type: "call", ID: 1, Tool: "get_ok", Args: map[string]any{}}) != nil {
		os.Exit(2)
	}
	if dec.Decode(&msg) != nil || msg.Type != "response" || msg.Error != "" {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestWorkerAdmissionBoundsAndReleasesSlots(t *testing.T) {
	admission := newWorkerAdmission(2)
	if err := admission.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := admission.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	waitCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := admission.acquire(waitCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("limit-plus-one acquire = %v, want context canceled", err)
	}

	admission.release()
	if err := admission.acquire(context.Background()); err != nil {
		t.Fatalf("acquire after worker exit: %v", err)
	}
	admission.release()
	admission.release()
}

func TestExecutorWorkerAdmissionAcrossRuns(t *testing.T) {
	originalAdmission := codeModeWorkers
	originalCommand := workerCommand
	codeModeWorkers = newWorkerAdmission(2)
	defer func() {
		codeModeWorkers = originalAdmission
		workerCommand = originalCommand
	}()

	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	registry := NewRegistry([]ToolEntry{{
		Name: "blocking_read",
		Call: func(ctx context.Context, _ map[string]any) (*mcp.CallToolResult, error) {
			entered <- struct{}{}
			select {
			case <-release:
				return textResult(`{"ok":true}`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}})
	executor := NewExecutor(registry, Limits{Timeout: 5 * time.Second})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := executor.Run(context.Background(), `return last9.blocking_read({});`)
			results <- err
		}()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("worker did not reach blocking tool")
		}
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := executor.Run(waitCtx, `return null;`); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("limit-plus-one run = %v, want deadline exceeded", err)
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("admitted run: %v", err)
		}
	}

	workerCommand = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
	}
	if _, err := executor.Run(context.Background(), `return null;`); err == nil || !strings.Contains(err.Error(), "exited unexpectedly") {
		t.Fatalf("crashed worker error = %v", err)
	}
	workerCommand = originalCommand
	if _, err := executor.Run(context.Background(), `return null;`); err != nil {
		t.Fatalf("run after worker crash: %v", err)
	}
}

func TestExecutorIncludesWorkerStderrOnUnexpectedExit(t *testing.T) {
	originalCommand := workerCommand
	workerCommand = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerStderrHelper$", "--", "worker-stderr-helper")
	}
	defer func() { workerCommand = originalCommand }()

	executor := NewExecutor(NewRegistry(nil), Limits{Timeout: time.Second})
	_, err := executor.Run(context.Background(), `return null;`)
	if err == nil || !strings.Contains(err.Error(), "worker stderr sentinel") {
		t.Fatalf("worker error = %v, want stderr", err)
	}
}

func TestExecutorCapsWorkerStderrOnUnexpectedExit(t *testing.T) {
	originalCommand := workerCommand
	workerCommand = func(ctx context.Context) *exec.Cmd {
		return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerStderrHelper$", "--", "worker-stderr-over-limit")
	}
	defer func() { workerCommand = originalCommand }()

	executor := NewExecutor(NewRegistry(nil), Limits{Timeout: time.Second})
	_, err := executor.Run(context.Background(), `return null;`)
	if err == nil {
		t.Fatal("worker error = nil, want unexpected exit")
	}
	_, quotedStderr, ok := strings.Cut(err.Error(), "; stderr: ")
	if !ok {
		t.Fatalf("worker error = %v, want stderr", err)
	}
	stderr, unquoteErr := strconv.Unquote(quotedStderr)
	if unquoteErr != nil {
		t.Fatalf("unquote stderr: %v", unquoteErr)
	}
	if len(stderr) > maxWorkerStderrBytes {
		t.Fatalf("stderr length = %d, want at most %d", len(stderr), maxWorkerStderrBytes)
	}
	if !strings.HasSuffix(stderr, "\n... [truncated]") {
		t.Fatalf("stderr suffix = %q, want truncation marker", stderr[len(stderr)-64:])
	}
}

func TestCappedBufferBoundsWorkerStderr(t *testing.T) {
	for _, size := range []int{maxWorkerStderrBytes - 1, maxWorkerStderrBytes, maxWorkerStderrBytes + 1} {
		t.Run(fmt.Sprintf("size_%d", size), func(t *testing.T) {
			buffer := &cappedBuffer{remaining: maxWorkerStderrBytes}
			input := strings.Repeat("x", size)
			written, err := buffer.Write([]byte(input))
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			if written != size {
				t.Fatalf("written = %d, want %d", written, size)
			}
			want := min(size, maxWorkerStderrBytes)
			if buffer.Len() != want {
				t.Fatalf("buffer length = %d, want %d", buffer.Len(), want)
			}
		})
	}
}

// The model shrinks a script it is told used too much memory, so the error
// must say whether the script's heap actually crossed its budget (#895).
func TestUnexpectedWorkerExitSaysWhetherScriptExceededMemoryBudget(t *testing.T) {
	const budget = 64 << 20
	oom := func(request, inUse int64) string {
		return fmt.Sprintf("runtime: out of memory: cannot allocate %d-byte block (%d in use)\nfatal error: out of memory\n", request, inUse)
	}
	tests := []struct {
		name   string
		stderr string
		want   string
		reject string
	}{
		{"far inside budget", oom(4<<20, 7766016), "inside its 64 MiB memory budget", "exceeded"},
		{"half the budget", oom(4<<20, budget/2-(4<<20)), "inside its 64 MiB memory budget", "exceeded"},
		{"one byte past half the budget", oom(4<<20, budget/2-(4<<20)+1), "script neared its 64 MiB memory budget", "unchanged"},
		{"near budget", oom(4<<20, 58359808), "script neared its 64 MiB memory budget", "unchanged"},
		{"exactly at budget", oom(4<<20, budget-(4<<20)), "script neared its 64 MiB memory budget", "unchanged"},
		{"one byte over budget", oom(4<<20, budget-(4<<20)+1), "script exceeded its 64 MiB memory budget", "inside"},
		{"huge allocation", oom(8_000_000_000, 2301952), "script exceeded its 64 MiB memory budget", "inside"},
		{"thread start failed", "runtime/cgo: pthread_create failed: Resource temporarily unavailable\n", "script worker ran out of address space starting a thread", "unchanged"},
		{"not a memory failure", "panic: boom\n", "script worker exited unexpectedly", "memory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := unexpectedWorkerExit(errors.New("exit status 2"), tt.stderr, budget)
			message, _, _ := strings.Cut(err.Error(), "; stderr: ")
			if !strings.Contains(message, tt.want) || strings.Contains(message, tt.reject) {
				t.Fatalf("error = %q, want %q and not %q", message, tt.want, tt.reject)
			}
			if !strings.Contains(err.Error(), "; stderr: ") {
				t.Fatalf("error = %q, want stderr", err)
			}
		})
	}
}

func TestWorkerStderrHelper(t *testing.T) {
	switch os.Args[len(os.Args)-1] {
	case "worker-stderr-helper":
		fmt.Fprintln(os.Stderr, "worker stderr sentinel")
	case "worker-stderr-over-limit":
		fmt.Fprint(os.Stderr, strings.Repeat("x", maxWorkerStderrBytes*4))
	default:
		return
	}
	os.Exit(1)
}
