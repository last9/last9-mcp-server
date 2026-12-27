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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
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
	Meta       mcp.Meta          `json:"meta,omitempty"`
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
	if cmd.Env == nil {
		// A nil Env would inherit the server's environment; tests may set their own.
		cmd.Env = []string{}
	}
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
	relay := parentRelay{executor: e}
	// cancels holds each in-flight call's cancel so the worker can stop a call
	// whose parallel sibling failed. The worker sends a call's "cancel" only
	// after its "call", and this loop reads them in order.
	var cancelsMu sync.Mutex
	cancels := make(map[int64]context.CancelFunc)
	if err := enc.Encode(workerMessage{Type: "run", Code: code, Names: e.registry.Names(), Signatures: e.registry.Signatures(), Limits: e.limits}); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("send script to worker: %w", err)
	}
	for {
		var msg workerMessage
		if err := dec.Decode(&msg); err != nil {
			waitErr := cmd.Wait()
			partial := &RunResult{Calls: relay.snapshot()}
			if execCtx.Err() != nil {
				return partial, errExecutionTimeout
			}
			return partial, unexpectedWorkerExit(waitErr, stderr.String(), e.limits.MaxMemoryBytes)
		}
		switch msg.Type {
		case "call":
			if relay.calls.Add(1) > int64(e.limits.MaxCalls) {
				response := relay.call(execCtx, msg, false)
				writeMu.Lock()
				_ = enc.Encode(response)
				writeMu.Unlock()
				continue
			}
			callCtx, cancelCall := context.WithCancel(execCtx)
			cancelsMu.Lock()
			cancels[msg.ID] = cancelCall
			cancelsMu.Unlock()
			go func(msg workerMessage) {
				response := relay.call(callCtx, msg, true)
				cancelsMu.Lock()
				delete(cancels, msg.ID)
				cancelsMu.Unlock()
				cancelCall()
				writeMu.Lock()
				_ = enc.Encode(response)
				writeMu.Unlock()
			}(msg)
		case "cancel":
			cancelsMu.Lock()
			cancelCall := cancels[msg.ID]
			cancelsMu.Unlock()
			if cancelCall != nil {
				cancelCall()
			}
		case "done":
			_ = stdin.Close()
			if err := cmd.Wait(); err != nil {
				return nil, unexpectedWorkerExit(err, stderr.String(), e.limits.MaxMemoryBytes)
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
			_ = cmd.Wait()
			return nil, fmt.Errorf("script worker sent unknown message %q", msg.Type)
		}
	}
}

type parentRelay struct {
	executor *Executor
	calls    atomic.Int64
	rawBytes atomic.Int64
	// trace stands in for the worker's trace when it exits before reporting its
	// completed calls.
	trace callTrace
}

func (r *parentRelay) call(ctx context.Context, msg workerMessage, allowed bool) (response workerMessage) {
	response = workerMessage{Type: "response", ID: msg.ID}
	started := time.Now()
	_, span := otel.Tracer("last9-mcp/codemode").Start(ctx, "code_mode inner tool call")
	var resultBytes int64
	var preview string
	defer func() {
		span.SetAttributes(
			attribute.String("last9.code_mode.tool", msg.Tool),
			attribute.Float64("last9.code_mode.duration_ms", float64(time.Since(started))/float64(time.Millisecond)),
			attribute.Bool("last9.code_mode.is_error", response.Error != ""),
			attribute.Int64("last9.code_mode.result_bytes", resultBytes),
		)
		span.End()
		args := msg.Args
		if response.Args != nil {
			args = response.Args
		}
		evidence := any(preview)
		if response.Result != nil {
			evidence = response.Result
		}
		evidence, evidenceTruncated := redactAndBoundEvidence(evidence, DefaultMaxEvidenceBytes)
		refURL, links := extractMetaLinks(response.Meta)
		r.trace.add(CallRecord{
			Sequence:          int(msg.ID),
			Tool:              msg.Tool,
			Arguments:         redactAndBoundMap(args, DefaultMaxArgumentsBytes),
			Executed:          response.Executed,
			DurationMs:        time.Since(started).Milliseconds(),
			IsError:           response.Error != "",
			Evidence:          evidence,
			EvidenceTruncated: evidenceTruncated,
			ReferenceURL:      refURL,
			Links:             links,
		})
	}()

	if !allowed {
		response.Error = fmt.Sprintf("exceeded maximum of %d tool calls per execute_code run", r.executor.limits.MaxCalls)
		return response
	}
	if r.rawBytes.Load() > r.executor.limits.MaxRawBytes {
		response.Error = fmt.Sprintf("exceeded maximum cumulative tool payload (%d bytes); narrow your query or limit", r.executor.limits.MaxRawBytes)
		return response
	}
	entry, ok := r.executor.registry.Lookup(msg.Tool)
	if !ok {
		response.Error = fmt.Sprintf("tool %q is unavailable", msg.Tool)
		return response
	}
	prepared, err := entry.prepareCall(msg.Args)
	if err != nil {
		response.Error = err.Error()
		return response
	}
	res, err := entry.callPrepared(ctx, prepared)
	response.Executed = true
	if err != nil {
		response.Error = err.Error()
		return response
	}
	response.Args = prepared.Args
	value, raw := toolResultValue(res)
	if res != nil && len(res.Meta) > 0 {
		refURL, links := extractMetaLinks(res.Meta)
		if refURL != "" || len(links) > 0 {
			response.Meta = mcp.Meta{}
			if refURL != "" {
				response.Meta["reference_url"] = refURL
			}
			if len(links) > 0 {
				response.Meta["links"] = links
			}
		}
	}
	preview = raw
	resultBytes = int64(len(raw))
	totalBytes := r.rawBytes.Add(resultBytes)
	if resultBytes > r.executor.limits.MaxRawBytes {
		response.Error = fmt.Sprintf("tool result too large (%d bytes; maximum %d bytes); narrow the query or time range", resultBytes, r.executor.limits.MaxRawBytes)
		return response
	}
	if totalBytes > r.executor.limits.MaxRawBytes {
		response.Error = fmt.Sprintf("exceeded maximum cumulative tool payload (%d bytes); narrow your query or limit", r.executor.limits.MaxRawBytes)
		return response
	}
	if res != nil && res.IsError {
		response.Error = extractResultText(res)
		preview = response.Error
		return response
	}
	response.Result = value
	return response
}

// goOutOfMemory matches the line the Go runtime prints when an allocation fails.
var goOutOfMemory = regexp.MustCompile(`out of memory: cannot allocate (\d+)-byte block \((\d+) in use\)`)

const keepLessInMemory = "keep less data in memory (narrow queries, drop fields you do not need)"

// unexpectedWorkerExit says whether the script's heap neared its budget, since
// a model told it used too much memory shrinks a script that may be fine. Half
// counts: freed but still-mapped heap can fill the cap before in-use reaches it.
func unexpectedWorkerExit(waitErr error, stderr string, budget int64) error {
	message := fmt.Sprintf("script worker exited unexpectedly: %v", waitErr)
	if m := goOutOfMemory.FindStringSubmatch(stderr); m != nil {
		request, _ := strconv.ParseInt(m[1], 10, 64)
		inUse, _ := strconv.ParseInt(m[2], 10, 64)
		if inUse+request > budget {
			message = fmt.Sprintf("script exceeded its %d MiB memory budget: its heap held %d bytes and asked for %d more; %s", budget>>20, inUse, request, keepLessInMemory)
		} else if inUse+request > budget/2 {
			message = fmt.Sprintf("script neared its %d MiB memory budget: its heap held %d bytes and asked for %d more; %s", budget>>20, inUse, request, keepLessInMemory)
		} else {
			message = fmt.Sprintf("script worker ran out of memory with its heap at %d bytes, inside its %d MiB memory budget; this is a server-side limit, not the script, so retry it unchanged", inUse, budget>>20)
		}
	} else if strings.Contains(stderr, "pthread_create failed") {
		// The worker's threads start before its cap, so a later one fails only
		// when the heap has filled the address space; its size goes unreported.
		message = fmt.Sprintf("script worker ran out of address space starting a thread, most likely because the script filled its %d MiB memory budget; %s", budget>>20, keepLessInMemory)
	}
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

func (r *parentRelay) snapshot() []CallRecord {
	return r.trace.snapshot()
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
		entries = append(entries, ToolEntry{Name: toolName, Signature: init.Signatures[toolName], Call: func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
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
			var response workerMessage
			select {
			case response = <-ch:
			case <-ctx.Done():
				// Ask the parent to cancel the handler, then still wait for its
				// response so the call's outcome and validated arguments come back.
				sendMu.Lock()
				err := enc.Encode(workerMessage{Type: "cancel", ID: id})
				sendMu.Unlock()
				if err != nil {
					return nil, err
				}
				response = <-ch
			}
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
				return &mcp.CallToolResult{Meta: response.Meta, IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: response.Error}}}, nil
			}
			text, ok := response.Result.(string)
			if !ok {
				b, err := json.Marshal(response.Result)
				if err != nil {
					return nil, err
				}
				text = string(b)
			}
			return &mcp.CallToolResult{Meta: response.Meta, Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		}})
	}
	executor := NewExecutor(NewRegistry(entries), init.Limits)
	if _, err := executor.runInProcess(context.Background(), "return null;"); err != nil {
		return fmt.Errorf("initialize script runtime: %w", err)
	}
	runtime.GC()
	// With one P the collector never wakes an idle P, so it starts no thread
	// whose stack would need address space after the cap; scripts run on one
	// goroutine anyway (#897).
	runtime.GOMAXPROCS(1)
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
