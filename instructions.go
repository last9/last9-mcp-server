package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"text/template"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serverInstructions renders the tool-selection policy, naming only the
// served tools. served must be the registered names, not the --toolsets set:
// read-only mode hides write tools that the toolsets include.
func serverInstructions(served toolsets.Set) (string, error) {
	return transportInstructions(served, served)
}

var loadServerInstructionsTemplate = sync.OnceValues(func() (*template.Template, error) {
	stub := template.FuncMap{
		"has":    func(string) bool { return false },
		"hidden": func(string) bool { return false },
		"tools":  func(...string) string { return "" },
	}
	tmpl, err := template.New("server_instructions").Funcs(stub).Parse(prompts.ServerInstructions)
	if err != nil {
		return nil, fmt.Errorf("parse server instructions: %w", err)
	}
	return tmpl, nil
})

func transportInstructions(available, direct toolsets.Set) (string, error) {
	base, err := loadServerInstructionsTemplate()
	if err != nil {
		return "", err
	}
	tmpl, err := base.Clone()
	if err != nil {
		return "", fmt.Errorf("clone server instructions: %w", err)
	}
	funcs := template.FuncMap{
		"has": available.Allows,
		"hidden": func(name string) bool {
			return available.Allows(name) && !direct.Allows(name)
		},
		"tools": func(names ...string) string {
			var directNames, indirectNames []string
			for _, name := range names {
				if !available.Allows(name) {
					continue
				}
				if direct.Allows(name) {
					directNames = append(directNames, "`"+name+"`")
				} else {
					indirectNames = append(indirectNames, "`last9."+name+"(args)`")
				}
			}
			if len(indirectNames) > 0 {
				directNames = append(directNames, "`execute_code` ("+strings.Join(indirectNames, ", ")+")")
			}
			return strings.Join(directNames, ", ")
		},
	}
	tmpl.Funcs(funcs)
	var b strings.Builder
	if err := tmpl.Execute(&b, nil); err != nil {
		return "", fmt.Errorf("render server instructions: %w", err)
	}
	return strings.TrimSpace(b.String()), nil
}

const codeModeInstructionsNote = "\n\n## Code mode\n" +
	"Read-only Last9 tools are available through `search_tools` and `execute_code`. " +
	"Use `search_tools` to discover tool names and typed signatures, then run sandboxed JavaScript in `execute_code` calling `last9.<tool_name>(args)` or `last9.parallel(...)` to filter and aggregate before returning."

const codeModeWriteInstructionsNote = " Write/mutation tools remain direct MCP tools so approval prompts apply."

const readOnlyInstructionsNote = "\n\n## Read-only access\n" +
	"This connection is read-only: tools that create, change or delete alerts, dashboards and other resources are not served, except any named above. " +
	"If the user asks for a missing one, tell them it needs write access: a Last9 token with write scope, on a server not started with --read-only, then reconnect."

const codeModeDirectInstructionsNote = " Configured direct tools also remain on `tools/list` and call the same implementation."

type codeModeOptions struct {
	enabled     bool
	directTools toolsets.Set
	readOnly    bool
}

// registerToolsAndInstructions registers every tool cfg serves, then the
// policy rendered against exactly those tools.
func registerToolsAndInstructions(server *last9mcp.Last9MCPServer, cfg models.Config) (toolsets.Set, toolsets.Set, error) {
	surface, err := registerToolsSurfaceAndInstructions(server, cfg)
	if err != nil {
		return nil, nil, err
	}
	return surface.available, surface.known, nil
}

func registerToolsSurfaceAndInstructions(server *last9mcp.Last9MCPServer, cfg models.Config) (registeredToolSurface, error) {
	surface, err := registerToolsWithAvailable(server, cfg, auth.GetHTTPClient())
	if err != nil {
		return registeredToolSurface{}, fmt.Errorf("register tools: %w", err)
	}
	mode := codeModeOptions{
		enabled:     cfg.CodeMode,
		directTools: cfg.CodeModeDirectTools,
		readOnly:    cfg.ToolFilter.ReadOnly,
	}
	if err := registerServerInstructions(server, surface, mode); err != nil {
		return registeredToolSurface{}, fmt.Errorf("register server instructions: %w", err)
	}
	server.Server.AddReceivingMiddleware(discoveryOrderMiddleware(surface.order))
	return surface, nil
}

// registerServerInstructions sends the policy in the initialize and discover
// results. Instructions vary by the served tool surface, so they are set on
// the way out after tool registration.
func registerServerInstructions(server *last9mcp.Last9MCPServer, surface registeredToolSurface, mode codeModeOptions) error {
	instructions, err := transportInstructions(surface.available, surface.direct)
	if err != nil {
		return err
	}
	if mode.readOnly {
		instructions += readOnlyInstructionsNote
	}
	if mode.enabled {
		instructions += codeModeInstructionsNote
		if !mode.readOnly {
			instructions += codeModeWriteInstructionsNote
		}
		for name := range mode.directTools {
			if surface.available.Allows(name) {
				instructions += codeModeDirectInstructionsNote
				break
			}
		}
	}
	server.Server.AddReceivingMiddleware(instructionsMiddleware(instructions))
	return nil
}

func instructionsMiddleware(instructions string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			res, err := next(ctx, method, req)
			if err != nil {
				return res, err
			}
			switch r := res.(type) {
			case *mcp.InitializeResult:
				r.Instructions = instructions
			case *mcp.DiscoverResult:
				r.Instructions = instructions
			}
			return res, err
		}
	}
}
