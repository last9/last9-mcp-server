package logs

import (
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxRawResultBytes = 32000

// The SDK adds resultType after the handler for protocol 2026-07-28 and later.
const sdkResultTypeBytes = len(`,"resultType":"complete"`)

func boundResult(full *mcp.CallToolResult, info *mcp.Implementation) (*mcp.CallToolResult, error) {
	return boundRawResult(full, 0, info, nil)
}

func boundRawResult(full *mcp.CallToolResult, count int, info *mcp.Implementation, prefix func(int) (*mcp.CallToolResult, error)) (*mcp.CallToolResult, error) {
	n, err := rawResultSize(full, info)
	if err != nil {
		return nil, err
	}
	if n <= maxRawResultBytes {
		return full, nil
	}
	var best *mcp.CallToolResult
	for low, high := 1, count; low <= high; {
		mid := low + (high-low)/2
		candidate, err := prefix(mid)
		if err != nil {
			return nil, err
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
	fallback := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "No log entries returned: the response exceeds the 32000-byte limit. Narrow the filters or time range, use summary mode, or open logs in the UI."}}}
	n, err = rawResultSize(fallback, info)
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
