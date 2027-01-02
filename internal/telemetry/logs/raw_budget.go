package logs

import (
	"encoding/json"
	"fmt"
	"slices"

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
	// note, when set, is a trailing text block every result keeps; it counts
	// against the byte limit like the payload does.
	note string
}

func boundResult(full *mcp.CallToolResult, note string, info *mcp.Implementation) (*mcp.CallToolResult, error) {
	full = withNote(full, note)
	n, err := rawResultSize(full, info)
	if err != nil {
		return nil, err
	}
	if n <= maxRawResultBytes {
		return full, nil
	}
	return oversizedMetadataResult(note, info)
}

func boundRawResult(full *mcp.CallToolResult, budget rawResultBudget, info *mcp.Implementation, prefix func(int) (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	full = withNote(full, budget.note)
	if !textContentExceedsRawLimit(full) {
		n, err := rawResultSize(full, info)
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
		candidate = withNote(candidate, budget.note)
		if mid == 1 {
			first = candidate
		}
		n, err := rawResultSize(candidate, info)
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
	contentSize, err := rawResultSize(&contentOnly, nil)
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
	return fallbackResult(message, budget.note, info)
}

func oversizedMetadataResult(note string, info *mcp.Implementation) (*mcp.CallToolResult, error) {
	return fallbackResult("No log entries returned because response metadata exceeds the 32000-byte response limit. Open logs in the UI.", note, info)
}

func fallbackResult(message, note string, info *mcp.Implementation) (*mcp.CallToolResult, error) {
	fallback := withNote(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}, note)
	n, err := rawResultSize(fallback, info)
	if err != nil {
		return nil, err
	}
	if n > maxRawResultBytes {
		return nil, fmt.Errorf("server metadata exceeds the 32000-byte log response limit")
	}
	return fallback, nil
}

// withNote returns result with note appended as its own text block, leaving
// result itself unchanged so callers can reuse it.
func withNote(result *mcp.CallToolResult, note string) *mcp.CallToolResult {
	if note == "" || result == nil {
		return result
	}
	noted := *result
	noted.Content = append(slices.Clip(result.Content), &mcp.TextContent{Text: note})
	return &noted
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
