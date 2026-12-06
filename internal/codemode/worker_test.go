package codemode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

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

func TestWorkerStderrHelper(t *testing.T) {
	if os.Args[len(os.Args)-1] != "worker-stderr-helper" {
		return
	}
	fmt.Fprintln(os.Stderr, "worker stderr sentinel")
	os.Exit(1)
}
