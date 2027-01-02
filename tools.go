package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/change_events"
	"last9-mcp/internal/changeimpact"
	"last9-mcp/internal/codemode"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/dashboards"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/docs"
	"last9-mcp/internal/feedback"
	"last9-mcp/internal/grafana"
	"last9-mcp/internal/knowledge"
	"last9-mcp/internal/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/remapping"
	"last9-mcp/internal/rum"
	"last9-mcp/internal/sessionsignals"
	"last9-mcp/internal/suggest"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/telemetry/profiles"
	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"
	"last9-mcp/internal/workspace"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
)

// Tool annotations drive client permissions: a client may run a read-only tool
// without asking, and always confirms a destructive one. Tools built by these helpers
// act only on the caller's own Last9 organization, so none is open-world.
func readOnlyTool(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, DestructiveHint: boolPtr(false), OpenWorldHint: boolPtr(false)}
}

// writeTool annotates a tool that changes Last9 state. destructive marks tools
// that overwrite or remove data; idempotent marks tools where repeating a call
// with the same arguments has no further effect.
func writeTool(title string, destructive, idempotent bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		DestructiveHint: boolPtr(destructive),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(false),
	}
}

func boolPtr(b bool) *bool { return &b }

func anthropicToolMeta(maxResultSizeChars int, alwaysLoad bool, extra mcp.Meta) mcp.Meta {
	meta := mcp.Meta{}
	for key, value := range extra {
		meta[key] = value
	}
	if maxResultSizeChars > 0 {
		meta["anthropic/maxResultSizeChars"] = maxResultSizeChars
	}
	if alwaysLoad {
		meta["anthropic/alwaysLoad"] = true
	}
	return meta
}

// toolGate applies the served-tool filter and records every tool offered to
// it, so --allow-write-tools names are checked against the real registry
// rather than a hand-kept list. Admitted tools register only in
// registerAdmitted, once the served set is final.
type toolGate struct {
	filter             toolsets.Filter
	readOnly           map[string]bool // every offered tool name → its readOnlyHint
	served             toolsets.Set    // every admitted tool name
	servedOrder        []string        // admitted names in offer order
	pending            []func() error  // registrations of admitted tools, in offer order
	codeMode           bool
	codeModeDirect     toolsets.Set
	confirmer          *destructiveConfirmer
	disableElicitation bool
	codeEntries        []codemode.ToolEntry
	server             *last9mcp.Last9MCPServer
	argMiddleware      *toolArgMiddleware
	deferArgMiddleware bool

	callTimeout time.Duration // overall deadline of one tool call
}

var boundedLogTools = toolsets.Set{
	"get_emerging_log_patterns":       {},
	"get_log_attributes_for_pipeline": {},
	"get_log_patterns":                {},
	"get_logs":                        {},
	"get_service_logs":                {},
}

func newToolGate(filter toolsets.Filter) *toolGate {
	return &toolGate{
		filter:        filter,
		readOnly:      make(map[string]bool),
		served:        make(toolsets.Set),
		argMiddleware: newToolArgMiddleware(),
		confirmer:     newDestructiveConfirmer(nil),
		callTimeout:   constants.ToolCallTimeout,
	}
}

func (g *toolGate) admit(tool *mcp.Tool) bool {
	// Missing annotations count as write, so read-only mode fails closed.
	readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
	g.readOnly[tool.Name] = readOnly
	// send_feedback is a write that read-only mode still serves; see its registration.
	if !g.filter.Allows(tool.Name, readOnly || tool.Name == "send_feedback") {
		return false
	}
	g.served[tool.Name] = struct{}{}
	g.servedOrder = append(g.servedOrder, tool.Name)
	return true
}

func (g *toolGate) callTimeoutFor(name string) time.Duration {
	if boundedLogTools.Allows(name) && g.callTimeout > constants.LogToolTimeoutBudget {
		return constants.LogToolTimeoutBudget
	}
	return g.callTimeout
}

// checkAllowWrite fails when an --allow-write-tools name is not a registered
// write tool, so a typo cannot silently leave a tool off. Call it after every
// tool has been offered.
func (g *toolGate) checkAllowWrite() error {
	var problems []string
	for name := range g.filter.AllowWrite {
		readOnly, known := g.readOnly[name]
		switch {
		case !known:
			problems = append(problems, fmt.Sprintf("unknown tool %q", name))
		case readOnly:
			problems = append(problems, fmt.Sprintf("%q is read-only and already served", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	var writeNames []string
	for name, readOnly := range g.readOnly {
		if !readOnly {
			writeNames = append(writeNames, name)
		}
	}
	sort.Strings(problems)
	sort.Strings(writeNames)
	return fmt.Errorf("--allow-write-tools: %s; write tools: %s", strings.Join(problems, "; "), strings.Join(writeNames, ", "))
}

// registerAdmitted registers every admitted tool. It runs after every tool has
// been offered because description routes are trimmed to the served set, and
// a route may name a tool offered later or held back by read-only mode.
func (g *toolGate) registerAdmitted() error {
	pending := g.pending
	g.pending = nil
	for _, register := range pending {
		if err := register(); err != nil {
			return err
		}
	}
	if !g.deferArgMiddleware && g.server != nil {
		g.attachArgMiddleware(g.server)
	}
	return nil
}

func (g *toolGate) attachArgMiddleware(server *last9mcp.Last9MCPServer) {
	if len(g.argMiddleware.byTool) == 0 {
		return
	}
	server.Server.AddReceivingMiddleware(g.argMiddleware.middleware())
	g.argMiddleware = newToolArgMiddleware()
}

func (g *toolGate) directlyServed() toolsets.Set {
	direct := make(toolsets.Set, len(g.served))
	for name := range g.served {
		if g.servesDirectly(name) {
			direct[name] = struct{}{}
		}
	}
	if g.codeMode {
		direct["search_tools"] = struct{}{}
		direct["execute_code"] = struct{}{}
	}
	return direct
}

func (g *toolGate) directlyServedOrder() []string {
	order := make([]string, 0, len(g.servedOrder)+2)
	for _, name := range g.servedOrder {
		if g.servesDirectly(name) {
			order = append(order, name)
		}
	}
	if g.codeMode {
		order = append(order, "search_tools", "execute_code")
	}
	return order
}

func (g *toolGate) servesDirectly(name string) bool {
	_, configured := g.codeModeDirect[name]
	return !g.codeMode || !g.readOnly[name] || configured
}

func (g *toolGate) checkCodeModeDirect() error {
	var problems []string
	for name := range g.codeModeDirect {
		readOnly, known := g.readOnly[name]
		switch {
		case !known:
			problems = append(problems, fmt.Sprintf("unknown tool %q", name))
		case !readOnly:
			problems = append(problems, fmt.Sprintf("%q is a write tool and already remains direct", name))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("--code-mode-direct-tools: %s", strings.Join(problems, "; "))
}

// registerIfAllowed is the single registration gate: it queues a tool for
// registerAdmitted only when the gate's filter admits it (toolset, and
// read-only mode).
func registerIfAllowed[In, Out any](server *last9mcp.Last9MCPServer, gate *toolGate, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out], targetResolvers ...destructiveTargetResolver) error {
	if !gate.admit(tool) {
		return nil
	}
	gate.server = server
	gate.pending = append(gate.pending, func() error {
		readOnly := gate.readOnly[tool.Name]
		if gate.codeMode && readOnly {
			wrapped := withCallDeadline(gate.callTimeoutFor(tool.Name), true, handler)
			entry, err := buildCodeModeEntry(tool, wrapped, gate.served.Allows)
			if err != nil {
				return err
			}
			gate.codeEntries = append(gate.codeEntries, entry)
			if _, direct := gate.codeModeDirect[tool.Name]; !direct {
				return nil
			}
			return registerToolWith(gate.registrar(server), tool, wrapped)
		}
		wrapped := withCallDeadline(gate.callTimeoutFor(tool.Name), readOnly, handler)
		_, prompted := any(new(In)).(promptedWrite)
		deletes := tool.Annotations != nil && tool.Annotations.DestructiveHint != nil && *tool.Annotations.DestructiveHint && strings.HasPrefix(tool.Name, "delete_")
		if prompted || (!gate.disableElicitation && deletes) {
			wrapped = confirmDestructiveWrite(gate.confirmer, tool.Name, wrapped, targetResolvers...)
		}
		return registerToolWith(gate.registrar(server), tool, wrapped)
	})
	return nil
}

func withStructuredJSON[In, Out any](handler mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		result, rawOut, err := handler(ctx, req, in)
		var out Out
		if err != nil || result == nil || result.IsError {
			return result, out, err
		}
		var raw []byte
		if rawOut != nil {
			raw, err = json.Marshal(rawOut)
		} else if len(result.Content) > 0 {
			if text, ok := result.Content[0].(*mcp.TextContent); ok {
				raw = []byte(text.Text)
			}
		}
		if err != nil || len(raw) == 0 {
			return nil, out, fmt.Errorf("encode structured tool output: %w", err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, out, fmt.Errorf("decode structured tool output: %w", err)
		}
		return result, out, nil
	}
}

type structuredSeries[Item any] struct {
	Series []Item `json:"series"`
}

type structuredRangeSeries struct {
	Series       []apm.PromRangeResponse `json:"series"`
	Query        string                  `json:"query,omitempty"`
	StartTime    int64                   `json:"start_time,omitempty"`
	EndTime      int64                   `json:"end_time,omitempty"`
	Timezone     string                  `json:"timezone,omitempty"`
	Unit         string                  `json:"unit,omitempty"`
	ReferenceURL string                  `json:"reference_url,omitempty"`
	chart        *apm.MetricChartResult
}

func (out structuredRangeSeries) MarshalJSON() ([]byte, error) {
	if out.chart != nil {
		return json.Marshal(out.chart)
	}
	type wire structuredRangeSeries
	return json.Marshal(wire(out))
}

var structuredRangeOutputSchema = sync.OnceValues(buildStructuredRangeOutputSchema)

func buildStructuredRangeOutputSchema() (any, error) {
	schema, err := jsonschema.For[structuredRangeSeries](nil)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	properties := out["properties"].(map[string]any)
	series := properties["series"].(map[string]any)
	item := series["items"].(map[string]any)
	values := item["properties"].(map[string]any)["values"].(map[string]any)
	values["items"] = map[string]any{
		"type":  []any{"array", "object"},
		"items": true,
		"properties": map[string]any{
			"timestamp": map[string]any{"type": "integer"},
			"value":     map[string]any{"type": "number"},
		},
		"required":             []any{"timestamp", "value"},
		"additionalProperties": false,
	}
	return out, nil
}

func withStructuredSeries[In, Item any](handler mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, structuredSeries[Item]] {
	structured := withStructuredJSON[In, []Item](handler)
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, structuredSeries[Item], error) {
		result, series, err := structured(ctx, req, in)
		return result, structuredSeries[Item]{Series: series}, err
	}
}

func withStructuredRangeSeries(handler mcp.ToolHandlerFor[apm.PromqlRangeQueryArgs, any]) mcp.ToolHandlerFor[apm.PromqlRangeQueryArgs, structuredRangeSeries] {
	structured := withStructuredJSON[apm.PromqlRangeQueryArgs, []apm.PromRangeResponse](handler)
	return func(ctx context.Context, req *mcp.CallToolRequest, in apm.PromqlRangeQueryArgs) (*mcp.CallToolResult, structuredRangeSeries, error) {
		result, series, err := structured(ctx, req, in)
		out := structuredRangeSeries{Series: series}
		if result != nil && clientSupportsApps(ctx, req) {
			if chart, ok := result.StructuredContent.(apm.MetricChartResult); ok {
				out.chart = &chart
			}
		}
		return result, out, err
	}
}

// withLogExplorer gives Apps clients the ui://last9/log-table envelope as structured
// content, leaving text unchanged. Code Mode reads structured content over text, so
// execute_code scripts skip this partial view and keep the full result.
func withLogExplorer[In any](handler mcp.ToolHandlerFor[In, any]) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if !clientSupportsApps(ctx, req) || codemode.InExecuteCode(ctx) {
			return handler(ctx, req, in)
		}
		ctx = logs.WithLogExplorerWindow(ctx)
		result, out, err := handler(ctx, req, in)
		if err == nil {
			if envelope := logs.LogExplorerContent(ctx, result); envelope != nil {
				result.StructuredContent = envelope
			}
		}
		return result, out, err
	}
}

// withTraceWaterfallApp gives Apps clients the ui://last9/trace-waterfall view as
// structured content, leaving text unchanged. Like withLogExplorer, it skips
// execute_code calls so scripts keep the full evidence.
func withTraceWaterfallApp(handler mcp.ToolHandlerFor[traces.GetTraceWaterfallArgs, any]) mcp.ToolHandlerFor[traces.GetTraceWaterfallArgs, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in traces.GetTraceWaterfallArgs) (*mcp.CallToolResult, any, error) {
		result, out, err := handler(ctx, req, in)
		if err != nil || result == nil || result.IsError || len(result.Content) != 1 || !clientSupportsApps(ctx, req) || codemode.InExecuteCode(ctx) {
			return result, out, err
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return result, out, err
		}
		referenceURL, _ := result.Meta["reference_url"].(string)
		var timezone string
		if req != nil && req.Params != nil {
			timezone, _ = req.Params.Meta["last9/client-timezone"].(string)
		}
		if view, parseErr := traces.NewTraceWaterfallView([]byte(text.Text), referenceURL, timezone); parseErr == nil {
			result.StructuredContent = view
		}
		return result, out, err
	}
}

// withCallDeadline bounds one tool call as a whole: per-chunk timeouts alone let a chunk loop
// run for hours. Read handlers can fold canceled requests into a result, so a read result at
// this deadline is replaced unless it carries timeout guidance; a write's may name its verify call.
func withCallDeadline[In, Out any](timeout time.Duration, readOnly bool, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(caller context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		parent, stop := stopWithRequest(caller)
		defer stop()
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		result, out, err := handler(ctx, req, in)
		var unknown *utils.WriteOutcomeUnknownError
		if !readOnly && errors.As(err, &unknown) {
			return last9mcp.SystemErrorResult(fmt.Sprintf("The request may or may not have been applied (%s). Do not retry or resend this request.", unknown.Cause)), out, nil
		}
		if parent.Err() != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) || (err == nil && (!readOnly || utils.HasTimeoutGuidance(result))) {
			return result, out, err
		}
		msg := fmt.Sprintf("Stopped at the %s tool-call deadline", timeout)
		if err != nil {
			msg += fmt.Sprintf(" (%v)", err)
		}
		result = last9mcp.SystemErrorResult(msg + ". Narrow the time range or add filters before retrying.")
		if result.Meta == nil {
			result.Meta = mcp.Meta{}
		}
		result.Meta[utils.GuidanceCauseMetaKey] = utils.GuidanceCauseTimeout
		return result, out, nil
	}
}

type toolArgPreprocessor struct {
	envCanonical string
	envAlias     string
	intSchema    *jsonschema.Schema
	intExcluded  map[string]bool
	check        argumentCheck
	served       func(string) bool
}

func (p toolArgPreprocessor) apply(args json.RawMessage) (json.RawMessage, error) {
	if p.envCanonical != "" {
		args = normalizeEnvAlias(p.envCanonical, p.envAlias, args)
	}
	if p.intSchema != nil {
		args = coerceIntegerArgumentsExcept(p.intSchema, args, p.intExcluded)
	}
	if p.check != nil {
		return p.check(args, p.served)
	}
	return args, nil
}

type toolArgMiddleware struct {
	byTool map[string]toolArgPreprocessor
}

func newToolArgMiddleware() *toolArgMiddleware {
	return &toolArgMiddleware{byTool: make(map[string]toolArgPreprocessor)}
}

func (m *toolArgMiddleware) middleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
				if prep, exists := m.byTool[call.Params.Name]; exists {
					args, err := prep.apply(call.Params.Arguments)
					if err != nil {
						return utils.ToolErrorResult(err.Error()), nil
					}
					call.Params.Arguments = args
				}
			}
			return next(ctx, method, req)
		}
	}
}

func buildToolArgPreprocessor[In any](tool *mcp.Tool, served func(string) bool) (toolArgPreprocessor, bool, error) {
	var prep toolArgPreprocessor
	check := argumentChecks[tool.Name]
	if tool.Name == "get_log_patterns" {
		properties := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		check = logPatternArgumentCheck(properties)
	}
	if check != nil {
		prep.check = check
		prep.served = served
	}
	schema, err := inputSchemaFor[In](tool)
	if err != nil {
		return prep, false, fmt.Errorf("input schema: %w", err)
	}
	if hasIntegerProperty(schema) {
		prep.intSchema = schema
		prep.intExcluded = integerCoercionExclusions[tool.Name]
	}
	if canonical, alias, ok := envAliasPair(schema); ok {
		prep.envCanonical = canonical
		prep.envAlias = alias
	}
	active := prep.check != nil || prep.intSchema != nil || prep.envCanonical != ""
	return prep, active, nil
}

// toolRegistrar is what every registration of one server shares: argsMW, when
// set, collects the tools' argument preprocessors into one middleware;
// otherwise each tool attaches its own.
type toolRegistrar struct {
	server *last9mcp.Last9MCPServer
	argsMW *toolArgMiddleware
	served func(string) bool
}

func (g *toolGate) registrar(server *last9mcp.Last9MCPServer) toolRegistrar {
	return toolRegistrar{server: server, argsMW: g.argMiddleware, served: g.served.Allows}
}

// registerTool registers one tool with its own argument middleware.
func registerTool[In, Out any](server *last9mcp.Last9MCPServer, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out], served func(string) bool) error {
	return registerToolWith(toolRegistrar{server: server, served: served}, tool, handler)
}

// registerToolWith registers one admitted tool, trimming description routes to
// unserved tools. The SDK panics on invalid schemas; recover into an error so
// registerAllTools fails fast instead of crashing.
func registerToolWith[In, Out any](r toolRegistrar, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) (err error) {
	// Serve the annotation title as the tool's title too, so clients that read
	// either field show the same name.
	if tool.Title == "" && tool.Annotations != nil {
		tool.Title = tool.Annotations.Title
	}
	tool.Description = prompts.TrimRoutes(tool.Description, r.served)
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("register %q: %v", tool.Name, rec)
		}
	}()
	if normErr := normalizeToolInputSchema[In](tool); normErr != nil {
		return fmt.Errorf("register %q: %w", tool.Name, normErr)
	}
	if tool.OutputSchema == nil && reflect.TypeFor[Out]() != reflect.TypeFor[any]() {
		schema, schemaErr := jsonschema.For[Out](nil)
		if schemaErr != nil {
			return fmt.Errorf("register %q output schema: %w", tool.Name, schemaErr)
		}
		tool.OutputSchema = schema
	}
	if tool.OutputSchema != nil {
		rawSchema, schemaErr := json.Marshal(tool.OutputSchema)
		if schemaErr != nil {
			return fmt.Errorf("register %q output schema: %w", tool.Name, schemaErr)
		}
		var normalized map[string]any
		if schemaErr := json.Unmarshal(rawSchema, &normalized); schemaErr != nil {
			return fmt.Errorf("register %q output schema: %w", tool.Name, schemaErr)
		}
		normalizeSchema(normalized, false)
		nullableMaps(normalized, true)
		tool.OutputSchema = normalized
	}
	if regErr := last9mcp.RegisterInstrumentedTool(r.server, tool, tagSystemErrors(tool.Name, withInstallRefSpan(handler))); regErr != nil {
		return fmt.Errorf("register %q: %w", tool.Name, regErr)
	}
	prep, active, prepErr := buildToolArgPreprocessor[In](tool, r.served)
	if prepErr != nil {
		return fmt.Errorf("register %q: %w", tool.Name, prepErr)
	}
	if active {
		if r.argsMW != nil {
			r.argsMW.byTool[tool.Name] = prep
		} else {
			single := newToolArgMiddleware()
			single.byTool[tool.Name] = prep
			r.server.Server.AddReceivingMiddleware(single.middleware())
		}
	}
	return nil
}

// tagSystemErrors returns an upstream failure as a system_error-tagged result itself:
// the SDK would wrap the error in an untagged result that telemetry counts as user_error.
func tagSystemErrors[In, Out any](toolName string, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		sessionsignals.MarkHandled(ctx)
		result, out, err := handler(ctx, req, in)
		if message, ok := utils.ExpectedEmptyStateMessage(err); ok && alertToolSupportsDisabledState(toolName) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: message}}}, out, nil
		}
		if utils.IsSystemError(err) {
			return utils.ErrorResult(err), out, nil
		}
		return result, out, err
	}
}

// This wrapper records only mcp.install.ref; it adds no prompt, argument, or result data.
func withInstallRefSpan[In, Out any](handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		if ref := installRefForCall(ctx, req); ref != "" {
			trace.SpanFromContext(ctx).SetAttributes(attribute.String("mcp.install.ref", ref))
		}
		return handler(ctx, req, in)
	}
}

func installRefForCall(ctx context.Context, req *mcp.CallToolRequest) string {
	if ref := utils.InstallRefFromContext(ctx); ref != "" {
		return ref
	}
	if req == nil {
		return ""
	}
	if extra := req.GetExtra(); extra != nil && extra.Header != nil {
		return utils.NormalizeInstallRef(extra.Header.Get(utils.InstallRefHeader))
	}
	return ""
}

func alertToolSupportsDisabledState(toolName string) bool {
	switch toolName {
	case "get_alerts", "get_alert_config", "get_alert_groups", "get_alert_rule_state",
		"get_entity_alert_rules", "get_alert_coverage":
		return true
	default:
		return false
	}
}

// registerWriteTool registers a tool that changes Last9 state. verify is the read call
// that shows whether a write landed, starting with the read tool's name; the agent gets
// it whenever a failure leaves the outcome unknown, so a toolset serving the write tool
// must serve that read tool too.
func registerWriteTool[In, Out any](server *last9mcp.Last9MCPServer, gate *toolGate, tool *mcp.Tool, verify string, handler mcp.ToolHandlerFor[In, Out], targetResolvers ...destructiveTargetResolver) error {
	readTool := verifyToolName(verify)
	if readTool == "" {
		return fmt.Errorf("register %q: a write tool needs a verify call", tool.Name)
	}
	if gate.filter.Allows(tool.Name, false) && !gate.filter.Allows(readTool, true) {
		return fmt.Errorf("register %q: its verify tool %q is not in the same toolsets", tool.Name, readTool)
	}
	return registerIfAllowed(server, gate, tool, checkBeforeRetry(tool.Name, verify, handler), targetResolvers...)
}

// verifyToolName returns the read tool a verify call starts with.
func verifyToolName(verify string) string {
	verify = strings.TrimSpace(verify)
	end := strings.IndexFunc(verify, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') })
	if end < 0 {
		return verify
	}
	return verify[:end]
}

// checkBeforeRetry turns an unknown write outcome into a tool error that tells the agent
// how to check it, since retrying blindly can duplicate a create.
func checkBeforeRetry[In, Out any](name, verify string, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		result, out, err := handler(ctx, req, in)
		var unknown *utils.WriteOutcomeUnknownError
		if errors.As(err, &unknown) {
			return utils.ToolErrorResult(fmt.Sprintf("%s may or may not have been applied (%s). Do not retry until you have checked: %s.",
				name, unknown.Cause, verify)), out, nil
		}
		return result, out, err
	}
}

// registerAllTools registers all tools with the MCP server using the new SDK
// pattern and returns the names it served.
func registerAllTools(server *last9mcp.Last9MCPServer, cfg models.Config) (toolsets.Set, error) {
	return registerTools(server, cfg, auth.GetHTTPClient())
}

func registerTools(server *last9mcp.Last9MCPServer, cfg models.Config, client *http.Client) (toolsets.Set, error) {
	surface, err := registerToolsWithAvailable(server, cfg, client)
	return surface.direct, err
}

type registeredToolSurface struct {
	direct    toolsets.Set
	available toolsets.Set
	known     toolsets.Set
	readOnly  map[string]bool
	order     []string
}

func registerToolsWithAvailable(server *last9mcp.Last9MCPServer, cfg models.Config, client *http.Client) (registeredToolSurface, error) {
	gate := newToolGate(cfg.ToolFilter)
	gate.codeMode = cfg.CodeMode
	gate.codeModeDirect = cfg.CodeModeDirectTools
	gate.confirmer.tickets = newTicketSigner(cfg.SigningKeys.Confirmation.Bytes)
	gate.confirmer.disableElicitation = cfg.DisableElicitation
	gate.confirmer.noElicitationRefuse = map[string]func(json.RawMessage) *mcp.CallToolResult{
		"set_loop_lifecycle": loops.NoElicitationLiveRefusal(cfg),
	}
	gate.disableElicitation = cfg.DisableElicitation
	var regErr error
	reg := func(err error) {
		if err != nil && regErr == nil {
			regErr = err
		}
	}

	rangeOutputSchema, schemaErr := structuredRangeOutputSchema()
	reg(schemaErr)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_current_time",
		Annotations: readOnlyTool("Get Current Time"),
		Description: prompts.GetCurrentTimeDescription,
	}, workspace.NewGetCurrentTimeHandler(utils.Now)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:         "get_workspace_overview",
		Annotations:  readOnlyTool("Get Workspace Overview"),
		Description:  prompts.GetWorkspaceOverviewDescription,
		OutputSchema: workspace.WorkspaceOverviewOutputSchema(),
	}, workspace.NewGetWorkspaceOverviewHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "search_docs",
		Meta:        anthropicToolMeta(0, true, nil),
		Annotations: readOnlyTool("Search Last9 Documentation"),
		Description: prompts.SearchDocsDescription,
	}, docs.NewSearchDocsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_resource_link",
		Annotations: readOnlyTool("Get Resource Link"),
		Description: prompts.GetResourceLinkDescription,
	}, deeplink.NewGetResourceLinkHandler(cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "search_ai_knowledge",
		Annotations: readOnlyTool("Search AI Knowledge"),
		Description: prompts.SearchAIKnowledgeDescription,
	}, knowledge.NewSearchAIKnowledgeHandler(client, cfg)))

	// A write, since a report leaves the caller's context for the Last9 team. It changes
	// nothing in the caller's organization, so admit still serves it in read-only mode.
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name: "send_feedback",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Send Feedback",
			DestructiveHint: boolPtr(false),
			OpenWorldHint:   boolPtr(true),
		},
		Description: prompts.SendFeedbackDescription,
	}, feedback.NewSendFeedbackHandler(client, cfg)))

	// Register exceptions tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_exceptions",
		Annotations: readOnlyTool("Get Exceptions"),
		Description: prompts.GetExceptionsInstructions,
	}, withStructuredJSON[traces.GetExceptionsArgs, traces.ExceptionsResult](traces.NewGetExceptionsHandler(client, cfg))))

	// Register service summary tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_summary",
		Meta:        anthropicToolMeta(0, true, nil),
		Annotations: readOnlyTool("Get Service Summary"),
		Description: prompts.GetServiceSummaryDescription,
		InputSchema: apm.GetServiceSummaryInputSchema(),
	}, withStructuredJSON[apm.ServiceSummaryArgs, apm.ServiceSummaryResult](apm.NewServiceSummaryHandler(client, cfg))))

	// Register APM service deviations tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_apm_service_deviations",
		Annotations: readOnlyTool("Get APM Service Deviations"),
		Description: prompts.GetAPMServiceDeviationsDescription,
		InputSchema: apm.GetAPMServiceDeviationsInputSchema(),
	}, apm.NewAPMServiceDeviationsHandler(client, cfg)))

	// Register service environments tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_environments",
		Annotations: readOnlyTool("Get Service Environments"),
		Description: prompts.GetServiceEnvironmentsDescription,
	}, apm.NewServiceEnvironmentsHandler(client, cfg)))

	// Register service performance details tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_performance_details",
		Annotations: readOnlyTool("Get Service Performance Details"),
		Description: prompts.GetServicePerformanceDetails,
	}, apm.NewServicePerformanceDetailsHandler(client, cfg)))

	// Register service operations summary tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_operations_summary",
		Annotations: readOnlyTool("Get Service Operations Summary"),
		Description: prompts.GetServiceOperationsSummaryDescription,
	}, withStructuredJSON[apm.ServiceOperationsSummaryArgs, apm.ServiceOperationsSummaryResponse](apm.NewServiceOperationsSummaryHandler(client, cfg))))

	// Register service dependency graph tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_dependency_graph",
		Annotations: readOnlyTool("Get Service Dependency Graph"),
		Description: prompts.GetServiceDependencyGraphDetails,
	}, apm.NewServiceDependencyGraphHandler(client, cfg)))

	// Register list datasources tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:         "list_datasources",
		Annotations:  readOnlyTool("List Datasources"),
		Description:  prompts.ListDatasourcesDescription,
		OutputSchema: apm.ListDatasourcesOutputSchema(),
	}, apm.NewListDatasourcesHandler(cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_metric_status",
		Annotations: readOnlyTool("Get Metric Liveness and Cadence"),
		Description: prompts.GetMetricStatusDescription,
	}, apm.NewGetMetricStatusHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "describe_metric",
		Annotations: readOnlyTool("Describe APM Metric Query Recipe"),
		Description: prompts.DescribeMetricDescription,
	}, apm.NewDescribeMetricHandler(client, cfg)))

	// Register PromQL range query tool (enhanced with metrics instructions)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:         "prometheus_range_query",
		Annotations:  readOnlyTool("Run PromQL Range Query"),
		Description:  prompts.PromqlRangeQueryDetails,
		InputSchema:  apm.PromqlRangeQueryInputSchema(),
		OutputSchema: rangeOutputSchema,
	}, withStructuredRangeSeries(apm.NewPromqlRangeQueryHandler(client, cfg))))

	// Register PromQL instant query tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "prometheus_instant_query",
		Annotations: readOnlyTool("Run PromQL Instant Query"),
		Description: prompts.PromqlInstantQueryDetails,
		InputSchema: apm.PromqlInstantQueryInputSchema(),
	}, withStructuredSeries[apm.PromqlInstantQueryArgs, apm.PromInstantResponse](apm.NewPromqlInstantQueryHandler(client, cfg))))

	// Register PromQL label values tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "prometheus_label_values",
		Annotations: readOnlyTool("Get Prometheus Label Values"),
		Description: prompts.PromqlLabelValuesQueryDetails,
	}, apm.NewPromqlLabelValuesHandler(client, cfg)))

	// Register PromQL labels tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "prometheus_labels",
		Annotations: readOnlyTool("Get Prometheus Labels"),
		Description: prompts.PromqlLabelsQueryDetails,
	}, apm.NewPromqlLabelsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_log_attributes",
		Annotations: readOnlyTool("Get Log Attributes"),
		Description: prompts.GetLogAttributesDescription,
	}, logs.NewGetLogAttributesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_log_services",
		Annotations: readOnlyTool("Get Log Services"),
		Description: prompts.GetLogServicesDescription,
	}, apm.NewGetLogServicesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_log_attributes_for_pipeline",
		Annotations: readOnlyTool("Get Log Attributes for Pipeline"),
		Description: prompts.GetLogAttributesForPipelineDescription,
	}, logs.NewGetLogAttributesForPipelineHandler(client, cfg)))

	// Register logs tool (enhanced with log query instructions + labels)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_logs",
		Meta:        anthropicToolMeta(0, true, nil),
		Annotations: readOnlyTool("Get Logs"),
		Description: prompts.GetLogsDescription,
		InputSchema: logs.GetLogsInputSchema(),
	}, withLogExplorer(logs.NewGetLogsHandler(client, cfg))))

	// Register service logs tool
	serviceLogsHandler := logs.NewGetServiceLogsHandler(client, cfg)
	if !gate.disableElicitation {
		serviceLogsHandler = disambiguateService(serviceDisambiguator[logs.GetServiceLogsArgs, any]{
			confirmer: gate.confirmer,
			toolName:  "get_service_logs",
			next:      serviceLogsHandler,
			resolve:   suggest.NewServiceNameResolver(client, cfg),
		})
	}
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_logs",
		Meta:        anthropicToolMeta(32000, false, mcp.Meta{"last9/coverage": true}),
		Annotations: readOnlyTool("Get Service Logs"),
		Description: prompts.GetServiceLogsDescription,
		InputSchema: logs.GetServiceLogsInputSchema(),
	}, withLogExplorer(serviceLogsHandler)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_related_logs",
		Annotations: readOnlyTool("Get Related Logs"),
		Description: prompts.GetRelatedLogsDescription,
	}, logs.NewGetRelatedLogsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_log_patterns",
		Annotations: readOnlyTool("Get Log Patterns"),
		Description: prompts.GetLogPatternsDescription,
		InputSchema: logs.GetLogPatternsInputSchema(),
	}, logs.NewGetLogPatternsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_emerging_log_patterns",
		Annotations: readOnlyTool("Get Emerging Log Patterns"),
		Description: prompts.GetEmergingLogPatternsDescription,
		InputSchema: logs.GetEmergingLogPatternsInputSchema(),
	}, logs.NewGetEmergingLogPatternsHandler(client, cfg)))

	// Register drop rules tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_drop_rules",
		Annotations: readOnlyTool("Get Log Drop Rules"),
		Description: prompts.GetDropRulesDescription,
	}, logs.NewGetDropRulesHandler(client, cfg)))

	// Register add drop rule tool
	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "add_drop_rule",
		Annotations: writeTool("Add Log Drop Rule", true, false),
		Description: prompts.AddDropRuleDescription,
	}, "get_drop_rules, looking for a rule with the name you passed",
		logs.NewAddDropRuleHandler(client, cfg)))

	// Register remapping rules tools
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_remapping_rules",
		Annotations: readOnlyTool("Get Remapping Rules"),
		Description: prompts.GetRemappingRulesDescription,
	}, remapping.NewGetRemappingRulesHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "add_remapping_rule",
		Annotations: writeTool("Add Remapping Rule", false, false),
		Description: prompts.AddRemappingRuleDescription,
	}, "get_remapping_rules with the same rule_type, looking for a rule with the name you passed",
		remapping.NewAddRemappingRuleHandler(client, cfg)))

	// Register notification channels tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_notification_channels",
		Annotations: readOnlyTool("Get Notification Channels"),
		Description: prompts.GetNotificationChannelsDescription,
	}, alerting.NewGetNotificationChannelsHandler(client, cfg)))

	// Register alert config tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alert_config",
		Annotations: readOnlyTool("Get Alert Config"),
		Description: prompts.GetAlertConfigDescription,
	}, alerting.NewGetAlertConfigHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_alert",
		Annotations: writeTool("Create Alert", false, false),
		Description: prompts.CreateAlertDescription,
	}, "get_alert_config with rule_name set to the rule_name you passed, following any cursor to the last page (if you passed none, get_entity_alert_rules for entity_id)",
		alerting.NewCreateAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "update_alert",
		Annotations: writeTool("Update Alert", true, true),
		Description: prompts.UpdateAlertDescription,
	}, "get_entity_alert_rules for entity_id, comparing the rule to the alert_rule you sent (an update may replace the rule id)",
		alerting.NewUpdateAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "patch_alert",
		Annotations: writeTool("Patch Alert", true, true),
		Description: prompts.PatchAlertDescription,
	}, "get_entity_alert_rules for entity_id, checking the fields you changed on rule id",
		alerting.NewPatchAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "delete_alert",
		Annotations: writeTool("Delete Alert", true, true),
		Description: prompts.DeleteAlertDescription,
	}, "get_entity_alert_rules for entity_id; rule id is no longer listed if the delete landed",
		alerting.NewDeleteAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "mute_alert_group",
		Annotations: writeTool("Mute Alert Group", true, true),
		Description: prompts.MuteAlertGroupDescription,
	}, "get_entity_alert_rules for entity_id, checking mute_until on its rules",
		alerting.NewMuteAlertGroupHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "acknowledge_alert",
		Annotations: writeTool("Acknowledge Alert", false, true),
		Description: prompts.AcknowledgeAlertDescription,
	}, "get_alerts, checking the claim on this alert",
		alerting.NewAcknowledgeAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "reassign_alert",
		Annotations: writeTool("Reassign Alert", false, true),
		Description: prompts.ReassignAlertDescription,
	}, "get_alerts, checking the claim owner on this alert",
		alerting.NewReassignAlertHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_notification_channel",
		Annotations: writeTool("Create Notification Channel", false, false),
		Description: prompts.CreateNotificationChannelDescription,
		InputSchema: alerting.CreateNotificationChannelInputSchema(),
	}, "get_notification_channels with scope=channels, looking for a channel with the name you passed",
		alerting.NewCreateNotificationChannelHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "attach_notification_channel",
		Annotations: writeTool("Attach Notification Channel", false, true),
		Description: prompts.AttachNotificationChannelDescription,
	}, "get_notification_channels with scope=attached, looking for channel_id on alert_group_id",
		alerting.NewAttachNotificationChannelHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "detach_notification_channel",
		Annotations: writeTool("Detach Notification Channel", true, true),
		Description: prompts.DetachNotificationChannelDescription,
	}, "get_notification_channels with scope=attached; attachment_id is no longer listed if the detach landed",
		alerting.NewDetachNotificationChannelHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "delete_notification_channel",
		Annotations: writeTool("Delete Notification Channel", true, false),
		Description: prompts.DeleteNotificationChannelDescription,
	}, "get_notification_channels with scope=channels; channel_id is no longer listed if the delete landed",
		alerting.NewDeleteNotificationChannelHandler(client, cfg), deleteNotificationChannelTargetResolver(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "validate_alert_expression",
		Annotations: readOnlyTool("Validate Alert Expression"),
		Description: prompts.ValidateAlertExpressionDescription,
	}, alerting.NewValidateAlertExpressionHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "recommend_alert_config",
		Annotations: readOnlyTool("Recommend Alert Config"),
		Description: prompts.RecommendAlertConfigDescription,
	}, alerting.NewRecommendAlertConfigHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alert_groups",
		Annotations: readOnlyTool("Get Alert Groups"),
		Description: prompts.GetAlertGroupsDescription,
	}, alerting.NewGetAlertGroupsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alert_coverage",
		Annotations: readOnlyTool("Get Alert Coverage"),
		Description: prompts.GetAlertCoverageDescription,
	}, alerting.NewGetAlertCoverageHandler(client, cfg)))

	// Register entity alert rules tool (entity-scoped, includes expression_args and resolved PromQL)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_entity_alert_rules",
		Annotations: readOnlyTool("Get Entity Alert Rules"),
		Description: prompts.GetEntityAlertRulesDescription,
	}, alerting.NewGetEntityAlertRulesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_entity_kpis",
		Annotations: readOnlyTool("Get Entity KPIs"),
		Description: prompts.GetEntityKPIsDescription,
	}, alerting.NewGetEntityKPIsHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_kpi",
		Annotations: writeTool("Create KPI", false, false),
		Description: prompts.CreateKPIDescription,
	}, "get_entity_kpis for entity_id, looking for a KPI with the name you passed",
		alerting.NewCreateKPIHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_alert_group",
		Annotations: writeTool("Create Alert Group", false, false),
		Description: prompts.CreateAlertGroupDescription,
	}, "get_alert_groups with alert_group_name set to the name you passed",
		alerting.NewCreateAlertGroupHandler(client, cfg)))

	// Register describe alert chart tool (read-only enumerate of alertable signals on a covered Discover chart)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "describe_alert_chart",
		Annotations: readOnlyTool("Describe Alert Chart"),
		Description: prompts.DescribeAlertChartDescription,
	}, alerting.NewDescribeAlertChartHandler(client, cfg)))

	// Register get alert evidence tool (read-only episode attribution)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alert_evidence",
		Annotations: readOnlyTool("Get Alert Evidence"),
		Description: prompts.GetAlertEvidenceDescription,
	}, alerting.NewGetAlertEvidenceHandler(client, cfg)))

	// Register create alert from chart tool (one-call static-threshold rule from chart identity)
	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_alert_from_chart",
		Annotations: writeTool("Create Alert From Chart", false, false),
		Description: prompts.CreateAlertFromChartDescription,
	}, "get_alert_config with rule_name set to the name you passed, following any cursor to the last page; if it finds the rule, it was not disabled and can fire: run patch_alert with its Entity ID, id and is_disabled=true",
		alerting.NewCreateAlertFromChartHandler(client, cfg)))

	// Register alerts tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alerts",
		Meta:        anthropicToolMeta(0, true, nil),
		Annotations: readOnlyTool("Get Alerts"),
		Description: prompts.GetAlertsDescription,
		InputSchema: alerting.GetAlertsInputSchema(),
	}, withStructuredJSON[alerting.GetAlertsArgs, alerting.AlertsResponse](alerting.NewGetAlertsHandler(client, cfg))))

	// Register get alert rule state tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_alert_rule_state",
		Annotations: readOnlyTool("Get Alert Rule State"),
		Description: prompts.GetAlertRuleStateDescription,
		InputSchema: alerting.AlertRuleStateInputSchema(),
	}, alerting.NewAlertRuleStateHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_trace_attributes",
		Annotations: readOnlyTool("Get Trace Attributes"),
		Description: prompts.GetTraceAttributesDescription,
	}, traces.NewGetTraceAttributesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_trace_attributes_for_pipeline",
		Annotations: readOnlyTool("Get Trace Attributes for Pipeline"),
		Description: prompts.GetTraceAttributesForPipelineDescription,
	}, traces.NewGetTraceAttributesForPipelineHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_trace_attribute_values",
		Annotations: readOnlyTool("Get Trace Attribute Values"),
		Description: prompts.GetTraceAttributeValuesDescription,
	}, traces.NewGetTraceAttributeValuesHandler(client, cfg)))

	// Register get traces tool (enhanced with trace query instructions)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_traces",
		Annotations: readOnlyTool("Get Traces"),
		Description: prompts.GetTracesDescription,
		InputSchema: traces.GetTracesInputSchema(),
	}, traces.NewGetTracesHandler(client, cfg)))

	// Register service traces tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_traces",
		Annotations: readOnlyTool("Get Service Traces"),
		Description: prompts.GetServiceTracesDescription,
		InputSchema: traces.GetServiceTracesInputSchema(),
	}, traces.GetServiceTracesHandler(client, cfg)))

	// Register bounded cohort attribute deviation tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_trace_attribute_deviations",
		Annotations: readOnlyTool("Get Trace Attribute Deviations"),
		Description: prompts.GetTraceAttributeDeviationsDescription,
	}, traces.NewGetTraceAttributeDeviationsHandler(client, cfg)))

	// Register exact-trace waterfall tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_trace_waterfall",
		Annotations: readOnlyTool("Get Trace Waterfall"),
		Description: prompts.GetTraceWaterfallDescription,
		InputSchema: traces.GetTraceWaterfallInputSchema(),
	}, withTraceWaterfallApp(traces.NewGetTraceWaterfallHandler(client, cfg))))

	// Register change events tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_change_events",
		Annotations: readOnlyTool("Get Change Events"),
		Description: prompts.GetChangeEventsDescription,
	}, change_events.NewGetChangeEventsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "analyze_change_impact",
		Annotations: readOnlyTool("Analyze Change Impact"),
		Description: prompts.AnalyzeChangeImpactDescription,
	}, changeimpact.NewAnalyzeChangeImpactHandler(client, cfg)))

	// Register database discovery tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_databases",
		Annotations: readOnlyTool("Get Databases"),
		Description: prompts.GetDatabasesDescription,
	}, apm.NewGetDatabasesHandler(client, cfg)))

	// Register database slow queries tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_database_slow_queries",
		Annotations: readOnlyTool("Get Database Slow Queries"),
		Description: prompts.GetDatabaseSlowQueriesDescription,
	}, apm.NewGetDatabaseSlowQueriesHandler(client, cfg)))

	// Register database query patterns tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_database_queries",
		Annotations: readOnlyTool("Get Database Queries"),
		Description: prompts.GetDatabaseQueriesDescription,
	}, apm.NewGetDatabaseQueriesHandler(client, cfg)))

	// Register database server-side metrics tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_database_server_metrics",
		Annotations: readOnlyTool("Get Database Server Metrics"),
		Description: prompts.GetDatabaseServerMetricsDescription,
	}, apm.NewGetDatabaseServerMetricsHandler(client, cfg)))

	// Register did_you_mean tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "did_you_mean",
		Annotations: readOnlyTool("Suggest Matching Names"),
		Description: prompts.DidYouMeanDescription,
	}, suggest.NewDidYouMeanHandler(client, cfg)))

	// Register service profile tool
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_service_profile",
		Annotations: readOnlyTool("Get Service Profile"),
		Description: prompts.GetServiceProfileDescription,
	}, apm.NewGetServiceProfileHandler(client, cfg)))

	// Continuous profiling tools (query_range/json)
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_profile_services",
		Annotations: readOnlyTool("Get Profiled Services"),
		Description: prompts.GetProfileServicesDescription,
	}, profiles.NewGetProfileServicesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_flamegraph",
		Annotations: readOnlyTool("Get Flame Graph"),
		Description: prompts.GetFlamegraphDescription,
	}, profiles.NewGetFlamegraphHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_top_functions",
		Annotations: readOnlyTool("Get Top Functions"),
		Description: prompts.GetTopFunctionsDescription,
	}, profiles.NewGetTopFunctionsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_profile_summary",
		Annotations: readOnlyTool("Get Profile Summary"),
		Description: prompts.GetProfileSummaryDescription,
	}, profiles.NewGetProfileSummaryHandler(client, cfg)))

	// Real User Monitoring tools
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_rum_applications",
		Annotations: readOnlyTool("List RUM Applications"),
		Description: prompts.ListRUMApplicationsDescription,
	}, rum.NewListRUMApplicationsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_summary",
		Annotations: readOnlyTool("Get RUM Summary"),
		Description: prompts.GetRUMSummaryDescription,
	}, rum.NewGetRUMSummaryHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_errors",
		Annotations: readOnlyTool("Get RUM Errors"),
		Description: prompts.GetRUMErrorsDescription,
	}, rum.NewGetRUMErrorsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_setup",
		Annotations: readOnlyTool("Get RUM Setup"),
		Description: prompts.GetRUMSetupDescription,
	}, rum.NewGetRUMSetupHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_vitals_breakdown",
		Annotations: readOnlyTool("Get RUM Vitals Breakdown"),
		Description: prompts.GetRUMVitalsBreakdownDescription,
	}, rum.NewGetRUMVitalsBreakdownHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "search_rum_sessions",
		Annotations: readOnlyTool("Search RUM Sessions"),
		Description: prompts.SearchRUMSessionsDescription,
	}, rum.NewSearchRUMSessionsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_session",
		Annotations: readOnlyTool("Get RUM Session"),
		Description: prompts.GetRUMSessionDescription,
	}, rum.NewGetRUMSessionHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_rum_network",
		Annotations: readOnlyTool("Get RUM Network"),
		Description: prompts.GetRUMNetworkDescription,
	}, rum.NewGetRUMNetworkHandler(client, cfg)))

	// Register dashboard tools
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_dashboards",
		Annotations: readOnlyTool("List Dashboards"),
		Description: prompts.ListDashboardsDescription,
	}, dashboards.NewListDashboardsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_dashboard",
		Annotations: readOnlyTool("Get Dashboard"),
		Description: prompts.GetDashboardDescription,
		InputSchema: dashboards.GetDashboardInputSchema(),
	}, dashboards.NewGetDashboardHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "validate_dashboard",
		Annotations: readOnlyTool("Validate Dashboard"),
		Description: prompts.ValidateDashboardDescription,
		InputSchema: dashboards.GetValidateDashboardInputSchema(),
	}, dashboards.NewValidateDashboardHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "preview_dashboard",
		Annotations: readOnlyTool("Preview Dashboard"),
		Description: prompts.PreviewDashboardDescription,
	}, dashboards.NewPreviewDashboardHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_dashboard",
		Annotations: writeTool("Create Dashboard", false, false),
		Description: prompts.CreateDashboardDescription,
		InputSchema: dashboards.GetCreateDashboardInputSchema(),
	}, "list_dashboards with name set to the name you passed",
		dashboards.NewCreateDashboardHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "update_dashboard",
		Annotations: writeTool("Update Dashboard", true, true),
		Description: prompts.UpdateDashboardDescription,
		InputSchema: dashboards.GetUpdateDashboardInputSchema(),
	}, "get_dashboard for id, comparing it to the dashboard you sent",
		dashboards.NewUpdateDashboardHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "patch_dashboard",
		Annotations: writeTool("Patch Dashboard", true, false),
		Description: prompts.PatchDashboardDescription,
	}, "get_dashboard for id, checking the panels your ops targeted",
		dashboards.NewPatchDashboardHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "delete_dashboard",
		Annotations: writeTool("Delete Dashboard", true, true),
		Description: prompts.DeleteDashboardDescription,
	}, "get_dashboard for id; a not-found error means the delete landed",
		dashboards.NewDeleteDashboardHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "set_dashboard_lock",
		Annotations: writeTool("Set Dashboard Lock", false, true),
		Description: prompts.SetDashboardLockDescription,
	}, "get_dashboard for id; its locked field shows the current state",
		dashboards.NewSetDashboardLockHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_dashboard_snapshots",
		Annotations: readOnlyTool("List Dashboard Snapshots"),
		Description: prompts.ListDashboardSnapshotsDescription,
	}, dashboards.NewListDashboardSnapshotsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_dashboard_snapshot",
		Annotations: readOnlyTool("Get Dashboard Snapshot"),
		Description: prompts.GetDashboardSnapshotDescription,
	}, dashboards.NewGetDashboardSnapshotHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "delete_dashboard_snapshot",
		Annotations: writeTool("Delete Dashboard Snapshot", true, true),
		Description: prompts.DeleteDashboardSnapshotDescription,
	}, "get_dashboard_snapshot for id; it reports not found if the delete landed",
		dashboards.NewDeleteDashboardSnapshotHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_loops_status",
		Annotations: readOnlyTool("Get Loops Status"),
		Description: prompts.GetLoopsStatusDescription,
	}, loops.NewGetLoopsStatusHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_loop_templates",
		Annotations: readOnlyTool("List Loop Templates"),
		Description: prompts.ListLoopTemplatesDescription,
	}, loops.NewListLoopTemplatesHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_loops",
		Annotations: readOnlyTool("List Loops"),
		Description: prompts.ListLoopsDescription,
	}, loops.NewListLoopsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_loop",
		Annotations: readOnlyTool("Get Loop"),
		Description: prompts.GetLoopDescription,
	}, loops.NewGetLoopHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "get_loop_run",
		Annotations: readOnlyTool("Get Loop Run"),
		Description: prompts.GetLoopRunDescription,
	}, loops.NewGetLoopRunHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_loop",
		Annotations: writeTool("Create Loop", false, false),
		Description: prompts.CreateLoopDescription,
	}, "list_loops with query set to the loop name",
		loops.NewCreateLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_alert_investigation_loop",
		Annotations: writeTool("Create Alert Investigation Loop", false, false),
		Description: prompts.CreateAlertInvestigationLoopDescription,
	}, "list_loops with query set to the loop name",
		loops.NewCreateAlertInvestigationLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_dashboard_report_loop",
		Annotations: writeTool("Create Dashboard Report Loop", false, false),
		Description: prompts.CreateDashboardReportLoopDescription,
	}, "list_loops with query set to the loop name",
		loops.NewCreateDashboardReportLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "create_alert_health_loop",
		Annotations: writeTool("Create Alert Health Loop", false, false),
		Description: prompts.CreateAlertHealthLoopDescription,
	}, "list_loops with query set to the loop name",
		loops.NewCreateAlertHealthLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "update_loop",
		Annotations: writeTool("Update Loop", false, true),
		Description: prompts.UpdateLoopDescription,
		InputSchema: loops.UpdateLoopInputSchema(),
	}, "get_loop for loop_id; its name, description, throttle and version show whether the change landed",
		loops.NewUpdateLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "set_loop_lifecycle",
		Annotations: writeTool("Set Loop Lifecycle", false, true),
		Description: prompts.SetLoopLifecycleDescription,
	}, "get_loop for loop_id; its status, enabled, action_mode and version show whether the change landed",
		loops.NewSetLoopLifecycleHandler(client, cfg), loopVersionResolver(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "list_loop_runbooks",
		Annotations: readOnlyTool("List Loop Runbooks"),
		Description: prompts.ListLoopRunbooksDescription,
	}, loops.NewListLoopRunbooksHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "preview_loop",
		Annotations: writeTool("Preview Loop", false, false),
		Description: prompts.PreviewLoopDescription,
		InputSchema: loops.PreviewLoopInputSchema(),
	}, "list_loops to confirm no draft was saved",
		loops.NewPreviewLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "run_loop",
		Annotations: writeTool("Run Loop", false, false),
		Description: prompts.RunLoopDescription,
	}, "get_loop for loop_id; its last_run shows whether the run started",
		loops.NewRunLoopHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "run_loop_runbook",
		Annotations: writeTool("Run Loop Runbook", false, false),
		Description: prompts.RunLoopRunbookDescription,
	}, "list_loops or get_loop to confirm the runbook's last_run started",
		loops.NewRunLoopRunbookHandler(client, cfg)))

	reg(registerWriteTool(server, gate, &mcp.Tool{
		Name:        "delete_loop",
		Annotations: writeTool("Delete Loop", true, true),
		Description: prompts.DeleteLoopDescription,
	}, "get_loop for loop_id; a not-found error means the delete landed",
		loops.NewDeleteLoopHandler(client, cfg)))

	// Register Grafana read tools
	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "grafana_search_dashboards",
		Annotations: readOnlyTool("Search Grafana Dashboards"),
		Description: prompts.GrafanaSearchDashboardsDescription,
	}, grafana.NewSearchDashboardsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "grafana_get_dashboard",
		Annotations: readOnlyTool("Get Grafana Dashboard"),
		Description: prompts.GrafanaGetDashboardDescription,
	}, grafana.NewGetDashboardHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "grafana_list_folders",
		Annotations: readOnlyTool("List Grafana Folders"),
		Description: prompts.GrafanaListFoldersDescription,
	}, grafana.NewListFoldersHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "grafana_list_folder_dashboards",
		Annotations: readOnlyTool("List Grafana Folder Dashboards"),
		Description: prompts.GrafanaListFolderDashboardsDescription,
	}, grafana.NewListFolderDashboardsHandler(client, cfg)))

	reg(registerIfAllowed(server, gate, &mcp.Tool{
		Name:        "grafana_list_datasources",
		Annotations: readOnlyTool("List Grafana Datasources"),
		Description: prompts.GrafanaListDatasourcesDescription,
	}, grafana.NewListDatasourcesHandler(client, cfg)))

	reg(gate.checkAllowWrite())
	reg(gate.checkCodeModeDirect())
	if regErr != nil {
		return registeredToolSurface{}, regErr
	}
	gate.deferArgMiddleware = true
	if err := gate.registerAdmitted(); err != nil {
		return registeredToolSurface{}, err
	}
	if gate.codeMode {
		if err := registerCodeModeTools(server, gate); err != nil {
			return registeredToolSurface{}, err
		}
	}
	gate.attachArgMiddleware(server)
	available := gate.served
	if gate.codeMode {
		available = make(toolsets.Set, len(gate.served)+2)
		for name := range gate.served {
			available[name] = struct{}{}
		}
		available["search_tools"] = struct{}{}
		available["execute_code"] = struct{}{}
	}
	known := make(toolsets.Set, len(gate.readOnly))
	for name := range gate.readOnly {
		known[name] = struct{}{}
	}
	direct := gate.directlyServed()
	readOnly := make(map[string]bool, len(direct)+2)
	for name := range direct {
		readOnly[name] = gate.readOnly[name] && name != "send_feedback"
	}
	if gate.codeMode {
		readOnly["search_tools"] = true
		readOnly["execute_code"] = true
	}
	return registeredToolSurface{
		direct:    direct,
		available: available,
		known:     known,
		readOnly:  readOnly,
		order:     gate.directlyServedOrder(),
	}, nil
}
