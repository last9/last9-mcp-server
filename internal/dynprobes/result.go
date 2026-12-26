package dynprobes

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var errUnusableResponse = errors.New("dynamic probes returned an empty or malformed response")

// jsonTextResult returns raw as the tool's text, or a tool error when raw is not a JSON
// document: an empty or malformed success must not read as valid probe data.
func jsonTextResult(raw []byte) *mcp.CallToolResult {
	text := bytes.TrimSpace(raw)
	if len(text) == 0 || !json.Valid(text) {
		return errResult(errUnusableResponse)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(text)}},
	}
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}
