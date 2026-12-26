package sessionsignals

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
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

type sessionKey struct {
	sessionHash [sha256.Size]byte
	identity    [sha256.Size]byte
}

type Tracker struct {
	mu                  sync.Mutex
	sessions            map[sessionKey]*sessionState
	head                *sessionState
	tail                *sessionState
	sender              Sender
	serverVersion       string
	now                 func() time.Time
	afterFunc           func(time.Duration, func()) scheduledTimer
	droppedDeliveries   atomic.Uint64
	deliveryDropCounter metric.Int64Counter
}
type sessionState struct {
	key                       sessionKey
	prev                      *sessionState
	next                      *sessionState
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
		sessions:            map[sessionKey]*sessionState{},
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
	for i := range len(s.detector.calls) {
		call := s.detector.latest(i)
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
			record := Call{ToolName: call.Params.Name, StartTime: start, Duration: t.now().Sub(start), Outcome: outcome, ErrorClass: class, argHash: hash, hasArgHash: true, TraceID: state.traceID}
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

const jsonMaxNestingDepth = 10000

func emptyResult(result *mcp.CallToolResult) bool {
	value := result.StructuredContent
	if raw, ok := value.(json.RawMessage); ok {
		empty, isNull := scanEmptyJSON(raw, false)
		if !isNull {
			return empty
		}
		value = nil
	}
	if value == nil && len(result.Content) == 1 {
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return false
		}
		empty, _ := scanEmptyJSON(text.Text, true)
		return empty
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

func scanEmptyJSON[B ~[]byte | ~string](data B, allowTrailing bool) (empty, isNull bool) {
	i := skipJSONWS(data, 0)
	if i >= len(data) {
		return false, false
	}
	switch data[i] {
	case '[':
		i = skipJSONWS(data, i+1)
		if i >= len(data) || data[i] != ']' {
			return false, false
		}
		i++
		if !allowTrailing && skipJSONWS(data, i) != len(data) {
			return false, false
		}
		return true, false
	case '{':
		end, hasCollection, ok := scanEmptyJSONObject(data, i+1)
		if !ok || !hasCollection {
			return false, false
		}
		if !allowTrailing && skipJSONWS(data, end) != len(data) {
			return false, false
		}
		return true, false
	case 'n':
		if !hasJSONPrefix(data, i, "null") {
			return false, false
		}
		if !allowTrailing && skipJSONWS(data, i+4) != len(data) {
			return false, false
		}
		return false, true
	default:
		return false, false
	}
}

func scanEmptyJSONObject[B ~[]byte | ~string](data B, i int) (end int, hasCollection, ok bool) {
	// depth counts open containers, root included, as encoding/json does for its limit.
	depth := 1
	inObjectStart := true
	for {
		i = skipJSONWS(data, i)
		if i >= len(data) {
			return 0, false, false
		}
		if inObjectStart {
			if data[i] == '}' {
				i++
				if depth == 1 {
					return i, hasCollection, true
				}
				depth--
				inObjectStart = false
				continue
			}
			inObjectStart = false
		} else {
			if data[i] == '}' {
				i++
				if depth == 1 {
					return i, hasCollection, true
				}
				depth--
				continue
			}
			if data[i] != ',' {
				return 0, false, false
			}
			i = skipJSONWS(data, i+1)
			if i >= len(data) {
				return 0, false, false
			}
		}
		if data[i] != '"' {
			return 0, false, false
		}
		i, ok = skipJSONString(data, i)
		if !ok {
			return 0, false, false
		}
		i = skipJSONWS(data, i)
		if i >= len(data) || data[i] != ':' {
			return 0, false, false
		}
		i = skipJSONWS(data, i+1)
		if i >= len(data) {
			return 0, false, false
		}
		switch data[i] {
		case '{':
			depth++
			if depth > jsonMaxNestingDepth {
				return 0, false, false
			}
			i++
			inObjectStart = true
		case '[':
			if depth+1 > jsonMaxNestingDepth {
				return 0, false, false
			}
			i = skipJSONWS(data, i+1)
			if i >= len(data) || data[i] != ']' {
				return 0, false, false
			}
			hasCollection = true
			i++
		default:
			i, ok = skipJSONScalar(data, i)
			if !ok {
				return 0, false, false
			}
		}
	}
}

func skipJSONWS[B ~[]byte | ~string](data B, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func skipJSONString[B ~[]byte | ~string](data B, i int) (int, bool) {
	i++
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return i + 1, true
		}
		if c < 0x20 {
			return 0, false
		}
		if c != '\\' {
			i++
			continue
		}
		i++
		if i >= len(data) {
			return 0, false
		}
		switch data[i] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i++
		case 'u':
			if i+4 >= len(data) || !isHexDigit(data[i+1]) || !isHexDigit(data[i+2]) || !isHexDigit(data[i+3]) || !isHexDigit(data[i+4]) {
				return 0, false
			}
			i += 5
		default:
			return 0, false
		}
	}
	return 0, false
}

func skipJSONScalar[B ~[]byte | ~string](data B, i int) (int, bool) {
	switch data[i] {
	case '"':
		return skipJSONString(data, i)
	case 't':
		if hasJSONPrefix(data, i, "true") {
			return i + 4, true
		}
		return 0, false
	case 'f':
		if hasJSONPrefix(data, i, "false") {
			return i + 5, true
		}
		return 0, false
	case 'n':
		if hasJSONPrefix(data, i, "null") {
			return i + 4, true
		}
		return 0, false
	default:
		return skipJSONNumber(data, i)
	}
}

func skipJSONNumber[B ~[]byte | ~string](data B, i int) (int, bool) {
	start := i
	if data[i] == '-' {
		i++
		if i >= len(data) {
			return 0, false
		}
	}
	intDigits := 0
	if data[i] == '0' {
		i++
		intDigits = 1
	} else if data[i] >= '1' && data[i] <= '9' {
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
			intDigits++
		}
	} else {
		return 0, false
	}
	if i < len(data) && data[i] == '.' {
		i++
		fracStart := i
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == fracStart {
			return 0, false
		}
	}
	hasExp := false
	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		hasExp = true
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		expStart := i
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, false
		}
	}
	// encoding/json rejects float64 overflows when decoding into any.
	if hasExp || intDigits >= 309 {
		if _, err := strconv.ParseFloat(string(data[start:i]), 64); err != nil {
			return 0, false
		}
	}
	return i, true
}

func hasJSONPrefix[B ~[]byte | ~string](data B, i int, prefix string) bool {
	if i+len(prefix) > len(data) {
		return false
	}
	for j := range len(prefix) {
		if data[i+j] != prefix[j] {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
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
		s = &sessionState{key: key, detector: newDetector(defaultWindow, defaultSignalCap), lastSeen: now}
		t.sessions[key] = s
		t.insertByLastSeen(s)
	} else {
		t.touchSession(s, now)
	}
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

func trackerKey(ctx context.Context, sessionID string) sessionKey {
	identity, _ := auth.CallerIdentityFromContext(ctx)
	return sessionKey{
		sessionHash: sha256.Sum256([]byte(sessionID)),
		identity:    identity,
	}
}

func retainedCallerString(value string) bool {
	return utf8.RuneCountInString(value) <= maxCallerRunes
}

func (t *Tracker) scheduleFlush(ctx context.Context, id sessionKey, s *sessionState, delay time.Duration) {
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
	for t.head != nil && now.Sub(t.head.lastSeen) > sessionTTL {
		t.removeSession(t.head.key, t.head)
	}
}
func (t *Tracker) evictOldest() {
	if t.head != nil {
		t.removeSession(t.head.key, t.head)
	}
}

func (t *Tracker) removeSession(id sessionKey, s *sessionState) {
	t.stopFlush(s)
	t.unlinkSession(s)
	delete(t.sessions, id)
}

func (t *Tracker) touchSession(s *sessionState, now time.Time) {
	s.lastSeen = now
	if s == t.tail && (s.prev == nil || !now.Before(s.prev.lastSeen)) {
		return
	}
	t.unlinkSession(s)
	t.insertByLastSeen(s)
}

func (t *Tracker) insertByLastSeen(s *sessionState) {
	if t.tail == nil || !s.lastSeen.Before(t.tail.lastSeen) {
		s.prev = t.tail
		if t.tail != nil {
			t.tail.next = s
		} else {
			t.head = s
		}
		t.tail = s
		return
	}
	after := t.tail
	for after.prev != nil && s.lastSeen.Before(after.prev.lastSeen) {
		after = after.prev
	}
	s.next = after
	s.prev = after.prev
	if after.prev != nil {
		after.prev.next = s
	} else {
		t.head = s
	}
	after.prev = s
}

func (t *Tracker) unlinkSession(s *sessionState) {
	if s.prev != nil {
		s.prev.next = s.next
	} else {
		t.head = s.next
	}
	if s.next != nil {
		s.next.prev = s.prev
	} else {
		t.tail = s.prev
	}
	s.prev = nil
	s.next = nil
}

func (t *Tracker) stopFlush(s *sessionState) {
	if s.flushTimer == nil {
		return
	}
	s.flushTimer.Stop()
	s.flushTimer = nil
}
