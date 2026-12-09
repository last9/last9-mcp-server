package logs

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxRawResultBytes = 32000

// The SDK adds resultType after the handler for protocol 2026-07-28 and later.
const sdkResultTypeBytes = len(`,"resultType":"complete"`)

type rawResultBudget struct {
	count        int
	responseMode string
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
	n, err := rawResultSize(full, info)
	if err != nil {
		return nil, err
	}
	if n <= maxRawResultBytes {
		return full, nil
	}
	var best *mcp.CallToolResult
	first := full
	for low, high := 1, budget.count; low <= high; {
		mid := low + (high-low)/2
		candidate, err := prefix(mid)
		if err != nil {
			return nil, err
		}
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
	fallback := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
	n, err = rawResultSize(fallback, info)
	if err != nil {
		return nil, err
	}
	if n > maxRawResultBytes {
		return nil, fmt.Errorf("server metadata exceeds the 32000-byte log response limit")
	}
	return fallback, nil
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

func rawResultSize(result *mcp.CallToolResult, info *mcp.Implementation) (int, error) {
	projected := *result
	if info != nil {
		projected.Meta = mapsClone(result.Meta)
		if _, ok := projected.Meta[mcp.MetaKeyServerInfo]; !ok {
			projected.Meta[mcp.MetaKeyServerInfo] = info
		}
	}
	encoded, err := json.Marshal(&projected)
	return len(encoded) + sdkResultTypeBytes, err
}

func rawLimitHint(returned, fetched, fetchLimit int) string {
	hint := fmt.Sprintf("Response limited to 32000 bytes; returned %d of %d fetched log entries. Use a lower limit for a cheaper request, narrow the filters or time range, or open logs in the UI.", returned, fetched)
	if fetched >= fetchLimit {
		hint += " The fetch limit was reached, so more results may match."
	}
	return hint
}
