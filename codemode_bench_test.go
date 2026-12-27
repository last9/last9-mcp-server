package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type benchToolArgs struct {
	ServiceName     string `json:"service_name"`
	Env             string `json:"env,omitempty"`
	LookbackMinutes int    `json:"lookback_minutes,omitempty"`
	Limit           int    `json:"limit,omitempty"`
}

func BenchmarkCodeModePrepareAndCall(b *testing.B) {
	handler := func(_ context.Context, _ *mcp.CallToolRequest, args benchToolArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}},
		}, map[string]any{"service": args.ServiceName, "env": args.Env, "limit": args.Limit}, nil
	}
	tool := &mcp.Tool{
		Name: "get_service_logs",
		InputSchema: map[string]any{
			"type":     "object",
			"required": []any{"service_name"},
			"properties": map[string]any{
				"service_name":     map[string]any{"type": "string"},
				"env":              map[string]any{"type": "string"},
				"lookback_minutes": map[string]any{"type": "integer"},
				"limit":            map[string]any{"type": "integer"},
			},
			"additionalProperties": false,
		},
	}
	entry, err := buildCodeModeEntry(tool, handler, func(string) bool { return true })
	if err != nil {
		b.Fatal(err)
	}
	args := map[string]any{
		"service_name":     "checkout-api",
		"environment":      "prod",
		"lookback_minutes": "60",
		"limit":            "50",
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		prepared, err := entry.PrepareCall(args)
		if err != nil {
			b.Fatal(err)
		}
		res, err := entry.CallPrepared(ctx, prepared)
		if err != nil || res == nil || res.IsError {
			b.Fatalf("call failed: err=%v res=%+v", err, res)
		}
	}
}
