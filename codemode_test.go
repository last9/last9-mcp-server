package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/codemode"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchToolsSchemaAndDescriptionShareLimit(t *testing.T) {
	schema, err := searchToolsInputSchema()
	if err != nil {
		t.Fatalf("search_tools schema: %v", err)
	}
	limit := schema.Properties["limit"]
	if limit.Maximum == nil || *limit.Maximum != codemode.SearchToolsMaxResults {
		t.Fatalf("limit maximum = %v, want %d", limit.Maximum, codemode.SearchToolsMaxResults)
	}
	if !strings.Contains(prompts.SearchToolsDescription, "maximum 500") {
		t.Fatalf("search_tools description does not document maximum %d", codemode.SearchToolsMaxResults)
	}
	if !strings.Contains(prompts.SearchToolsDescription, "Start with `names` or `signatures`") {
		t.Fatal("search_tools description does not guide callers toward compact discovery")
	}
	detail := schema.Properties["detail_level"]
	if got := fmt.Sprint(detail.Enum); got != "[names signatures full]" {
		t.Fatalf("detail_level enum = %s", got)
	}
}

func TestCodeModePreservesExistingStructuredContent(t *testing.T) {
	cfg := models.Config{Datasources: []models.DatasourceInfo{{Name: "prod", IsDefault: true}}}
	handler := apm.NewListDatasourcesHandler(cfg)
	direct, _, err := handler(context.Background(), &mcp.CallToolRequest{}, apm.ListDatasourcesArgs{})
	if err != nil {
		t.Fatalf("direct list_datasources: %v", err)
	}
	if direct.StructuredContent == nil {
		t.Fatal("production handler returned no structured content")
	}

	tool := &mcp.Tool{Name: "list_datasources", OutputSchema: apm.ListDatasourcesOutputSchema()}
	entry, err := buildCodeModeEntry(tool, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}
	result, err := entry.Call(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("Code Mode list_datasources: %v", err)
	}
	if result.StructuredContent == nil {
		t.Fatal("Code Mode discarded the production handler's structured content")
	}
}

type codeModeValidationArgs struct {
	Name   string `json:"name"`
	Mode   string `json:"mode,omitempty"`
	Nested struct {
		Count int `json:"count"`
	} `json:"nested,omitempty"`
}

func TestCodeModeValidatesInnerToolArgumentsBeforeCallingHandler(t *testing.T) {
	var calls atomic.Int64
	handler := func(context.Context, *mcp.CallToolRequest, codeModeValidationArgs) (*mcp.CallToolResult, any, error) {
		calls.Add(1)
		return &mcp.CallToolResult{}, nil, nil
	}
	tool := &mcp.Tool{
		Name: "get_example",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string"},
				"mode": map[string]any{"type": "string", "enum": []any{"brief", "full"}},
				"nested": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"count": map[string]any{"type": "integer"}},
					"additionalProperties": false,
				},
			},
			"required":             []any{"name"},
			"additionalProperties": false,
		},
	}
	entry, err := buildCodeModeEntry(tool, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}

	invalid := []map[string]any{
		{"stat": "firing"},
		{"mode": "brief"},
		{"name": "example", "mode": "unknown"},
		{"name": "example", "nested": map[string]any{"count": "many"}},
		{"name": "example", "nested": map[string]any{"count": 1, "extra": true}},
	}
	for _, args := range invalid {
		result, callErr := entry.Call(context.Background(), args)
		if callErr != nil {
			t.Fatalf("Call(%v): %v", args, callErr)
		}
		if result == nil || !result.IsError {
			t.Errorf("Call(%v) result = %+v, want tool error", args, result)
		}
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("handler calls = %d, want 0", got)
	}
}

func TestCodeModePreservesRequestMetadataForInnerTools(t *testing.T) {
	var receivedZone string
	handler := func(_ context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
		receivedZone, _ = req.Params.Meta["last9/client-timezone"].(string)
		return &mcp.CallToolResult{}, nil, nil
	}
	entry, err := buildCodeModeEntry(&mcp.Tool{Name: "get_logs"}, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}
	exec := codemode.NewExecutor(codemode.NewRegistry([]codemode.ToolEntry{entry}), codemode.Limits{})
	execute := codemode.NewExecuteCodeHandler(exec)
	result, _, err := execute(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"},
	}}, codemode.ExecuteCodeArgs{Code: `return last9.get_logs({});`})
	if err != nil {
		t.Fatalf("execute_code: %v", err)
	}
	if result.IsError {
		t.Fatalf("execute_code result: %+v: %s", result, result.Content[0].(*mcp.TextContent).Text)
	}
	if receivedZone != "Asia/Kolkata" {
		t.Fatalf("inner request timezone = %q, want Asia/Kolkata", receivedZone)
	}
}

func TestCodeModeEvidenceUsesValidatedArguments(t *testing.T) {
	type args struct {
		Count int `json:"count"`
	}
	handler := func(context.Context, *mcp.CallToolRequest, args) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil, nil
	}
	entry, err := buildCodeModeEntry(&mcp.Tool{Name: "get_example", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"count": map[string]any{"type": "integer"}},
	}}, handler, func(string) bool { return true })
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}
	execute := codemode.NewExecuteCodeHandler(codemode.NewExecutor(codemode.NewRegistry([]codemode.ToolEntry{entry}), codemode.Limits{}))
	result, _, err := execute(context.Background(), nil, codemode.ExecuteCodeArgs{Code: `return last9.get_example({count: "42"});`})
	if err != nil || result.IsError {
		t.Fatalf("execute_code: err=%v result=%+v", err, result)
	}
	evidence := result.StructuredContent.(codemode.ExecuteCodeEvidence)
	if got := evidence.Calls[0].Arguments["count"]; got != float64(42) {
		t.Fatalf("validated count = %#v, want 42", got)
	}
}

func TestExecuteCodeStopsWithStoredHTTPRequest(t *testing.T) {
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	detached := context.WithValue(context.Background(), requestLifetimeKey{}, requestCtx)
	handler := newExecuteCodeHandler(
		codemode.NewExecutor(codemode.NewRegistry(nil), codemode.Limits{Timeout: time.Second}),
	)

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = handler(detached, nil, codemode.ExecuteCodeArgs{Code: `while (true) {}`})
	}()
	t.Cleanup(cancelRequest)
	time.Sleep(50 * time.Millisecond)
	cancelRequest()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("execute_code worker remained live after its HTTP request ended")
	}
}

func TestExecuteCodeDeadlineKeepsCallTrace(t *testing.T) {
	reg := codemode.NewRegistry([]codemode.ToolEntry{{
		Name: "get_ok",
		Call: func(context.Context, map[string]any) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"ok":true}`}}}, nil
		},
	}})
	handler := withCallDeadline(500*time.Millisecond, true,
		codemode.NewExecuteCodeHandler(codemode.NewExecutor(reg, codemode.Limits{})))

	result, _, err := handler(context.Background(), nil, codemode.ExecuteCodeArgs{Code: `last9.get_ok({}); while (true) {}`})
	if err != nil {
		t.Fatalf("execute_code: %v", err)
	}
	if !result.IsError {
		t.Fatal("execute_code past its deadline was not returned as a tool error")
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatalf("marshal structuredContent: %v", err)
	}
	var evidence codemode.ExecuteCodeEvidence
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatalf("unmarshal structuredContent: %v", err)
	}
	if len(evidence.Calls) != 1 || evidence.Calls[0].Tool != "get_ok" {
		t.Fatalf("structuredContent = %s, want the get_ok call trace", raw)
	}
}

func TestCodeModeDumpToolsSurface(t *testing.T) {
	var stdBuf, codeBuf, roCodeBuf bytes.Buffer
	if err := dumpTools(&stdBuf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools standard: %v", err)
	}
	if err := dumpToolsWithMode(&codeBuf, toolsets.Filter{}, true); err != nil {
		t.Fatalf("dumpTools code mode: %v", err)
	}
	if err := dumpToolsWithMode(&roCodeBuf, toolsets.Filter{ReadOnly: true}, true); err != nil {
		t.Fatalf("dumpTools read-only code mode: %v", err)
	}

	var stdOut, codeOut, roCodeOut struct {
		Tools        []*mcp.Tool `json:"tools"`
		Instructions string      `json:"instructions"`
	}
	for _, pair := range []struct {
		raw []byte
		dst any
	}{
		{stdBuf.Bytes(), &stdOut},
		{codeBuf.Bytes(), &codeOut},
		{roCodeBuf.Bytes(), &roCodeOut},
	} {
		if err := json.Unmarshal(pair.raw, pair.dst); err != nil {
			t.Fatalf("unmarshal dump: %v", err)
		}
	}

	// Read-only code mode serves search_tools, execute_code, and send_feedback (kept outside sandbox).
	if len(roCodeOut.Tools) != 3 {
		t.Fatalf("read-only code mode tools = %d, want 3", len(roCodeOut.Tools))
	}
	if roCodeOut.Tools[0].Name != "execute_code" || roCodeOut.Tools[1].Name != "search_tools" || roCodeOut.Tools[2].Name != "send_feedback" {
		t.Fatalf("read-only code mode tool names = [%s, %s, %s], want [execute_code, search_tools, send_feedback]",
			roCodeOut.Tools[0].Name, roCodeOut.Tools[1].Name, roCodeOut.Tools[2].Name)
	}

	// Full code mode keeps write tools directly on tools/list alongside search_tools + execute_code.
	codeNames := map[string]bool{}
	for _, tl := range codeOut.Tools {
		codeNames[tl.Name] = true
	}
	for _, want := range []string{"search_tools", "execute_code", "create_dashboard", "add_drop_rule"} {
		if !codeNames[want] {
			t.Errorf("code mode missing expected direct tool %q", want)
		}
	}
	for _, hidden := range []string{"get_logs", "get_traces", "prometheus_range_query", "list_datasources"} {
		if codeNames[hidden] {
			t.Errorf("code mode should hide read-only tool %q behind execute_code", hidden)
		}
	}
	if !strings.Contains(codeOut.Instructions, "## Code mode") {
		t.Error("code mode instructions missing Code mode section")
	}
	executeTool := roCodeOut.Tools[0]
	schema, ok := executeTool.OutputSchema.(map[string]any)
	if !ok || schema["type"] != "object" {
		t.Fatalf("execute_code output schema = %#v, want object schema", executeTool.OutputSchema)
	}
	for _, gap := range strictGaps(schema, " output", false) {
		t.Errorf("execute_code%s", gap)
	}
	searchSchema, err := json.Marshal(roCodeOut.Tools[1].InputSchema)
	if err != nil {
		t.Fatalf("marshal search_tools input schema: %v", err)
	}
	if !bytes.Contains(searchSchema, []byte("1-500")) {
		t.Fatalf("search_tools input schema does not advertise limit 1-500: %s", searchSchema)
	}
	if strings.Contains(codeOut.Instructions, "Configured direct tools") {
		t.Error("code mode instructions claim direct tools remain when none are configured")
	}
	if roCodeBuf.Len() >= stdBuf.Len()/10 {
		t.Errorf("expected read-only code mode dump (%d bytes) to be <10%% of standard dump (%d bytes)",
			roCodeBuf.Len(), stdBuf.Len())
	}
}

func TestCodeModeEndToEndSearchAndExecute(t *testing.T) {
	cfg := models.Config{
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
		Datasources: []models.DatasourceInfo{
			{Name: "prod-metrics", IsDefault: true},
			{Name: "staging-metrics", IsDefault: false},
		},
		CodeMode:            true,
		CodeModeDirectTools: toolsets.Set{"list_datasources": {}},
		ToolFilter:          toolsets.Filter{ReadOnly: true},
	}
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatalf("buildServer: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer session.Close()
	if !strings.Contains(session.InitializeResult().Instructions, "Configured direct tools also remain on `tools/list`") {
		t.Error("code mode instructions omit configured direct tools")
	}

	var directNames []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		directNames = append(directNames, tool.Name)
	}
	if !slices.Contains(directNames, "list_datasources") {
		t.Fatalf("direct code-mode tools = %v, want list_datasources", directNames)
	}

	// 1. Discover list_datasources via search_tools.
	searchRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "search_tools",
		Arguments: map[string]any{"query": "list_datasources"},
	})
	if err != nil || searchRes.IsError {
		t.Fatalf("search_tools failed: err=%v res=%+v", err, searchRes)
	}
	searchText := searchRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(searchText, "last9.list_datasources") {
		t.Fatalf("search_tools output missing signature: %s", searchText)
	}
	if !strings.Contains(searchText, `) =\u003e `) || !strings.Contains(searchText, "is_default") {
		t.Fatalf("search_tools output missing typed return: %s", searchText)
	}

	// 2. Call list_datasources and filter inside execute_code.
	execRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "execute_code",
		Arguments: map[string]any{
			"code": `
				const ds = last9.list_datasources({});
				const list = Array.isArray(ds) ? ds : (ds.datasources || []);
				return { total: list.length, names: list.map(d => d.name) };
			`,
		},
	})
	if err != nil || execRes.IsError {
		t.Fatalf("execute_code failed: err=%v res=%+v: %s", err, execRes, execRes.Content[0].(*mcp.TextContent).Text)
	}
	execText := execRes.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(execText, "prod-metrics") || !strings.Contains(execText, `"tool":"list_datasources"`) {
		t.Fatalf("unexpected execute_code output: %s", execText)
	}

	// 3. Verify write tools cannot be invoked from execute_code.
	blockedRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute_code",
		Arguments: map[string]any{"code": `return last9.call("create_dashboard", {});`},
	})
	if err != nil {
		t.Fatalf("execute_code transport error: %v", err)
	}
	if !blockedRes.IsError {
		t.Fatalf("expected execute_code to reject write tool, got: %+v", blockedRes)
	}
}

func TestCodeModeDirectToolsRejectInvalidNames(t *testing.T) {
	for _, tt := range []struct {
		name string
		tool string
		want string
	}{
		{name: "unknown", tool: "get_typo", want: `unknown tool "get_typo"`},
		{name: "write", tool: "create_dashboard", want: `"create_dashboard" is a write tool`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := buildServer(models.Config{
				CodeMode:            true,
				CodeModeDirectTools: toolsets.Set{tt.tool: {}},
				TokenManager:        &auth.TokenManager{},
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("buildServer error = %v, want %q", err, tt.want)
			}
		})
	}
}

// Race builds relax the worker memory-limit assertions, so CI must also run the
// codemode tests without -race to hold the exact budget message and reserve.
func TestCodeModeTestsRunWithoutRaceInCI(t *testing.T) {
	workflow, err := os.ReadFile(".github/workflows/test.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(workflow), "\n        run: go test -timeout 5m ./internal/codemode/...\n") {
		t.Fatal("test workflow must run go test ./internal/codemode/... without -race")
	}
}

func TestHTTPRequestCodeModeSwitching(t *testing.T) {
	cfg := models.Config{
		HTTPMode:            true,
		UserTokenFallback:   true,
		TokenManager:        &auth.TokenManager{},
		ToolFilter:          toolsets.Filter{ReadOnly: true},
		CodeModeDirectTools: toolsets.Set{"list_datasources": {}},
	}
	stdBuild := toolsetServerBuilder(cfg)
	codeCfg := cfg
	codeCfg.CodeMode = true
	codeBuild := toolsetServerBuilder(codeCfg)

	startup, err := stdBuild(cfg.ToolFilter.Tools)
	if err != nil {
		t.Fatalf("build startup: %v", err)
	}
	h := NewHTTPServer(startup, cfg, stdBuild).WithAlternateModeBuilder(codeBuild)
	ts := httptest.NewServer(h.Handler())
	defer ts.Close()

	// Invalid mode value is rejected with 400.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{}`))
	req.Header.Set(modeHeader, "bogus")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("invalid mode request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid mode status = %d, want 400", resp.StatusCode)
	}

	// X-Last9-Mode: code switches to Code Mode and retains configured direct reads.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-code-test", Version: "1.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint: ts.URL + "/mcp?mode=code",
	}
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("connect ?mode=code: %v", err)
	}
	defer session.Close()

	var names []string
	for tl, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tl.Name)
	}
	if len(names) != 4 || !slices.Contains(names, "list_datasources") {
		t.Fatalf("?mode=code tools = %v, want execute_code, search_tools, send_feedback, and list_datasources", names)
	}
}
