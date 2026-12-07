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
)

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
