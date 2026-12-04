package main

import (
	"context"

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
			ordered := make([]*mcp.Tool, len(listed.Tools))
			copy(ordered, listed.Tools)
			for i := 1; i < len(ordered); i++ {
				for j := i; j > 0 && positions[ordered[j].Name] < positions[ordered[j-1].Name]; j-- {
					ordered[j], ordered[j-1] = ordered[j-1], ordered[j]
				}
			}
			copyResult := *listed
			copyResult.Tools = ordered
			return &copyResult, nil
		}
	}
}
