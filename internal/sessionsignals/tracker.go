package sessionsignals

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"last9-mcp/internal/auth"
	apifeedback "last9-mcp/internal/last9api/feedback"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const (
	defaultWindow           = 20
	defaultSignalCap        = 20
	maxSessions             = 1000
	sessionTTL              = time.Hour
	reportInterval          = time.Minute
	maxCallerRunes          = 100
	maxConcurrentDeliveries = 10
)

var deliverySlots = make(chan struct{}, maxConcurrentDeliveries)

type Sender func(context.Context, apisignals.Input) error

type scheduledTimer interface {
	Stop() bool
}

type Tracker struct {
	mu                  sync.Mutex
	sessions            map[string]*sessionState
	sender              Sender
	serverVersion       string
	now                 func() time.Time
	afterFunc           func(time.Duration, func()) scheduledTimer
	droppedDeliveries   atomic.Uint64
	deliveryDropCounter metric.Int64Counter
}
type sessionState struct {
	detector                  *detector
	clientName, clientVersion string
	lastSeen, lastReport      time.Time
	pending                   []Signal
	flushTimer                scheduledTimer
}
type callStateKey struct{}
type callState struct {
	handled bool
	traceID string
}

func NewTracker(serverVersion string, sender Sender) *Tracker {
	dropCounter, err := otel.GetMeterProvider().Meter("last9-mcp").Int64Counter(
		"last9_mcp_session_signal_deliveries_dropped",
		metric.WithDescription("MCP session signal reports dropped because the delivery limit was saturated"),
	)
	if err != nil {
		slog.Warn("failed to create MCP session signal delivery drop counter", "error", err)
	}
	return &Tracker{
		sessions:            map[string]*sessionState{},
		sender:              sender,
		serverVersion:       serverVersion,
		now:                 time.Now,
		afterFunc:           func(delay time.Duration, f func()) scheduledTimer { return time.AfterFunc(delay, f) },
		deliveryDropCounter: dropCounter,
	}
}

func (t *Tracker) Receipt(ctx context.Context, toolName string) *apifeedback.Receipt {
	id := utils.RequestSessionID(ctx)
	if id == "" || toolName == "" || !retainedCallerString(toolName) {
		return nil
	}
	if _, ok := auth.CallerIdentityFromContext(ctx); !ok {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.expire(t.now())
	s := t.sessions[trackerKey(ctx, id)]
	if s == nil {
		return nil
	}
	for i := len(s.detector.calls) - 1; i >= 0; i-- {
		call := s.detector.calls[i]
		if call.ToolName != toolName {
			continue
		}
		if call.TraceID == "" {
			return nil
		}
		durationMS := call.Duration.Milliseconds()
		if durationMS < 0 {
			durationMS = 0
		}
		return &apifeedback.Receipt{ToolName: call.ToolName, TraceID: call.TraceID, ErrorClass: call.ErrorClass, DurationMS: durationMS}
	}
	return nil
}

func MarkHandled(ctx context.Context) {
	if state, _ := ctx.Value(callStateKey{}).(*callState); state != nil {
		state.handled = true
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			state.traceID = sc.TraceID().String()
		}
	}
}

func (t *Tracker) Middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return t.MiddlewareFor(func(string) bool { return true })(next)
}

func (t *Tracker) MiddlewareFor(allowed func(string) bool) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, req)
			}
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || call.Params == nil || utils.RequestSessionID(ctx) == "" {
				return next(ctx, method, req)
			}
			if _, ok := auth.CallerIdentityFromContext(ctx); !ok {
				return next(ctx, method, req)
			}
			if !retainedCallerString(call.Params.Name) {
				return next(ctx, method, req)
			}
			if !allowed(call.Params.Name) {
				return next(ctx, method, req)
			}
			state := &callState{}
			start := t.now()
			result, err := next(context.WithValue(ctx, callStateKey{}, state), method, req)
			toolResult, _ := result.(*mcp.CallToolResult)
			outcome, class := classify(toolResult, err, state.handled)
			hash := sha256.Sum256(call.Params.Arguments)
			record := Call{ToolName: call.Params.Name, StartTime: start, Duration: t.now().Sub(start), Outcome: outcome, ErrorClass: class, ArgumentHash: hex.EncodeToString(hash[:]), TraceID: state.traceID}
			t.record(ctx, utils.RequestSessionID(ctx), utils.RequestClientInfo(ctx, call), record)
			return result, err
		}
	}
}

func classify(result *mcp.CallToolResult, err error, handled bool) (string, string) {
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return OutcomeDeadline, ErrorClassDeadline
		}
		return OutcomeSystemError, ErrorClassSystem
	}
	if result == nil {
		return OutcomeSystemError, ErrorClassUnknown
	}
	if result.IsError {
		if !handled {
			return OutcomeValidation, ErrorClassValidation
		}
		if result.Meta[utils.ErrorTypeMetaKey] == utils.SystemErrorType {
			if utils.HasTimeoutGuidance(result) {
				return OutcomeDeadline, ErrorClassDeadline
			}
			return OutcomeSystemError, ErrorClassSystem
		}
		return OutcomeToolError, ErrorClassTool
	}
	if len(result.Content) == 0 && result.StructuredContent == nil {
		return OutcomeEmpty, ErrorClassNone
	}
	if emptyResult(result) {
		return OutcomeEmpty, ErrorClassNone
	}
	return OutcomeOK, ErrorClassNone
}

func emptyResult(result *mcp.CallToolResult) bool {
	value := result.StructuredContent
	if raw, ok := value.(json.RawMessage); ok {
		if json.Unmarshal(raw, &value) != nil {
			return false
		}
	}
	if value == nil && len(result.Content) == 1 {
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return false
		}
		dec := json.NewDecoder(bytes.NewBufferString(text.Text))
		if dec.Decode(&value) != nil {
			return false
		}
	}
	switch v := value.(type) {
	case []any:
		return len(v) == 0
	case map[string]any:
		hasCollection, hasItems := collectionState(v)
		return hasCollection && !hasItems
	}
	return false
}

func collectionState(value map[string]any) (bool, bool) {
	var hasCollection bool
	for _, item := range value {
		switch item := item.(type) {
		case []any:
			hasCollection = true
			if len(item) > 0 {
				return true, true
			}
		case map[string]any:
			nestedCollection, nestedItems := collectionState(item)
			hasCollection = hasCollection || nestedCollection
			if nestedItems {
				return true, true
			}
		}
	}
	return hasCollection, false
}

func (t *Tracker) record(ctx context.Context, id string, info *mcp.Implementation, call Call) {
	t.mu.Lock()
	now := t.now()
	t.expire(now)
	key := trackerKey(ctx, id)
	s := t.sessions[key]
	if s == nil {
		if len(t.sessions) >= maxSessions {
			t.evictOldest()
		}
		s = &sessionState{detector: newDetector(defaultWindow, defaultSignalCap)}
		t.sessions[key] = s
	}
	s.lastSeen = now
	if info != nil && retainedCallerString(info.Name) && retainedCallerString(info.Version) {
		s.clientName, s.clientVersion = info.Name, info.Version
	}
	s.pending = append(s.pending, s.detector.add(call)...)
	if len(s.pending) == 0 {
		t.mu.Unlock()
		return
	}
	if !s.lastReport.IsZero() && now.Sub(s.lastReport) < reportInterval {
		t.scheduleFlush(ctx, key, s, reportInterval-now.Sub(s.lastReport))
		t.mu.Unlock()
		return
	}
	input := t.takePending(s, now)
	t.mu.Unlock()
	t.send(ctx, input)
}

func trackerKey(ctx context.Context, sessionID string) string {
	sessionHash := sha256.Sum256([]byte(sessionID))
	identity, _ := auth.CallerIdentityFromContext(ctx)
	return hex.EncodeToString(sessionHash[:]) + hex.EncodeToString(identity[:])
}

func retainedCallerString(value string) bool {
	return utf8.RuneCountInString(value) <= maxCallerRunes
}

func (t *Tracker) scheduleFlush(ctx context.Context, id string, s *sessionState, delay time.Duration) {
	if s.flushTimer != nil {
		return
	}
	flushCtx := context.WithoutCancel(ctx)
	var timer scheduledTimer
	timer = t.afterFunc(delay, func() {
		t.mu.Lock()
		if t.sessions[id] != s || s.flushTimer != timer {
			t.mu.Unlock()
			return
		}
		if len(s.pending) == 0 {
			t.stopFlush(s)
			t.mu.Unlock()
			return
		}
		input := t.takePending(s, t.now())
		t.mu.Unlock()
		t.send(flushCtx, input)
	})
	s.flushTimer = timer
}

func (t *Tracker) takePending(s *sessionState, now time.Time) apisignals.Input {
	t.stopFlush(s)
	signals := append([]Signal(nil), s.pending...)
	s.pending = nil
	s.lastReport = now
	return apisignals.Input{SchemaVersion: apisignals.SchemaVersion, ClientName: s.clientName, ClientVersion: s.clientVersion, ServerVersion: t.serverVersion, Signals: apiSignals(signals)}
}

func (t *Tracker) send(ctx context.Context, input apisignals.Input) {
	select {
	case deliverySlots <- struct{}{}:
	default:
		t.droppedDeliveries.Add(1)
		if t.deliveryDropCounter != nil {
			t.deliveryDropCounter.Add(context.WithoutCancel(ctx), 1)
		}
		return
	}
	go func() {
		defer func() { <-deliverySlots }()
		reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 250*time.Millisecond)
		defer cancel()
		if err := t.sender(reportCtx, input); err != nil {
			slog.Warn("failed to report MCP session signals", "error", err)
		}
	}()
}

func apiSignals(in []Signal) []apisignals.Signal {
	out := make([]apisignals.Signal, len(in))
	for i, s := range in {
		out[i] = apisignals.Signal{Signal: s.Signal, ToolName: s.ToolName, Outcome: s.Outcome, ErrorClass: s.ErrorClass, Count: s.Count, TraceIDs: s.TraceIDs}
	}
	return out
}
func (t *Tracker) expire(now time.Time) {
	for id, s := range t.sessions {
		if now.Sub(s.lastSeen) > sessionTTL {
			t.removeSession(id, s)
		}
	}
}
func (t *Tracker) evictOldest() {
	var oldestID string
	var oldest time.Time
	for id, s := range t.sessions {
		if oldestID == "" || s.lastSeen.Before(oldest) {
			oldestID, oldest = id, s.lastSeen
		}
	}
	t.removeSession(oldestID, t.sessions[oldestID])
}

func (t *Tracker) removeSession(id string, s *sessionState) {
	t.stopFlush(s)
	delete(t.sessions, id)
}

func (t *Tracker) stopFlush(s *sessionState) {
	if s.flushTimer == nil {
		return
	}
	s.flushTimer.Stop()
	s.flushTimer = nil
}
