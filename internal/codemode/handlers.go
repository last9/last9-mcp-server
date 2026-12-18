package codemode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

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

type ExecuteCodeEvidence struct {
	Version         string       `json:"version"`
	Output          string       `json:"output"`
	OutputTruncated bool         `json:"output_truncated,omitempty"`
	Calls           []CallRecord `json:"calls"`
	CallsTruncated  bool         `json:"calls_truncated,omitempty"`
}

func ExecuteCodeOutputSchema() map[string]any {
	link := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"label": map[string]any{"type": "string"},
			"url":   map[string]any{"type": "string"},
		},
		"required":             []string{"label", "url"},
		"additionalProperties": false,
	}
	call := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"sequence":    map[string]any{"type": "integer"},
			"tool":        map[string]any{"type": "string"},
			"arguments":   map[string]any{"type": "object"},
			"executed":    map[string]any{"type": "boolean"},
			"duration_ms": map[string]any{"type": "integer"},
			"is_error":    map[string]any{"type": "boolean"},
			"evidence": map[string]any{"type": []string{
				"object", "array", "string", "number", "boolean", "null",
			}},
			"evidence_truncated": map[string]any{"type": "boolean"},
			"reference_url":      map[string]any{"type": "string"},
			"links":              map[string]any{"type": "array", "items": link},
		},
		"required":             []string{"sequence", "tool", "arguments", "executed", "duration_ms"},
		"additionalProperties": false,
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"version":          map[string]any{"type": "string"},
			"output":           map[string]any{"type": "string"},
			"output_truncated": map[string]any{"type": "boolean"},
			"calls":            map[string]any{"type": "array", "items": call},
			"calls_truncated":  map[string]any{"type": "boolean"},
		},
		"required":             []string{"version", "output", "calls"},
		"additionalProperties": false,
	}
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
		var meta mcp.Meta
		if req != nil && req.Params != nil {
			meta = req.Params.Meta
		}
		ctx = withRequestMeta(ctx, meta)
		res, err := exec.Run(ctx, args.Code)
		fallback := formatExecuteCodeResponse(res, err, exec.limits.MaxOutputBytes)
		evidence := executeCodeEvidence(res, fallback, err != nil)
		structured, _, marshalErr := boundExecuteCodeEvidence(evidence, exec.limits.MaxOutputBytes)
		if marshalErr != nil {
			return nil, nil, fmt.Errorf("marshal execute_code result: %w", marshalErr)
		}
		_, text, marshalErr := boundExecuteCodeEvidence(withoutSuccessfulCallEvidence(evidence), exec.limits.MaxOutputBytes)
		if marshalErr != nil {
			return nil, nil, fmt.Errorf("marshal execute_code result: %w", marshalErr)
		}
		result := &mcp.CallToolResult{
			Meta:              buildExecuteCodeMeta(err, res),
			IsError:           err != nil,
			Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
			StructuredContent: structured,
		}
		return result, nil, nil
	}
}

func withoutSuccessfulCallEvidence(evidence ExecuteCodeEvidence) ExecuteCodeEvidence {
	calls := make([]CallRecord, len(evidence.Calls))
	for i, call := range evidence.Calls {
		if !call.IsError && call.Executed {
			call.Evidence = nil
			call.EvidenceTruncated = false
		}
		calls[i] = call
	}
	evidence.Calls = calls
	return evidence
}

func boundExecuteCodeEvidence(evidence ExecuteCodeEvidence, maxBytes int) (ExecuteCodeEvidence, []byte, error) {
	calls := make([]CallRecord, len(evidence.Calls))
	copy(calls, evidence.Calls)
	evidence.Calls = calls
	encoded, err := json.Marshal(evidence)
	if err != nil || len(encoded) <= maxBytes {
		return evidence, encoded, err
	}
	for i := len(evidence.Calls) - 1; i >= 0 && len(encoded) > maxBytes; i-- {
		call := &evidence.Calls[i]
		if call.Evidence != nil {
			call.Evidence = "[evidence truncated to fit response]"
			call.EvidenceTruncated = true
			encoded, err = json.Marshal(evidence)
			if err != nil {
				return evidence, nil, err
			}
		}
		if len(encoded) > maxBytes && len(call.Arguments) > 0 {
			call.Arguments = map[string]any{"_truncated": true}
			encoded, err = json.Marshal(evidence)
			if err != nil {
				return evidence, nil, err
			}
		}
	}
	for len(encoded) > maxBytes && evidence.Output != "" {
		target := len(evidence.Output) - (len(encoded) - maxBytes) - 1
		evidence.Output = trimExecuteCodeOutput(evidence.Output, target, maxBytes)
		evidence.OutputTruncated = true
		encoded, err = json.Marshal(evidence)
		if err != nil {
			return evidence, nil, err
		}
	}
	for len(encoded) > maxBytes && len(evidence.Calls) > 0 {
		evidence.Calls = evidence.Calls[:len(evidence.Calls)-1]
		evidence.CallsTruncated = true
		encoded, err = json.Marshal(evidence)
		if err != nil {
			return evidence, nil, err
		}
	}
	return evidence, encoded, err
}

func trimExecuteCodeOutput(output string, targetBytes, responseLimit int) string {
	if targetBytes <= 0 {
		return ""
	}
	suffix := ""
	contentEnd := len(output)
	if marker := strings.LastIndex(output, "\n... ["); marker >= 0 {
		suffix = output[marker:]
		contentEnd = marker
	} else {
		suffix = fmt.Sprintf("\n... [output truncated at %d bytes]", responseLimit)
	}
	if len(suffix) >= targetBytes {
		return suffix[len(suffix)-targetBytes:]
	}
	cut := min(contentEnd, targetBytes-len(suffix))
	for cut > 0 && !utf8.ValidString(output[:cut]) {
		cut--
	}
	return output[:cut] + suffix
}

func executeCodeEvidence(res *RunResult, fallback string, failed bool) ExecuteCodeEvidence {
	evidence := ExecuteCodeEvidence{Version: "last9.execute_code/v1", Output: fallback, Calls: []CallRecord{}}
	if res != nil {
		if !failed {
			evidence.Output = res.Output
		}
		evidence.OutputTruncated = res.Truncated
		if len(res.Calls) > 0 {
			evidence.Calls = res.Calls
		}
	}
	return evidence
}

func formatExecuteCodeResponse(res *RunResult, runErr error, maxBytes int) string {
	if runErr != nil {
		var calls []CallRecord
		if res != nil {
			calls = res.Calls
		}
		return boundOutputWithCallSummary(runErr.Error(), calls, maxBytes, "error")
	}
	text := res.Output
	if text == "" {
		text = "(no output; return a value or call console.log(...) to emit results)"
	}
	return boundOutputWithCallSummary(text, res.Calls, maxBytes, "output")
}

func boundOutputWithCallSummary(text string, calls []CallRecord, maxBytes int, label string) string {
	if len(calls) == 0 {
		text, _ = boundOutput(text, maxBytes, label)
		return text
	}
	summary := formatCallSummary(calls)
	if len(summary)+2 >= maxBytes {
		summary, _ = boundOutput(summary, maxBytes, "call summary")
		return summary
	}
	suffix := "\n\n" + summary
	text, _ = boundOutput(text, maxBytes-len(suffix), label)
	return text + suffix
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

// InExecuteCode reports whether ctx belongs to a tool call made by an execute_code script.
func InExecuteCode(ctx context.Context) bool {
	_, ok := ctx.Value(requestMetaKey{}).(mcp.Meta)
	return ok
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

func buildExecuteCodeMeta(execErr error, res *RunResult) mcp.Meta {
	meta := mcp.Meta{}
	if errors.Is(execErr, errExecutionTimeout) {
		// Keeps the call trace: the tool-call deadline would otherwise
		// replace this result with generic text.
		meta[utils.GuidanceCauseMetaKey] = utils.GuidanceCauseTimeout
	}
	if res == nil {
		if len(meta) == 0 {
			return nil
		}
		return meta
	}
	seen := make(map[string]struct{})
	var allLinks []map[string]string
	var primaryURL string
	for _, call := range res.Calls {
		if call.IsError {
			continue
		}
		if primaryURL == "" && call.ReferenceURL != "" {
			primaryURL = call.ReferenceURL
		}
		addedForRef := false
		for _, item := range call.Links {
			u := strings.TrimSpace(item["url"])
			if u == "" {
				continue
			}
			if u == call.ReferenceURL {
				addedForRef = true
			}
			if _, ok := seen[u]; ok || len(allLinks) == maxExecuteCodeLinks {
				continue
			}
			seen[u] = struct{}{}
			allLinks = append(allLinks, map[string]string{"label": strings.TrimSpace(item["label"]), "url": u})
		}
		if call.ReferenceURL != "" && !addedForRef && len(allLinks) < maxExecuteCodeLinks {
			if _, ok := seen[call.ReferenceURL]; !ok {
				seen[call.ReferenceURL] = struct{}{}
				allLinks = append(allLinks, map[string]string{"label": call.Tool, "url": call.ReferenceURL})
			}
		}
	}
	if primaryURL == "" && len(allLinks) > 0 {
		primaryURL = allLinks[0]["url"]
	}
	if primaryURL != "" {
		meta["reference_url"] = primaryURL
	}
	if len(allLinks) > 0 {
		meta["links"] = allLinks
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}
