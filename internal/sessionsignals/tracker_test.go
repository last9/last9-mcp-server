package sessionsignals

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"
)

func withTestCaller(ctx context.Context, token string) context.Context {
	return auth.WithCallerIdentity(ctx, token)
}

func TestTrackerSeparatesUsersSharingSessionID(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true}, nil
	})
	session := utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, ""))
	call := func(token string) {
		t.Helper()
		ctx := auth.WithCallerIdentity(auth.WithRequestToken(session, token), token)
		req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{}`)}}
		if _, err := handler(ctx, "tools/call", req); err != nil {
			t.Fatal(err)
		}
	}

	call("user-a")
	call("user-a")
	call("user-b")
	select {
	case report := <-reports:
		t.Fatalf("shared session combined users into report: %+v", report.Signals)
	case <-time.After(100 * time.Millisecond):
	}
	call("user-a")

	select {
	case report := <-reports:
		if len(report.Signals) != 1 || report.Signals[0].Signal != SignalRepeatedToolError || report.Signals[0].Count != 3 {
			t.Fatalf("signals = %+v, want three user-a errors", report.Signals)
		}
	case <-time.After(time.Second):
		t.Fatal("user-a signal was not reported")
	}
}

func TestTrackerSkipsCallsWithoutCallerIdentity(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error { reports <- in; return nil })
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true}, nil
	})
	ctx := utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, ""))
	for range 3 {
		req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{}`)}}
		if _, err := handler(ctx, "tools/call", req); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case report := <-reports:
		t.Fatalf("call without caller identity produced report: %+v", report)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestClassifyServicePerformanceDetailsRequiresWholeResultEmpty(t *testing.T) {
	tests := []struct {
		name       string
		throughput []apm.TimeSeries
		want       string
	}{
		{name: "useful throughput with other empty arrays", throughput: []apm.TimeSeries{{}}, want: OutcomeOK},
		{name: "all result arrays empty", want: OutcomeEmpty},
	}

	for _, tt := range tests {
		for _, wireShape := range []string{"decoded", "raw JSON"} {
			t.Run(tt.name+"/"+wireShape, func(t *testing.T) {
				details := apm.ServicePerformanceDetails{
					Throughput:    tt.throughput,
					ErrorRate:     []apm.TimeSeries{},
					ErrorPercent:  []apm.TimeSeries{},
					ResponseTimes: []apm.TimeSeries{},
					ApdexScore:    []apm.TimeSeries{},
					Availability:  []apm.TimeSeries{},
					TopErrors:     []map[string]int64{},
				}
				details.TopOperations.ByResponseTime = []map[string]float64{}
				details.TopOperations.ByErrorRate = []map[string]int64{}
				raw, err := json.Marshal(details)
				if err != nil {
					t.Fatal(err)
				}
				var structured any = json.RawMessage(raw)
				if wireShape == "decoded" {
					if err := json.Unmarshal(raw, &structured); err != nil {
						t.Fatal(err)
					}
				}

				got, _ := classify(&mcp.CallToolResult{StructuredContent: structured}, nil, true)
				if got != tt.want {
					t.Fatalf("classify() = %q, want %q; result = %s", got, tt.want, raw)
				}
			})
		}
	}
}

type fakeScheduledTimer struct {
	active *int
}

func (t *fakeScheduledTimer) Stop() bool {
	if t.active == nil {
		return false
	}
	*t.active--
	t.active = nil
	return true
}

type heldScheduledTimer struct {
	f       func()
	started chan struct{}
	release chan struct{}
	done    chan struct{}
}

func newHeldScheduledTimer(f func()) *heldScheduledTimer {
	return &heldScheduledTimer{f: f, started: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{})}
}

func (t *heldScheduledTimer) Stop() bool {
	select {
	case <-t.started:
		return false
	default:
		return true
	}
}

func (t *heldScheduledTimer) fire() {
	go func() {
		close(t.started)
		<-t.release
		t.f()
		close(t.done)
	}()
}

func TestTrackerReceiptUsesLatestReliableMatchingCallInSession(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "raw-output-sentinel"}}}, nil
	})
	session := utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, "")
	ctx := withTestCaller(utils.WithClientSession(context.Background(), session), "user-a")
	ctx = auth.WithRequestToken(ctx, "user-a")
	ctx = trace.ContextWithSpanContext(ctx, trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1, 2, 3}, SpanID: trace.SpanID{1}, TraceFlags: trace.FlagsSampled,
	}))
	for _, tool := range []string{"get_logs", "get_traces", "get_logs"} {
		req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: tool, Arguments: json.RawMessage(`{"secret":"raw-argument-sentinel"}`)}}
		if _, err := handler(ctx, "tools/call", req); err != nil {
			t.Fatal(err)
		}
	}

	receipt := tracker.Receipt(ctx, "get_logs")
	if receipt == nil {
		t.Fatal("Receipt() = nil, want matching call")
	}
	if receipt.ToolName != "get_logs" || receipt.TraceID != "01020300000000000000000000000000" || receipt.ErrorClass != ErrorClassTool || receipt.DurationMS < 0 {
		t.Fatalf("Receipt() = %+v", receipt)
	}
	raw, _ := json.Marshal(receipt)
	for _, forbidden := range []string{"raw-argument-sentinel", "raw-output-sentinel"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("receipt contains %q: %s", forbidden, raw)
		}
	}
	if got := tracker.Receipt(ctx, "get_metrics"); got != nil {
		t.Fatalf("unrelated receipt = %+v, want nil", got)
	}
	otherUser := withTestCaller(auth.WithRequestToken(utils.WithClientSession(context.Background(), session), "user-b"), "user-b")
	if got := tracker.Receipt(otherUser, "get_logs"); got != nil {
		t.Fatalf("other-user receipt = %+v, want nil", got)
	}
	other := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, "")), "user-a")
	if got := tracker.Receipt(other, "get_logs"); got != nil {
		t.Fatalf("other-session receipt = %+v, want nil", got)
	}
}

func TestTrackerReceiptOmitsCallWithoutReliableTrace(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	handler := tracker.Middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	ctx := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, "")), "user-a")
	if _, err := handler(ctx, "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	if got := tracker.Receipt(ctx, "get_logs"); got != nil {
		t.Fatalf("Receipt() = %+v, want nil", got)
	}
}

func TestTrackerPayloadExcludesArgumentsOutputsAndErrors(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error { reports <- in; return nil })
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "output-sentinel"}}}, nil
	})
	ctx := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client", Version: "1"}, false, "")), "user-a")
	for i := 0; i < 3; i++ {
		req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{"query":"argument-sentinel"}`)}}
		if _, err := handler(ctx, "tools/call", req); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case report := <-reports:
		raw, _ := json.Marshal(report)
		for _, sentinel := range []string{"argument-sentinel", "output-sentinel"} {
			if strings.Contains(string(raw), sentinel) {
				t.Fatalf("payload contains %q: %s", sentinel, raw)
			}
		}
	case <-time.After(time.Second):
		t.Fatal("signal was not reported")
	}
}

func TestFailingSenderDoesNotDelayOrChangeResult(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { time.Sleep(time.Second); return errors.New("down") })
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true}, nil
	})
	ctx := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, "")), "user-a")
	start := time.Now()
	var result mcp.Result
	for i := 0; i < 3; i++ {
		result, _ = handler(ctx, "tools/call", &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "tool", Arguments: json.RawMessage(`{}`)}})
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("tool calls delayed by %s", elapsed)
	}
	if got := result.(*mcp.CallToolResult); !got.IsError {
		t.Fatal("tool result changed")
	}
}

func TestTrackerBoundsDeliveriesAcrossSessionChurn(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSender := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSender)
	var started atomic.Int32
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error {
		started.Add(1)
		<-release
		return nil
	})

	start := time.Now()
	for i := 0; i < maxSessions+100; i++ {
		tracker.record(context.Background(), fmt.Sprintf("session-%d", i), nil, Call{
			ToolName: "get_logs", StartTime: start.Add(time.Duration(i) * time.Microsecond),
			Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline,
		})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("session churn blocked for %s", elapsed)
	}
	deadline := time.Now().Add(time.Second)
	for started.Load() < maxConcurrentDeliveries && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := started.Load(); got > maxConcurrentDeliveries {
		t.Fatalf("concurrent deliveries = %d, want at most %d", got, maxConcurrentDeliveries)
	}
	if got := tracker.droppedDeliveries.Load(); got == 0 {
		t.Fatal("dropped deliveries = 0, want saturation to be counted")
	}

	releaseSender()
	deadline = time.Now().Add(time.Second)
	for len(deliverySlots) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := len(deliverySlots); got != 0 {
		t.Fatalf("occupied delivery slots after release = %d, want 0", got)
	}
	beforeRecovery := started.Load()
	tracker.record(context.Background(), "recovered", nil, Call{
		ToolName: "get_logs", StartTime: start.Add(time.Hour), Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline,
	})
	deadline = time.Now().Add(time.Second)
	for started.Load() <= beforeRecovery && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := started.Load(); got != beforeRecovery+1 {
		t.Fatalf("deliveries after recovery = %d, want %d", got, beforeRecovery+1)
	}
}

func TestTrackerRateLimitsFromDrainTime(t *testing.T) {
	now := time.Unix(180, 0)
	var scheduledAt time.Time
	reports := make(chan apisignals.Input, 2)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	tracker.now = func() time.Time { return now }
	tracker.afterFunc = func(delay time.Duration, _ func()) scheduledTimer {
		scheduledAt = now.Add(delay)
		return &fakeScheduledTimer{}
	}

	tracker.record(context.Background(), "session", nil, Call{
		ToolName: "get_logs", StartTime: time.Unix(0, 0), Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline,
	})
	<-reports
	now = time.Unix(181, 0)
	tracker.record(context.Background(), "session", nil, Call{
		ToolName: "get_traces", StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline,
	})
	if want := time.Unix(240, 0); !scheduledAt.Equal(want) {
		t.Fatalf("next report scheduled at %s, want %s", scheduledAt, want)
	}
	select {
	case report := <-reports:
		t.Fatalf("second report sent before rate limit: %+v", report.Signals)
	default:
	}
}

func TestTrackerFlushesRateLimitedSignalsWithoutAnotherCall(t *testing.T) {
	now := time.Unix(1, 0)
	var scheduledAt time.Time
	var scheduled func()
	reports := make(chan apisignals.Input, 2)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	tracker.now = func() time.Time { return now }
	tracker.afterFunc = func(delay time.Duration, f func()) scheduledTimer {
		scheduledAt = now.Add(delay)
		scheduled = f
		return &fakeScheduledTimer{}
	}
	ctx := context.Background()

	tracker.record(ctx, "session", nil, Call{ToolName: "get_logs", StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline})
	if got := (<-reports).Signals[0].ToolName; got != "get_logs" {
		t.Fatalf("first report tool = %q, want get_logs", got)
	}
	now = now.Add(time.Second)
	tracker.record(ctx, "session", nil, Call{ToolName: "get_traces", StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline})
	if scheduled == nil {
		t.Fatal("rate-limited signal did not schedule a flush")
	}

	now = scheduledAt
	scheduled()
	if got := (<-reports).Signals[0].ToolName; got != "get_traces" {
		t.Fatalf("flushed report tool = %q, want get_traces", got)
	}
	now = now.Add(sessionTTL + time.Second)
	tracker.expire(now)
	if len(tracker.sessions) != 0 {
		t.Fatalf("sessions = %d after expiry, want 0", len(tracker.sessions))
	}
}

func TestTrackerReplacesStartedFlushAfterDirectDrain(t *testing.T) {
	now := time.Unix(1, 0)
	var timers []*heldScheduledTimer
	reports := make(chan apisignals.Input, 4)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	tracker.now = func() time.Time { return now }
	tracker.afterFunc = func(_ time.Duration, f func()) scheduledTimer {
		timer := newHeldScheduledTimer(f)
		timers = append(timers, timer)
		return timer
	}
	recordDeadline := func(tool string) {
		tracker.record(context.Background(), "session", nil, Call{ToolName: tool, StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline})
	}

	recordDeadline("first")
	<-reports
	now = now.Add(time.Second)
	recordDeadline("queued")
	if len(timers) != 1 {
		t.Fatalf("scheduled timers = %d, want 1", len(timers))
	}

	now = time.Unix(1, 0).Add(reportInterval)
	timers[0].fire()
	<-timers[0].started
	recordDeadline("direct-drain")
	<-reports

	now = now.Add(time.Second)
	recordDeadline("fresh")
	if len(timers) != 2 {
		t.Fatalf("scheduled timers after direct drain = %d, want 2", len(timers))
	}
	close(timers[0].release)
	<-timers[0].done
	select {
	case report := <-reports:
		t.Fatalf("stale timer sent fresh signal at t=61s: %+v", report.Signals)
	default:
	}

	now = time.Unix(1, 0).Add(2 * reportInterval)
	timers[1].fire()
	close(timers[1].release)
	<-timers[1].done
	if report := <-reports; len(report.Signals) != 1 || report.Signals[0].ToolName != "fresh" {
		t.Fatalf("report at t=120s = %+v, want fresh signal", report.Signals)
	}
}

func TestTrackerExpiresInactiveSessions(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	tracker.sessions["old"] = &sessionState{lastSeen: time.Unix(1, 0)}
	tracker.expire(time.Unix(1, 0).Add(sessionTTL + time.Second))
	if len(tracker.sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(tracker.sessions))
	}
}

func TestTrackerBoundsScheduledFlushesAtSessionCapacity(t *testing.T) {
	now := time.Unix(1, 0)
	activeTimers := 0
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	tracker.now = func() time.Time { return now }
	tracker.afterFunc = func(time.Duration, func()) scheduledTimer {
		activeTimers++
		return &fakeScheduledTimer{active: &activeTimers}
	}

	for i := 0; i <= maxSessions; i++ {
		id := fmt.Sprintf("session-%d", i)
		tracker.record(context.Background(), id, nil, Call{ToolName: "get_logs", StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline})
		tracker.record(context.Background(), id, nil, Call{ToolName: "get_traces", StartTime: now, Outcome: OutcomeDeadline, ErrorClass: ErrorClassDeadline})
		now = now.Add(time.Microsecond)
	}

	if activeTimers > maxSessions {
		t.Fatalf("active deferred flushes = %d, want at most %d", activeTimers, maxSessions)
	}
	now = now.Add(sessionTTL + time.Second)
	tracker.expire(now)
	if activeTimers != 0 {
		t.Fatalf("active deferred flushes after expiry = %d, want 0", activeTimers)
	}
}

func TestTrackerBoundsSessionKeysAtCapacity(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	handler := tracker.Middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "tool", Arguments: json.RawMessage(`{}`)}}

	for i := 0; i < maxSessions; i++ {
		payload := fmt.Sprintf(`{"name":%q,"version":"%d"}`, strings.Repeat("x", 4096), i)
		issued := utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false, "")
		prefix, _, _ := strings.Cut(issued, ".")
		id := prefix + "." + base64.RawURLEncoding.EncodeToString([]byte(payload))
		ctx := withTestCaller(utils.WithClientSession(context.Background(), id), "user-a")
		if _, err := handler(ctx, "tools/call", req); err != nil {
			t.Fatal(err)
		}
	}

	if got := len(tracker.sessions); got != maxSessions {
		t.Fatalf("sessions = %d, want %d", got, maxSessions)
	}
	for id := range tracker.sessions {
		if got, want := len(id), sha256.Size*4; got != want {
			t.Fatalf("retained session key length = %d, want %d", got, want)
		}
	}
}

func TestTrackerRejectsOversizedCallerStringsBeforeRetention(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error {
		reports <- in
		return nil
	})
	handler := tracker.Middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{IsError: true}, nil
	})
	largeName := strings.Repeat("x", 64<<10)
	largeNames := make([]string, defaultWindow)
	for i := range largeNames {
		largeNames[i] = largeName + fmt.Sprint(i)
	}

	for i := 0; i < maxSessions; i++ {
		ctx := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client", Version: fmt.Sprint(i)}, false, "")), "user-a")
		for _, toolName := range largeNames {
			req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: toolName, Arguments: json.RawMessage(`{}`)}}
			if _, err := handler(ctx, "tools/call", req); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := len(tracker.sessions); got != 0 {
		t.Fatalf("sessions after oversized tool names = %d, want 0", got)
	}
	select {
	case report := <-reports:
		t.Fatalf("oversized tool name produced pending signal: %+v", report)
	default:
	}

	ctx := withTestCaller(utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client", Version: "1"}, false, "")), "user-a")
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs", Arguments: json.RawMessage(`{}`)}}
	if _, err := handler(ctx, "tools/call", req); err != nil {
		t.Fatal(err)
	}
	req.Params.Meta = mcp.Meta{mcp.MetaKeyClientInfo: map[string]any{"name": largeName, "version": largeName}}
	if _, err := handler(ctx, "tools/call", req); err != nil {
		t.Fatal(err)
	}
	if got := len(tracker.sessions); got != 1 {
		t.Fatalf("sessions after registered tool = %d, want 1", got)
	}
	for _, session := range tracker.sessions {
		if session.detector.calls[0].ToolName != "get_logs" {
			t.Fatalf("retained tool name = %q, want get_logs", session.detector.calls[0].ToolName)
		}
		if session.clientName != "client" || session.clientVersion != "1" {
			t.Fatalf("retained client = %q/%q, want bounded session metadata", session.clientName, session.clientVersion)
		}
	}
}
