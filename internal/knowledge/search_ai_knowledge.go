package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"last9-mcp/internal/last9api"
	apiknowledge "last9-mcp/internal/last9api/knowledge"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxQueryCharacters   = 256
	maxSearchResultBytes = 1 << 20
)

type SearchAIKnowledgeArgs struct {
	Query string `json:"query" jsonschema:"(Required) Search text, 1 to 256 characters; sent unchanged after local validation"`
}

func NewSearchAIKnowledgeHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SearchAIKnowledgeArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SearchAIKnowledgeArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.Query) == "" {
			return utils.ToolErrorResult("query must not be blank"), nil, nil
		}
		if utf8.RuneCountInString(args.Query) > maxQueryCharacters {
			return utils.ToolErrorResult(fmt.Sprintf("query must be at most %d characters", maxQueryCharacters)), nil, nil
		}
		out, err := apiknowledge.SearchKnowledge(ctx, last9api.NewClient(client, cfg), args.Query)
		if err != nil {
			var tooLarge *last9api.ResponseTooLargeError
			if errors.As(err, &tooLarge) {
				return utils.ToolErrorResult("AI knowledge search returned too much data; narrow the query"), nil, nil
			}
			var upstream *utils.UpstreamHTTPError
			if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
				return utils.ToolErrorResult("AI knowledge search is unavailable on this backend"), nil, nil
			}
			return nil, nil, err
		}
		body, err := json.Marshal(out)
		if err != nil {
			return nil, nil, fmt.Errorf("encode AI knowledge search result: %w", err)
		}
		if len(body) > maxSearchResultBytes {
			return utils.ToolErrorResult("AI knowledge search returned too much data; narrow the query"), nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}
