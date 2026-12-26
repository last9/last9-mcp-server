package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCodeModeBuildEntryPreparesOnceViaCallPrepared(t *testing.T) {
	const toolName = "get_prepare_once_test"
	var checkCalls atomic.Int32
	previousCheck, hadPrevious := argumentChecks[toolName]
	argumentChecks[toolName] = func(raw json.RawMessage, _ func(string) bool) (json.RawMessage, error) {
		checkCalls.Add(1)
		return raw, nil
	}
	t.Cleanup(func() {
		if hadPrevious {
			argumentChecks[toolName] = previousCheck
		} else {
			delete(argumentChecks, toolName)
		}
	})

	type testArgs struct {
		Env   string `json:"env"`
		Limit int    `json:"limit"`
	}
	var gotArgs testArgs
	var gotRaw json.RawMessage
	handler := func(_ context.Context, req *mcp.CallToolRequest, args testArgs) (*mcp.CallToolResult, any, error) {
		gotArgs = args
		gotRaw = req.Params.Arguments
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil, nil
	}
	tool := &mcp.Tool{
		Name: toolName,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"env":   map[string]any{"type": "string"},
				"limit": map[string]any{"type": "integer"},
			},
			"required":             []any{"env", "limit"},
			"additionalProperties": false,
		},
	}
	entry, err := buildCodeModeEntry(tool, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}

	prepared, err := entry.PrepareCall(map[string]any{"environment": "prod", "limit": "25"})
	if err != nil {
		t.Fatalf("PrepareCall: %v", err)
	}
	res, err := entry.CallPrepared(context.Background(), prepared)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("CallPrepared: err=%v res=%+v", err, res)
	}
	if checkCalls.Load() != 1 {
		t.Fatalf("argument check calls = %d, want 1", checkCalls.Load())
	}
	if gotArgs.Env != "prod" || gotArgs.Limit != 25 || len(gotRaw) == 0 {
		t.Fatalf("handler received args=%+v raw=%s, want env=prod limit=25", gotArgs, gotRaw)
	}

	// Direct entry.Call must still validate and prepare once.
	res, err = entry.Call(context.Background(), map[string]any{"env": "prod", "limit": "10"})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("Call: err=%v res=%+v", err, res)
	}
	if checkCalls.Load() != 2 {
		t.Fatalf("argument check calls after direct Call = %d, want 2", checkCalls.Load())
	}
}
