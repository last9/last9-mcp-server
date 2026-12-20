package dynprobes

import (
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func jsonTextResult(raw []byte) *mcp.CallToolResult {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		text = "{}"
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}
}

func errResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}
