package sessionsignals

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestTrackerPayloadExcludesArgumentsOutputsAndErrors(t *testing.T) {
	reports := make(chan apisignals.Input, 1)
	tracker := NewTracker("server", func(_ context.Context, in apisignals.Input) error { reports <- in; return nil })
	handler := tracker.Middleware(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		MarkHandled(ctx)
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "output-sentinel"}}}, nil
	})
	ctx := utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client", Version: "1"}, false))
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
	ctx := utils.WithClientSession(context.Background(), utils.NewClientSessionID(mcp.Implementation{Name: "client"}, false))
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

func TestTrackerExpiresInactiveSessions(t *testing.T) {
	tracker := NewTracker("server", func(context.Context, apisignals.Input) error { return nil })
	tracker.sessions["old"] = &sessionState{lastSeen: time.Unix(1, 0)}
	tracker.expire(time.Unix(1, 0).Add(sessionTTL + time.Second))
	if len(tracker.sessions) != 0 {
		t.Fatalf("sessions = %d, want 0", len(tracker.sessions))
	}
}
