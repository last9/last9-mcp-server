package codemode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const WorkerArgument = "__last9_code_mode_worker"

const maxConcurrentWorkers = 4
const maxWorkerStderrBytes = 4 << 10
const workerStderrTruncatedMarker = "\n... [truncated]"

type workerAdmission chan struct{}

type cappedBuffer struct {
	buffer    bytes.Buffer
	remaining int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	written := len(p)
	if len(p) > b.remaining {
		p = p[:b.remaining]
		b.truncated = true
	}
	_, _ = b.buffer.Write(p)
	b.remaining -= len(p)
	return written, nil
}

func (b *cappedBuffer) Len() int {
	return b.buffer.Len()
}

func (b *cappedBuffer) String() string {
	stderr := b.buffer.String()
	if !b.truncated {
		return stderr
	}
	return stderr[:len(stderr)-len(workerStderrTruncatedMarker)] + workerStderrTruncatedMarker
}

func newWorkerAdmission(limit int) workerAdmission {
	return make(workerAdmission, limit)
}

func (a workerAdmission) acquire(ctx context.Context) error {
	select {
	case a <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a workerAdmission) release() {
	<-a
}

var codeModeWorkers = newWorkerAdmission(maxConcurrentWorkers)

type workerMessage struct {
	Type       string            `json:"type"`
	Code       string            `json:"code,omitempty"`
	Names      []string          `json:"names,omitempty"`
	Signatures map[string]string `json:"signatures,omitempty"`
	Tool       string            `json:"tool,omitempty"`
	Args       map[string]any    `json:"args"`
	Result     any               `json:"result,omitempty"`
	Run        *RunResult        `json:"run,omitempty"`
	Error      string            `json:"error,omitempty"`
	Executed   bool              `json:"executed,omitempty"`
	Limits     Limits            `json:"limits,omitempty"`
	ID         int64             `json:"id,omitempty"`
}

var workerCommand = func(ctx context.Context) *exec.Cmd {
	return exec.CommandContext(ctx, os.Args[0], WorkerArgument)
}

func init() {
	if strings.HasSuffix(os.Args[0], ".test") && len(os.Args) == 2 && os.Args[1] == WorkerArgument {
		if err := RunWorker(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

// Run executes code in a memory-bounded worker and relays inner calls locally.
func (e *Executor) Run(ctx context.Context, code string) (*RunResult, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("code must not be empty")
	}
	execCtx, cancel := context.WithTimeout(ctx, e.limits.Timeout)
	defer cancel()
	if err := codeModeWorkers.acquire(execCtx); err != nil {
		return nil, fmt.Errorf("wait for script worker: %w", err)
	}
	defer codeModeWorkers.release()
	cmd := workerCommand(execCtx)
	cmd.Env = []string{}
	configureWorkerProcess(cmd)
	stderr := &cappedBuffer{remaining: maxWorkerStderrBytes}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("start script worker: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("start script worker: %w", err)
	}
	release, err := startWorkerProcess(cmd)
	if err != nil {
		return nil, fmt.Errorf("start script worker: %w", err)
	}
	defer release()
	enc := json.NewEncoder(stdin)
	dec := json.NewDecoder(stdout)
	var writeMu sync.Mutex
	// served traces the calls this process ran for the worker; it stands in for
	// the worker's own trace when the worker is killed before reporting it.
	var served callTrace
	if err := enc.Encode(workerMessage{Type: "run", Code: code, Names: e.registry.Names(), Signatures: e.registry.Signatures(), Limits: e.limits}); err != nil {
		_ = cmd.Process.Kill()
		return nil, fmt.Errorf("send script to worker: %w", err)
	}
	for {
		var msg workerMessage
		if err := dec.Decode(&msg); err != nil {
			waitErr := cmd.Wait()
			partial := &RunResult{Calls: served.snapshot()}
			if execCtx.Err() != nil {
				return partial, errExecutionTimeout
			}
			return partial, unexpectedWorkerExit(waitErr, stderr.String())
		}
		switch msg.Type {
		case "call":
			go func(msg workerMessage) {
				response := workerMessage{Type: "response", ID: msg.ID}
				start := time.Now()
				var preview string
				entry, ok := e.registry.Lookup(msg.Tool)
				if !ok {
					response.Error = fmt.Sprintf("tool %q is unavailable", msg.Tool)
				} else if prepared, prepareErr := entry.prepare(msg.Args); prepareErr != nil {
					response.Error = prepareErr.Error()
				} else if res, callErr := entry.call(execCtx, prepared); callErr != nil {
					response.Executed = true
					response.Error = callErr.Error()
				} else if res != nil && res.IsError {
					response.Executed = true
					response.Args = prepared
					response.Error = extractResultText(res)
					preview = response.Error
				} else {
					response.Executed = true
					response.Args = prepared
					response.Result, preview = toolResultValue(res)
				}
				args := msg.Args
				if response.Args != nil {
					args = response.Args
				}
				evidence := any(preview)
				if response.Result != nil {
					evidence = response.Result
				}
				evidence, evidenceTruncated := boundEvidence(redactValue(evidence), DefaultMaxEvidenceBytes)
				served.add(CallRecord{
					Sequence:          int(msg.ID),
					Tool:              msg.Tool,
					Arguments:         boundArguments(redactMap(args)),
					Executed:          response.Executed,
					DurationMs:        time.Since(start).Milliseconds(),
					IsError:           response.Error != "",
					Evidence:          evidence,
					EvidenceTruncated: evidenceTruncated,
				})
				writeMu.Lock()
				_ = enc.Encode(response)
				writeMu.Unlock()
			}(msg)
		case "done":
			_ = stdin.Close()
			if err := cmd.Wait(); err != nil {
				return nil, unexpectedWorkerExit(err, stderr.String())
			}
			if msg.Error == errExecutionTimeout.Error() {
				return msg.Run, errExecutionTimeout
			}
			if msg.Error != "" {
				return msg.Run, errors.New(msg.Error)
			}
			return msg.Run, nil
		default:
			_ = cmd.Process.Kill()
			return nil, fmt.Errorf("script worker sent unknown message %q", msg.Type)
		}
	}
}

func unexpectedWorkerExit(waitErr error, stderr string) error {
	message := fmt.Sprintf("script worker exceeded its memory limit or exited unexpectedly: %v", waitErr)
	if stderr = strings.TrimSpace(stderr); stderr != "" {
		message += "; stderr: " + strconv.Quote(stderr)
	}
	return errors.New(message)
}

type callTrace struct {
	mu    sync.Mutex
	calls []CallRecord
}

func (t *callTrace) add(rec CallRecord) {
	t.mu.Lock()
	t.calls = append(t.calls, rec)
	t.mu.Unlock()
}

func (t *callTrace) snapshot() []CallRecord {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]CallRecord{}, t.calls...)
}

// RunWorker serves one code-mode execution over stdin and stdout.
func RunWorker(in io.Reader, out io.Writer) error {
	dec := json.NewDecoder(bufio.NewReader(in))
	enc := json.NewEncoder(out)
	var init workerMessage
	if err := dec.Decode(&init); err != nil {
		return err
	}
	if init.Type != "run" {
		return fmt.Errorf("expected run message")
	}
	entries := make([]ToolEntry, 0, len(init.Names))
	var nextID atomic.Int64
	var pendingMu sync.Mutex
	pending := make(map[int64]chan workerMessage)
	go func() {
		for {
			var response workerMessage
			if dec.Decode(&response) != nil {
				return
			}
			pendingMu.Lock()
			ch := pending[response.ID]
			delete(pending, response.ID)
			pendingMu.Unlock()
			if ch != nil {
				ch <- response
			}
		}
	}()
	var sendMu sync.Mutex
	for _, name := range init.Names {
		toolName := name
		entries = append(entries, ToolEntry{Name: toolName, Signature: init.Signatures[toolName], Call: func(_ context.Context, args map[string]any) (*mcp.CallToolResult, error) {
			id := nextID.Add(1)
			ch := make(chan workerMessage, 1)
			pendingMu.Lock()
			pending[id] = ch
			pendingMu.Unlock()
			sendMu.Lock()
			err := enc.Encode(workerMessage{Type: "call", ID: id, Tool: toolName, Args: args})
			sendMu.Unlock()
			if err != nil {
				return nil, err
			}
			response := <-ch
			if response.Args != nil {
				clear(args)
				for key, value := range response.Args {
					args[key] = value
				}
			}
			if response.Error != "" {
				if !response.Executed {
					return nil, notExecutedError{err: errors.New(response.Error)}
				}
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: response.Error}}}, nil
			}
			text, ok := response.Result.(string)
			if !ok {
				b, err := json.Marshal(response.Result)
				if err != nil {
					return nil, err
				}
				text = string(b)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		}})
	}
	executor := NewExecutor(NewRegistry(entries), init.Limits)
	if _, err := executor.runInProcess(context.Background(), "return null;"); err != nil {
		return fmt.Errorf("initialize script runtime: %w", err)
	}
	runtime.GC()
	if err := applyWorkerLimits(init.Limits.MaxMemoryBytes); err != nil {
		return err
	}
	run, err := executor.runInProcess(context.Background(), init.Code)
	done := workerMessage{Type: "done", Run: run}
	if err != nil {
		done.Error = err.Error()
	}
	return enc.Encode(done)
}
