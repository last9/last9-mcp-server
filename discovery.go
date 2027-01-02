package main

import (
	"cmp"
	"context"
	"slices"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	discoveryPrivateTTLMs = 5 * 60 * 1000
	discoveryPublicTTLMs  = 60 * 60 * 1000
)

func newMCPServer(name, version string) (*last9mcp.Last9MCPServer, error) {
	return last9mcp.NewServerWithOptions(name, version,
		last9mcp.WithSkipProviderInit(),
		last9mcp.WithSetCacheable(setDiscoveryCacheHint),
	)
}

func setDiscoveryCacheHint(_ context.Context, req mcp.Request, cacheable *mcp.Cacheable) {
	// Tool availability and discovery can vary by caller and request routing.
	// Prompts and reference manuals are identical for every caller and change only with a deployment.
	switch req.GetParams().(type) {
	case *mcp.DiscoverParams, *mcp.ListToolsParams:
		cacheable.TTLMs = discoveryPrivateTTLMs
		cacheable.CacheScope = "private"
	default:
		cacheable.TTLMs = discoveryPublicTTLMs
		cacheable.CacheScope = "public"
	}
}

func discoveryOrderMiddleware(toolOrder []string) mcp.Middleware {
	positions := make(map[string]int, len(toolOrder))
	for i, name := range toolOrder {
		positions[name] = i
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err != nil {
				return result, err
			}
			listed, ok := result.(*mcp.ListToolsResult)
			if !ok {
				return result, nil
			}
			copyResult := *listed
			copyResult.Tools = toolsInRegistrationOrder(listed.Tools, positions)
			return &copyResult, nil
		}
	}
}

func toolsInRegistrationOrder(tools []*mcp.Tool, positions map[string]int) []*mcp.Tool {
	ordered := make([]*mcp.Tool, len(tools))
	if len(tools) == len(positions) && placeTools(ordered, tools, positions) {
		return ordered
	}
	// A partial page can have gaps in its registration positions.
	copy(ordered, tools)
	slices.SortStableFunc(ordered, func(a, b *mcp.Tool) int {
		return cmp.Compare(positions[a.Name], positions[b.Name])
	})
	return ordered
}

func placeTools(dst, tools []*mcp.Tool, positions map[string]int) bool {
	for _, tool := range tools {
		i, known := positions[tool.Name]
		if !known || i >= len(dst) || dst[i] != nil {
			return false
		}
		dst[i] = tool
	}
	return true
}
