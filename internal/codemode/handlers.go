package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SearchToolsArgs configures search_tools lookups in code mode.
type SearchToolsArgs struct {
	Query         string            `json:"query,omitempty" jsonschema:"Keyword or exact tool name to search for (e.g. 'logs', 'prometheus', 'get_traces'). Omit or pass empty string to list available read-only tools in name order, up to limit."`
	Limit         int               `json:"limit,omitempty" jsonschema:"Maximum number of matching tools to return (1-500, default 10)."`
	IncludeSchema bool              `json:"include_schema,omitempty" jsonschema:"Legacy shortcut for detail_level=full. Ignored when detail_level is supplied."`
	DetailLevel   SearchDetailLevel `json:"detail_level,omitempty" jsonschema:"Detail to return: names, signatures, or full. Defaults to signatures for searches and full for an exact name. Prefer this over include_schema when both are supplied."`
}

// ExecuteCodeArgs holds the JavaScript snippet to run in execute_code.
type ExecuteCodeArgs struct {
	Code string `json:"code" jsonschema:"JavaScript snippet to run in the Last9 code-mode sandbox. Call read-only tools via last9.<tool_name>(args) or last9.parallel(...), and return or console.log the distilled result."`
}

// NewSearchToolsHandler builds the MCP handler for search_tools.
func NewSearchToolsHandler(reg *Registry) mcp.ToolHandlerFor[SearchToolsArgs, any] {
	return func(_ context.Context, _ *mcp.CallToolRequest, args SearchToolsArgs) (*mcp.CallToolResult, any, error) {
		detail := args.DetailLevel
		if detail == searchDetailDefault && args.IncludeSchema {
			detail = SearchDetailFull
		}
		if detail != searchDetailDefault && detail != SearchDetailNames && detail != SearchDetailSignatures && detail != SearchDetailFull {
			return nil, nil, fmt.Errorf("detail_level must be one of names, signatures, or full")
		}
		results := reg.Search(args.Query, args.Limit, detail)
		payload := map[string]any{
			"total_available": reg.Len(),
			"matches":         results,
		}
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal search_tools result: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
		}, nil, nil
	}
}

// NewExecuteCodeHandler builds the MCP handler for execute_code.
func NewExecuteCodeHandler(exec *Executor) mcp.ToolHandlerFor[ExecuteCodeArgs, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, args ExecuteCodeArgs) (*mcp.CallToolResult, any, error) {
		if req != nil && req.Params != nil {
			ctx = withRequestMeta(ctx, req.Params.Meta)
		}
		res, err := exec.Run(ctx, args.Code)
		text := formatExecuteCodeResponse(res, err, exec.limits.MaxOutputBytes)
		structured := map[string]any{"calls": []CallRecord{}}
		if res != nil && len(res.Calls) > 0 {
			structured["calls"] = res.Calls
		}
		result := &mcp.CallToolResult{
			IsError:           err != nil,
			Content:           []mcp.Content{&mcp.TextContent{Text: text}},
			StructuredContent: structured,
		}
		if errors.Is(err, errExecutionTimeout) {
			// Keeps the call trace: the tool-call deadline would otherwise
			// replace this result with generic text.
			result.Meta = mcp.Meta{utils.GuidanceCauseMetaKey: utils.GuidanceCauseTimeout}
		}
		return result, nil, nil
	}
}

func formatExecuteCodeResponse(res *RunResult, runErr error, maxBytes int) string {
	if runErr != nil {
		text := runErr.Error()
		if res != nil && len(res.Calls) > 0 {
			text += "\n\n" + formatCallSummary(res.Calls)
		}
		text, _ = boundOutput(text, maxBytes, "error")
		return text
	}
	text := res.Output
	if text == "" {
		text = "(no output; return a value or call console.log(...) to emit results)"
	}
	if len(res.Calls) > 0 {
		text += "\n\n" + formatCallSummary(res.Calls)
	}
	text, _ = boundOutput(text, maxBytes, "output")
	return text
}

type requestMetaKey struct{}

func withRequestMeta(ctx context.Context, meta mcp.Meta) context.Context {
	copyMeta := make(mcp.Meta, len(meta))
	for key, value := range meta {
		copyMeta[key] = value
	}
	return context.WithValue(ctx, requestMetaKey{}, copyMeta)
}

// RequestMeta returns a copy of metadata supplied to the outer execute_code call.
func RequestMeta(ctx context.Context) mcp.Meta {
	meta, _ := ctx.Value(requestMetaKey{}).(mcp.Meta)
	copyMeta := make(mcp.Meta, len(meta))
	for key, value := range meta {
		copyMeta[key] = value
	}
	return copyMeta
}

func formatCallSummary(calls []CallRecord) string {
	var parts []string
	for _, c := range calls {
		status := "ok"
		if c.IsError {
			status = "err"
		}
		parts = append(parts, fmt.Sprintf("%s(%dms,%s)", c.Tool, c.DurationMs, status))
	}
	return fmt.Sprintf("[code_mode: %d tool call(s): %s]", len(calls), strings.Join(parts, ", "))
}
