package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"

	"last9-mcp/internal/codemode"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func buildCodeModeEntry[In, Out any](
	tool *mcp.Tool,
	handler mcp.ToolHandlerFor[In, Out],
	served func(string) bool,
) (codemode.ToolEntry, error) {
	if tool.Title == "" && tool.Annotations != nil {
		tool.Title = tool.Annotations.Title
	}
	tool.Description = prompts.TrimRoutes(tool.Description, served)
	if err := normalizeToolInputSchema[In](tool); err != nil {
		return codemode.ToolEntry{}, fmt.Errorf("codemode %q: %w", tool.Name, err)
	}
	schema, err := inputSchemaFor[In](tool)
	if err != nil {
		return codemode.ToolEntry{}, fmt.Errorf("codemode %q schema: %w", tool.Name, err)
	}
	schemaMap, err := schemaToMap(schema)
	if err != nil {
		return codemode.ToolEntry{}, fmt.Errorf("codemode %q schema map: %w", tool.Name, err)
	}
	if tool.OutputSchema == nil && reflect.TypeFor[Out]() != reflect.TypeFor[any]() {
		outputSchema, schemaErr := jsonschema.For[Out](nil)
		if schemaErr != nil {
			return codemode.ToolEntry{}, fmt.Errorf("codemode %q output schema: %w", tool.Name, schemaErr)
		}
		tool.OutputSchema = outputSchema
	}
	var outputSchemaMap map[string]any
	if tool.OutputSchema != nil {
		outputSchemaMap, err = schemaToMap(tool.OutputSchema)
		if err != nil {
			return codemode.ToolEntry{}, fmt.Errorf("codemode %q output schema map: %w", tool.Name, err)
		}
	}
	resolvedSchema, err := schema.Resolve(nil)
	if err != nil {
		return codemode.ToolEntry{}, fmt.Errorf("codemode %q schema resolve: %w", tool.Name, err)
	}

	check := argumentChecks[tool.Name]
	if tool.Name == "get_log_patterns" {
		if props, ok := schemaMap["properties"].(map[string]any); ok {
			check = logPatternArgumentCheck(props)
		}
	}
	wrapped := tagSystemErrors(tool.Name, handler)
	exclusions := integerCoercionExclusions[tool.Name]
	envCanonical, envAlias, hasEnvAlias := envAliasPair(schema)

	prepareCall := func(args map[string]any) (codemode.PreparedArgs, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			return codemode.PreparedArgs{}, fmt.Errorf("invalid arguments: %v", err)
		}
		if hasEnvAlias {
			raw = normalizeEnvAlias(envCanonical, envAlias, raw)
		}
		raw = coerceIntegerArgumentsExcept(schema, raw, exclusions)
		if check != nil {
			checked, checkErr := check(raw, served)
			if checkErr != nil {
				return codemode.PreparedArgs{}, checkErr
			}
			raw = checked
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return codemode.PreparedArgs{}, fmt.Errorf("invalid arguments for %s: %v", tool.Name, err)
		}
		if err := resolvedSchema.Validate(value); err != nil {
			return codemode.PreparedArgs{}, fmt.Errorf("invalid arguments for %s: %v", tool.Name, err)
		}
		prepared, ok := value.(map[string]any)
		if !ok {
			return codemode.PreparedArgs{}, fmt.Errorf("invalid arguments for %s: expected object", tool.Name)
		}
		return codemode.PreparedArgs{Args: prepared, Raw: raw}, nil
	}
	prepare := func(args map[string]any) (map[string]any, error) {
		prepared, err := prepareCall(args)
		return prepared.Args, err
	}
	run := func(ctx context.Context, prepared codemode.PreparedArgs) (*mcp.CallToolResult, error) {
		raw := prepared.Raw
		if len(raw) == 0 {
			var err error
			raw, err = json.Marshal(prepared.Args)
			if err != nil {
				return utils.ToolErrorResult(fmt.Sprintf("invalid arguments: %v", err)), nil
			}
		}
		var in In
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				return utils.ToolErrorResult(fmt.Sprintf("invalid arguments for %s: %v", tool.Name, err)), nil
			}
		}
		req := &mcp.CallToolRequest{
			Params: &mcp.CallToolParamsRaw{
				Name:      tool.Name,
				Arguments: raw,
				Meta:      codemode.RequestMeta(ctx),
			},
		}
		res, out, err := wrapped(ctx, req, in)
		if err != nil {
			return utils.ErrorResult(err), nil
		}
		if res != nil && !res.IsError && tool.OutputSchema != nil {
			codemode.PreserveStructuredContent(res, out)
			res.StructuredContent = structuredTimestampISO(res.StructuredContent)
		}
		return res, nil
	}
	call := func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error) {
		prepared, err := prepareCall(args)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil
		}
		return run(ctx, prepared)
	}

	return codemode.ToolEntry{
		Name:         tool.Name,
		Title:        tool.Title,
		Description:  tool.Description,
		InputSchema:  schemaMap,
		OutputSchema: outputSchemaMap,
		Prepare:      prepare,
		PrepareCall:  prepareCall,
		Call:         call,
		CallPrepared: run,
	}, nil
}

func schemaToMap(schema any) (map[string]any, error) {
	b, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func registerCodeModeTools(server *last9mcp.Last9MCPServer, gate *toolGate) error {
	reg := codemode.NewRegistry(gate.codeEntries)
	exec := codemode.NewExecutor(reg, codemode.LimitsFromEnv(os.Getenv))
	searchSchema, err := searchToolsInputSchema()
	if err != nil {
		return err
	}

	searchTool := &mcp.Tool{
		Name:        "search_tools",
		Annotations: readOnlyTool("Search Tools"),
		Description: prompts.SearchToolsDescription,
		InputSchema: searchSchema,
	}
	if err := registerToolWith(gate.registrar(server), searchTool, codemode.NewSearchToolsHandler(reg)); err != nil {
		return err
	}

	execTool := &mcp.Tool{
		Name:         "execute_code",
		Annotations:  readOnlyTool("Execute Code"),
		Description:  prompts.ExecuteCodeDescription,
		OutputSchema: codemode.ExecuteCodeOutputSchema(),
	}
	return registerToolWith(gate.registrar(server), execTool, newExecuteCodeHandler(exec))
}

func searchToolsInputSchema() (*jsonschema.Schema, error) {
	schema, err := jsonschema.For[codemode.SearchToolsArgs](nil)
	if err != nil {
		return nil, fmt.Errorf("search_tools schema: %w", err)
	}
	minimum := float64(1)
	maximum := float64(codemode.SearchToolsMaxResults)
	schema.Properties["limit"].Minimum = &minimum
	schema.Properties["limit"].Maximum = &maximum
	schema.Properties["detail_level"].Enum = []any{
		string(codemode.SearchDetailNames),
		string(codemode.SearchDetailSignatures),
		string(codemode.SearchDetailFull),
	}
	return schema, nil
}

func newExecuteCodeHandler(exec *codemode.Executor) mcp.ToolHandlerFor[codemode.ExecuteCodeArgs, any] {
	return withCallDeadline(codemode.DefaultTimeout, true, codemode.NewExecuteCodeHandler(exec))
}
