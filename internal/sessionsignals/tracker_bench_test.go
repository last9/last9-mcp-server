package sessionsignals

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apisignals "last9-mcp/internal/last9api/sessionsignals"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func makeLargeNonEmptyJSON(targetBytes int) string {
	var b strings.Builder
	b.Grow(targetBytes + 256)
	b.WriteString(`{"meta":{"source":"bench"},"items":[`)
	row := `{"ts":"2026-12-25T00:00:00Z","service":"api","level":"info","message":"request handled ok","trace_id":"0102030405060708090a0b0c0d0e0f10"}`
	first := true
	for b.Len() < targetBytes {
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.WriteString(row)
	}
	b.WriteString(`]}`)
	return b.String()
}

func makeLargeEmptyJSON(targetBytes int) string {
	var b strings.Builder
	b.Grow(targetBytes + 256)
	b.WriteString(`{"meta":"`)
	pad := targetBytes - 64
	if pad < 0 {
		pad = 0
	}
	b.WriteString(strings.Repeat("a", pad))
	b.WriteString(`","nested":{"a":[],"b":{},"c":null},"items":[]}`)
	return b.String()
}

func BenchmarkTrackerMiddlewareLargeResult(b *testing.B) {
	cases := []struct {
		name string
		text string
	}{
		{name: "non_empty_1MiB", text: makeLargeNonEmptyJSON(1 << 20)},
		{name: "empty_1MiB", text: makeLargeEmptyJSON(1 << 20)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			tracker := NewTracker("bench", func(context.Context, apisignals.Input) error { return nil })
			res := &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: tc.text}},
			}
			handler := tracker.Middleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return res, nil
			})
			sessionID := utils.NewClientSessionID(mcp.Implementation{Name: "bench", Version: "1"}, false, "")
			ctx := auth.WithCallerIdentity(utils.WithClientSession(context.Background(), sessionID), "bench-user")
			req := &mcp.CallToolRequest{
				Params: &mcp.CallToolParamsRaw{
					Name:      "get_logs",
					Arguments: json.RawMessage(`{"query":"service:api"}`),
				},
			}
			b.SetBytes(int64(len(tc.text)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := handler(ctx, "tools/call", req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkTrackerRecordContended(b *testing.B) {
	tracker := NewTracker("bench", func(context.Context, apisignals.Input) error { return nil })
	sessionIDs := make([]string, maxSessions)
	ctxs := make([]context.Context, maxSessions)
	base := time.Now()
	for i := range maxSessions {
		id := fmt.Sprintf("bench-session-%04d", i)
		sessionIDs[i] = id
		ctxs[i] = auth.WithCallerIdentity(utils.WithClientSession(context.Background(), id), "bench-user")
		for j := range defaultWindow {
			tracker.record(ctxs[i], id, nil, Call{
				ToolName:   "get_logs",
				StartTime:  base.Add(time.Duration(j) * time.Millisecond),
				Duration:   time.Millisecond,
				Outcome:    OutcomeOK,
				ErrorClass: ErrorClassNone,
				TraceID:    "01020300000000000000000000000000",
			})
		}
	}
	call := Call{
		ToolName:   "get_logs",
		StartTime:  base,
		Duration:   time.Millisecond,
		Outcome:    OutcomeOK,
		ErrorClass: ErrorClassNone,
		TraceID:    "01020300000000000000000000000000",
	}
	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := seq.Add(1)
			idx := int(n % maxSessions)
			if n&1 == 0 {
				tracker.record(ctxs[idx], sessionIDs[idx], nil, call)
			} else {
				_ = tracker.Receipt(ctxs[idx], "get_logs")
			}
		}
	})
}
