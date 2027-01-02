package logs

import (
	"encoding/json"
	"fmt"
	"strings"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxRawResultBytes = 32000

// The SDK adds resultType after the handler for protocol 2026-07-28 and later.
const sdkResultTypeBytes = len(`,"resultType":"complete"`)

type rawResultBudget struct {
	count        int
	responseMode string
	// upperBound, when positive, caps the prefix search below count.
	upperBound int
}

func boundResult(full *mcp.CallToolResult, info *mcp.Implementation) (*mcp.CallToolResult, error) {
	n, err := rawResultSize(full, info)
	if err != nil {
		return nil, err
	}
	if n <= maxRawResultBytes {
		return full, nil
	}
	return oversizedMetadataResult(info)
}

func boundRawResult(full *mcp.CallToolResult, budget rawResultBudget, info *mcp.Implementation, prefix func(int) (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	if payload := rawBudgetPayload(full); !textContentExceedsRawLimit(payload) {
		n, err := rawResultSize(payload, info)
		if err != nil {
			return nil, err
		}
		if n <= maxRawResultBytes {
			return full, nil
		}
	}
	var best *mcp.CallToolResult
	first := full
	high := budget.count
	if budget.upperBound > 0 {
		high = min(budget.upperBound, budget.count)
	}
	for low := 1; low <= high; {
		mid := low + (high-low)/2
		candidate, err := prefix(mid)
		if err != nil {
			return nil, err
		}
		if mid == 1 {
			first = candidate
		}
		n, err := rawEntryResultSize(candidate, info)
		if err != nil {
			return nil, err
		}
		if n <= maxRawResultBytes {
			best = candidate
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	if best != nil {
		return best, nil
	}
	contentOnly := *first
	contentOnly.Meta = nil
	contentSize, err := rawEntryResultSize(&contentOnly, nil)
	if err != nil {
		return nil, err
	}
	message := "No log entries returned because response metadata exceeds the 32000-byte response limit. Open logs in the UI."
	if contentSize > maxRawResultBytes {
		message = fmt.Sprintf("No log entries returned because a single fetched log entry is larger than the 32000-byte response limit (fetched entries: %d). ", budget.count)
		if budget.responseMode == logResponseModeRaw {
			message += `Retry with response_mode: "summary". `
		}
		message += "To avoid returning whole log bodies, use get_logs with a pipeline that parses and aggregates or selects specific fields. You can also open logs in the UI."
	}
	fallback := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
	n, err := rawEntryResultSize(fallback, info)
	if err != nil {
		return nil, err
	}
	if n > maxRawResultBytes {
		return nil, fmt.Errorf("server metadata exceeds the 32000-byte log response limit")
	}
	return fallback, nil
}

func rawEntryResultSize(result *mcp.CallToolResult, info *mcp.Implementation) (int, error) {
	return rawResultSize(rawBudgetPayload(result), info)
}

func rawBudgetPayload(result *mcp.CallToolResult) *mcp.CallToolResult {
	projected := *result
	projected.Content = append([]mcp.Content(nil), result.Content...)
	marker := ",\n  \"" + utils.EnvelopeKey + "\": "
	for i, content := range projected.Content {
		text, ok := content.(*mcp.TextContent)
		if !ok {
			continue
		}
		start := strings.LastIndex(text.Text, marker)
		if start < 0 || !strings.HasSuffix(strings.TrimSpace(text.Text), "}") {
			continue
		}
		withoutEnvelope := strings.TrimRight(text.Text[:start], " \t\r\n") + "\n}"
		if json.Valid([]byte(withoutEnvelope)) {
			projected.Content[i] = &mcp.TextContent{Text: withoutEnvelope}
		}
	}
	return &projected
}

func oversizedMetadataResult(info *mcp.Implementation) (*mcp.CallToolResult, error) {
	fallback := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "No log entries returned because response metadata exceeds the 32000-byte response limit. Open logs in the UI."}}}
	n, err := rawResultSize(fallback, info)
	if err != nil {
		return nil, err
	}
	if n > maxRawResultBytes {
		return nil, fmt.Errorf("server metadata exceeds the 32000-byte log response limit")
	}
	return fallback, nil
}

type countingWriter struct{ n int }

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	return len(p), nil
}

func textContentExceedsRawLimit(result *mcp.CallToolResult) bool {
	for _, c := range result.Content {
		if tc, ok := c.(*mcp.TextContent); ok && len(tc.Text) > maxRawResultBytes {
			return true
		}
	}
	return false
}

func rawResultSize(result *mcp.CallToolResult, info *mcp.Implementation) (int, error) {
	projected := *result
	if info != nil {
		if _, ok := result.Meta[mcp.MetaKeyServerInfo]; !ok {
			projected.Meta = mapsClone(result.Meta)
			projected.Meta[mcp.MetaKeyServerInfo] = info
		}
	}
	size, err := compactJSONBytes(&projected)
	if err != nil {
		return 0, err
	}
	return size + sdkResultTypeBytes, nil
}

// compactJSONBytes returns len(json.Marshal(v)) without building the bytes.
func compactJSONBytes(v any) (int, error) {
	var w countingWriter
	if err := json.NewEncoder(&w).Encode(v); err != nil {
		return 0, err
	}
	// Encode appends one trailing newline not emitted by json.Marshal.
	return w.n - 1, nil
}

func rawLimitHint(returned, fetched, fetchLimit int) string {
	hint := fmt.Sprintf("Response limited to 32000 bytes; returned %d of %d fetched log entries. Use a lower limit for a cheaper request, narrow the filters or time range, or open logs in the UI.", returned, fetched)
	if fetched >= fetchLimit {
		hint += " The fetch limit was reached, so more results may match."
	}
	return hint
}
