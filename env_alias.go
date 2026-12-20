package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func envAliasPair(schema *jsonschema.Schema) (canonical, alias string, ok bool) {
	if schema == nil || schema.Properties == nil {
		return "", "", false
	}
	_, hasEnv := schema.Properties["env"]
	_, hasEnvironment := schema.Properties["environment"]
	switch {
	case hasEnv && !hasEnvironment:
		return "env", "environment", true
	case hasEnvironment && !hasEnv:
		return "environment", "env", true
	default:
		return "", "", false
	}
}

func normalizeEnvAlias(canonical, alias string, args json.RawMessage) json.RawMessage {
	if canonical == "" || alias == "" {
		return args
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return args
	}
	aliasRaw, hasAlias := obj[alias]
	if !hasAlias {
		return args
	}
	if aliasRaw != nil {
		if _, ok := aliasRaw.(string); !ok {
			return args
		}
	}
	if canonRaw, hasCanon := obj[canonical]; hasCanon {
		if canonStr, ok := canonRaw.(string); ok && strings.TrimSpace(canonStr) != "" {
			delete(obj, alias)
		} else if canonRaw == nil || ok {
			if aliasStr, ok := aliasRaw.(string); ok {
				obj[canonical] = aliasStr
			}
			delete(obj, alias)
		}
	} else {
		if aliasStr, ok := aliasRaw.(string); ok {
			obj[canonical] = aliasStr
		}
		delete(obj, alias)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return args
	}
	return out
}

func envAliasMiddleware(tool, canonical, alias string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil && call.Params.Name == tool {
				call.Params.Arguments = normalizeEnvAlias(canonical, alias, call.Params.Arguments)
			}
			return next(ctx, method, req)
		}
	}
}

func addEnvAliasNormalization[In any](server *mcp.Server, tool *mcp.Tool) error {
	schema, err := inputSchemaFor[In](tool)
	if err != nil {
		return fmt.Errorf("input schema: %w", err)
	}
	if canonical, alias, ok := envAliasPair(schema); ok {
		server.AddReceivingMiddleware(envAliasMiddleware(tool.Name, canonical, alias))
	}
	return nil
}
