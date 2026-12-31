package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func BenchmarkMemoryTaskStoreGetFull(b *testing.B) {
	store := newMemoryTaskStore(maxStoredTasks, time.Now)
	ids := make([]string, maxStoredTasks)
	now := time.Now()
	for i := range maxStoredTasks {
		id := fmt.Sprintf("task-%04d", i)
		ids[i] = id
		if err := store.Create(TaskRecord{
			ID:        id,
			OwnerKey:  "owner",
			ToolName:  "get_logs",
			Status:    taskStatusWorking,
			CreatedAt: now,
			TTL:       defaultTaskTTL,
		}); err != nil {
			b.Fatal(err)
		}
	}
	var seq atomic.Uint64
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			idx := int(seq.Add(1) % maxStoredTasks)
			if _, ok := store.Get(ids[idx], "owner"); !ok {
				b.Fatalf("missing task %s", ids[idx])
			}
		}
	})
}

func BenchmarkRunAdaptiveFastTool(b *testing.B) {
	store := newMemoryTaskStore(maxStoredTasks, time.Now)
	res := &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: "ok"}},
	}
	dispatcher := taskDispatcher{
		opts: tasksOptions{
			Store:             store,
			AdaptiveThreshold: defaultAdaptiveThreshold,
			TaskTimeout:       30 * time.Second,
			PollInterval:      defaultTaskPollInterval,
			TTL:               defaultTaskTTL,
		},
		next: func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return res, nil
		},
	}
	ctx := auth.WithRequestToken(context.Background(), "bench-bearer-token")
	call := &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{
			Name: "get_current_time",
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := dispatcher.runAdaptive(ctx, call, auth.ServerOwner); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDestructiveConfirmationIssue_Full(b *testing.B) {
	store := newDestructiveConfirmationStore()
	states := make([]string, maxDestructiveConfirmations+1)
	for i := range states {
		states[i] = fmt.Sprintf("nonce-%04d.mac-%04d", i, i)
	}
	base := time.Now()
	for i := range maxDestructiveConfirmations {
		store.issue(states[i], base.Add(time.Duration(i)))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		idx := (maxDestructiveConfirmations + i) % len(states)
		store.issue(states[idx], base.Add(time.Duration(maxDestructiveConfirmations+i)))
	}
}
