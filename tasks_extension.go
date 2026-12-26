package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	tasksExtension           = "io.modelcontextprotocol/tasks"
	defaultAdaptiveThreshold = 2 * time.Second
)

var defaultHeavyTaskTools = map[string]struct{}{
	"get_logs":                        {},
	"get_traces":                      {},
	"get_log_patterns":                {},
	"get_emerging_log_patterns":       {},
	"get_service_performance_details": {},
	"get_service_logs":                {},
	"get_service_traces":              {},
	"prometheus_range_query":          {},
	"execute_code":                    {},
}

type tasksOptions struct {
	Store              TaskStore
	AdaptiveThreshold  time.Duration
	TaskTimeout        time.Duration
	PollInterval       time.Duration
	TTL                time.Duration
	HeavyTools         map[string]struct{}
	ReadOnlyTools      map[string]bool
	SaturationReporter *taskSaturationReporter
}

func (o tasksOptions) withDefaults() tasksOptions {
	if o.Store == nil {
		o.Store = processTaskStore
	}
	if o.AdaptiveThreshold == 0 {
		o.AdaptiveThreshold = defaultAdaptiveThreshold
	}
	if o.TaskTimeout <= 0 {
		o.TaskTimeout = constants.ToolCallTimeout
	}
	if o.PollInterval <= 0 {
		o.PollInterval = defaultTaskPollInterval
	}
	if o.TTL <= 0 {
		o.TTL = defaultTaskTTL
	}
	if o.HeavyTools == nil {
		o.HeavyTools = defaultHeavyTaskTools
	}
	if o.SaturationReporter == nil {
		o.SaturationReporter = processTaskSaturationReporter
	}
	return o
}

type taskSaturationReporter struct {
	mu       sync.Mutex
	last     map[string]time.Time
	interval time.Duration
	now      func() time.Time
}

var processTaskSaturationReporter = newTaskSaturationReporter(time.Minute, time.Now)

func newTaskSaturationReporter(interval time.Duration, now func() time.Time) *taskSaturationReporter {
	return &taskSaturationReporter{last: make(map[string]time.Time), interval: interval, now: now}
}

func (r *taskSaturationReporter) report(ctx context.Context, tool, fallback string) {
	key := tool + "\x00" + fallback
	now := r.now()
	r.mu.Lock()
	if last := r.last[key]; !last.IsZero() && now.Sub(last) < r.interval {
		r.mu.Unlock()
		return
	}
	r.last[key] = now
	r.mu.Unlock()
	slog.WarnContext(ctx, "MCP task store saturated; falling back to synchronous tool call", "tool", tool, "fallback", fallback)
}

func (o tasksOptions) isEligibleTool(name string) bool {
	if len(o.ReadOnlyTools) == 0 {
		return true
	}
	return o.ReadOnlyTools[name]
}

func (o tasksOptions) isHeavyTool(name string) bool {
	_, ok := o.HeavyTools[name]
	return ok
}

type createTaskResult struct {
	mcp.ResultBase
	ResultType     string `json:"resultType"`
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	CreatedAt      string `json:"createdAt"`
	LastUpdatedAt  string `json:"lastUpdatedAt"`
	TTLMs          int64  `json:"ttlMs"`
	PollIntervalMs int64  `json:"pollIntervalMs"`
}

type getTaskParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

type getTaskResult struct {
	mcp.ResultBase
	ResultType     string              `json:"resultType"`
	TaskID         string              `json:"taskId"`
	Status         string              `json:"status"`
	StatusMessage  string              `json:"statusMessage,omitempty"`
	CreatedAt      string              `json:"createdAt"`
	LastUpdatedAt  string              `json:"lastUpdatedAt"`
	TTLMs          int64               `json:"ttlMs"`
	PollIntervalMs int64               `json:"pollIntervalMs,omitempty"`
	Result         *mcp.CallToolResult `json:"result,omitempty"`
	Error          *jsonrpc.Error      `json:"error,omitempty"`
	InputRequests  mcp.InputRequestMap `json:"inputRequests,omitempty"`
}

type updateTaskParams struct {
	mcp.ParamsBase
	TaskID         string               `json:"taskId"`
	InputResponses mcp.InputResponseMap `json:"inputResponses"`
}

type cancelTaskParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

type tasksAckResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType,omitempty"`
}

type toolCallOutcome struct {
	res mcp.Result
	err error
}

type taskDispatcher struct {
	opts tasksOptions
	next mcp.MethodHandler
}

func registerTasks(server *last9mcp.Last9MCPServer, opts tasksOptions) error {
	opts = opts.withDefaults()
	if err := registerTaskMethods(server.Server, opts); err != nil {
		return err
	}
	server.Server.AddReceivingMiddleware(tasksMiddleware(opts))
	return nil
}

func registerTaskMethods(server *mcp.Server, opts tasksOptions) error {
	if err := mcp.AddReceivingCustomMethod(server, "tasks/get", func(ctx context.Context, _ *mcp.ServerSession, params *getTaskParams) (*getTaskResult, error) {
		if params == nil || strings.TrimSpace(params.TaskID) == "" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing taskId"}
		}
		rec, ok := opts.Store.Get(params.TaskID, taskOwnerKey(ctx, extraFromContext(ctx)))
		if !ok {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "task not found"}
		}
		return buildGetTaskResult(rec), nil
	}); err != nil {
		return err
	}
	if err := mcp.AddReceivingCustomMethod(server, "tasks/update", func(ctx context.Context, _ *mcp.ServerSession, params *updateTaskParams) (*tasksAckResult, error) {
		if params == nil || strings.TrimSpace(params.TaskID) == "" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing taskId"}
		}
		if len(params.InputResponses) == 0 {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing inputResponses"}
		}
		resume, ok, err := opts.Store.ResumeInput(params.TaskID, taskOwnerKey(ctx, extraFromContext(ctx)))
		if err != nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
		}
		if ok {
			resume(ctx, params.InputResponses)
		}
		return &tasksAckResult{ResultType: "complete"}, nil
	}); err != nil {
		return err
	}
	return mcp.AddReceivingCustomMethod(server, "tasks/cancel", func(ctx context.Context, _ *mcp.ServerSession, params *cancelTaskParams) (*tasksAckResult, error) {
		if params == nil || strings.TrimSpace(params.TaskID) == "" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing taskId"}
		}
		cancelFn, _, err := opts.Store.Cancel(params.TaskID, taskOwnerKey(ctx, extraFromContext(ctx)))
		if err != nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "task not found"}
		}
		if cancelFn != nil {
			cancelFn()
		}
		return &tasksAckResult{ResultType: "complete"}, nil
	})
}

type taskExtraKey struct{}

func withTaskExtra(ctx context.Context, extra *mcp.RequestExtra) context.Context {
	return context.WithValue(ctx, taskExtraKey{}, extra)
}

func extraFromContext(ctx context.Context) *mcp.RequestExtra {
	extra, _ := ctx.Value(taskExtraKey{}).(*mcp.RequestExtra)
	return extra
}

func tasksMiddleware(opts tasksOptions) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		dispatcher := taskDispatcher{opts: opts, next: next}
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if isTaskMethod(method) {
				if !requestSupportsTasks(req) {
					return nil, &jsonrpc.Error{
						Code:    mcp.CodeMissingRequiredClientCapabilities,
						Message: fmt.Sprintf("missing required client capability %q", tasksExtension),
					}
				}
				return next(withTaskExtra(ctx, req.GetExtra()), method, req)
			}
			if method == "tools/call" {
				return dispatcher.handleToolCall(ctx, req)
			}
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			advertiseTasksCapability(res)
			return res, nil
		}
	}
}

func advertiseTasksCapability(res mcp.Result) {
	var capabilities *mcp.ServerCapabilities
	switch r := res.(type) {
	case *mcp.InitializeResult:
		capabilities = r.Capabilities
	case *mcp.DiscoverResult:
		capabilities = r.Capabilities
	}
	if capabilities != nil {
		capabilities.AddExtension(tasksExtension, nil)
	}
}

func (d taskDispatcher) handleToolCall(ctx context.Context, req mcp.Request) (mcp.Result, error) {
	call, ok := req.(*mcp.CallToolRequest)
	if !ok || call == nil || call.Params == nil || !requestSupportsTasks(call) || !d.opts.isEligibleTool(call.Params.Name) {
		return d.next(ctx, "tools/call", req)
	}
	if d.opts.isHeavyTool(call.Params.Name) {
		return d.runHeavy(ctx, call)
	}
	return d.runAdaptive(ctx, call)
}

func (d taskDispatcher) runHeavy(ctx context.Context, call *mcp.CallToolRequest) (mcp.Result, error) {
	taskCtx, cancel := context.WithTimeout(detachRequestLifetime(ctx), d.opts.TaskTimeout)
	rec := d.newTaskRecord(ctx, call, cancel, d.opts.Store.Now())
	if err := d.opts.Store.Create(rec); err != nil {
		cancel()
		if errors.Is(err, errTaskStoreFull) {
			d.opts.SaturationReporter.report(ctx, call.Params.Name, "heavy")
		}
		return d.next(ctx, "tools/call", call)
	}
	go func() {
		defer cancel()
		res, err := d.next(taskCtx, "tools/call", call)
		d.finish(call, rec.ID, toolCallOutcome{res: res, err: err})
	}()
	return buildCreateTaskResult(rec), nil
}

func (d taskDispatcher) runAdaptive(ctx context.Context, call *mcp.CallToolRequest) (mcp.Result, error) {
	if d.opts.AdaptiveThreshold < 0 {
		return d.next(ctx, "tools/call", call)
	}
	// The task clock starts with the call, as for heavy tools, even though
	// the record is only built if the call outlives the threshold.
	startedAt := d.opts.Store.Now()
	taskCtx, cancel := context.WithTimeout(detachRequestLifetime(ctx), d.opts.TaskTimeout)
	var mu sync.Mutex
	handedOff := false
	var taskID string
	var early *toolCallOutcome
	done := make(chan struct{})

	go func() {
		res, err := d.next(taskCtx, "tools/call", call)
		out := toolCallOutcome{res: res, err: err}
		mu.Lock()
		if handedOff {
			id := taskID
			mu.Unlock()
			defer cancel()
			d.finish(call, id, out)
			return
		}
		early = &out
		close(done)
		mu.Unlock()
	}()

	timer := time.NewTimer(d.opts.AdaptiveThreshold)
	defer timer.Stop()
	select {
	case <-done:
		cancel()
		return early.res, early.err
	case <-ctx.Done():
		cancel()
		return nil, ctx.Err()
	case <-timer.C:
		mu.Lock()
		if early != nil {
			out := *early
			mu.Unlock()
			cancel()
			return out.res, out.err
		}
		rec := d.newTaskRecord(ctx, call, cancel, startedAt)
		if err := d.opts.Store.Create(rec); err != nil {
			if errors.Is(err, errTaskStoreFull) {
				d.opts.SaturationReporter.report(ctx, call.Params.Name, "adaptive")
			}
			mu.Unlock()
			select {
			case <-done:
				cancel()
				return early.res, early.err
			case <-ctx.Done():
				cancel()
				return nil, ctx.Err()
			}
		}
		taskID = rec.ID
		handedOff = true
		mu.Unlock()
		return buildCreateTaskResult(rec), nil
	}
}

func (d taskDispatcher) finish(call *mcp.CallToolRequest, taskID string, out toolCallOutcome) {
	if out.err != nil {
		d.opts.Store.Fail(taskID, toTaskRPCError(out.err))
		return
	}
	cr, ok := out.res.(*mcp.CallToolResult)
	if !ok || cr == nil {
		d.opts.Store.Fail(taskID, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "unexpected tool result type"})
		return
	}
	if callNeedsInput(cr) {
		resume := d.buildResume(call, taskID, cr.RequestState)
		d.opts.Store.RequireInput(taskID, cr, resume)
		return
	}
	d.opts.Store.Complete(taskID, cr)
}

func callNeedsInput(cr *mcp.CallToolResult) bool {
	return cr != nil && (cr.NeedsInput() || len(cr.InputRequests) > 0 || cr.RequestState != "")
}

func (d taskDispatcher) buildResume(orig *mcp.CallToolRequest, taskID, requestState string) taskResumeFunc {
	return func(resumeCtx context.Context, responses mcp.InputResponseMap) {
		taskCtx, cancel := context.WithTimeout(detachRequestLifetime(resumeCtx), d.opts.TaskTimeout)
		if !d.opts.Store.SetCancel(taskID, cancel) {
			cancel()
			return
		}
		clonedParams := *orig.Params
		clonedParams.RequestState = requestState
		clonedParams.InputResponses = responses
		resumed := &mcp.CallToolRequest{
			Session: orig.Session,
			Params:  &clonedParams,
			Extra:   orig.Extra,
			ID:      orig.ID,
		}
		go func() {
			defer cancel()
			res, err := d.next(taskCtx, "tools/call", resumed)
			d.finish(resumed, taskID, toolCallOutcome{res: res, err: err})
		}()
	}
}

func (d taskDispatcher) newTaskRecord(ctx context.Context, call *mcp.CallToolRequest, cancel context.CancelFunc, now time.Time) TaskRecord {
	return TaskRecord{
		ID:            newTaskID(),
		OwnerKey:      taskOwnerKey(ctx, call.Extra),
		ToolName:      call.Params.Name,
		Status:        taskStatusWorking,
		StatusMessage: fmt.Sprintf("Running %s", call.Params.Name),
		CreatedAt:     now,
		LastUpdatedAt: now,
		TTL:           d.opts.TTL,
		PollInterval:  d.opts.PollInterval,
		Cancel:        cancel,
	}
}

func buildCreateTaskResult(rec TaskRecord) *createTaskResult {
	return &createTaskResult{
		ResultType:     "task",
		TaskID:         rec.ID,
		Status:         rec.Status,
		StatusMessage:  rec.StatusMessage,
		CreatedAt:      rec.CreatedAt.UTC().Format(time.RFC3339Nano),
		LastUpdatedAt:  rec.LastUpdatedAt.UTC().Format(time.RFC3339Nano),
		TTLMs:          rec.TTL.Milliseconds(),
		PollIntervalMs: rec.PollInterval.Milliseconds(),
	}
}

func buildGetTaskResult(rec TaskRecord) *getTaskResult {
	res := &getTaskResult{
		ResultType:    "complete",
		TaskID:        rec.ID,
		Status:        rec.Status,
		StatusMessage: rec.StatusMessage,
		CreatedAt:     rec.CreatedAt.UTC().Format(time.RFC3339Nano),
		LastUpdatedAt: rec.LastUpdatedAt.UTC().Format(time.RFC3339Nano),
		TTLMs:         rec.TTL.Milliseconds(),
		Result:        rec.Result,
		Error:         rec.Err,
		InputRequests: rec.InputRequests,
	}
	if !isTerminalTaskStatus(rec.Status) {
		res.PollIntervalMs = rec.PollInterval.Milliseconds()
	}
	return res
}

func toTaskRPCError(err error) *jsonrpc.Error {
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && rpcErr != nil {
		return rpcErr
	}
	return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: err.Error()}
}

func requestSupportsTasks(req mcp.Request) bool {
	if req == nil || req.GetParams() == nil {
		return false
	}
	raw, ok := req.GetParams().GetMeta()[mcp.MetaKeyClientCapabilities]
	if !ok {
		return false
	}
	if capabilities, ok := raw.(*mcp.ClientCapabilities); ok {
		return hasTasksCapability(capabilities)
	}
	capabilities, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	extensions, ok := capabilities["extensions"].(map[string]any)
	return ok && hasTasksExtension(extensions)
}

func hasTasksCapability(capabilities *mcp.ClientCapabilities) bool {
	if capabilities == nil || capabilities.Extensions == nil {
		return false
	}
	return hasTasksExtension(capabilities.Extensions)
}

func hasTasksExtension(extensions map[string]any) bool {
	value, ok := extensions[tasksExtension]
	if !ok {
		return false
	}
	if value == nil {
		return true
	}
	_, isObject := value.(map[string]any)
	return isObject
}

func taskOwnerKey(ctx context.Context, extra *mcp.RequestExtra) string {
	if token, ok := auth.RequestTokenFromContext(ctx); ok && token != "" {
		return "tok:" + sha256Hex(token)
	}
	if extra != nil && extra.Header != nil {
		if user := strings.TrimSpace(extra.Header.Get("X-Last9-User")); user != "" {
			return "usr:" + sha256Hex(user)
		}
		if sid := strings.TrimSpace(extra.Header.Get(sessionIDHeader)); sid != "" {
			return "sid:" + sha256Hex(sid)
		}
	}
	return "stdio"
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
