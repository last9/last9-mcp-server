package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskToolArgs struct {
	Value string `json:"value,omitempty"`
}

func newTasksTestHandler(t *testing.T, opts tasksOptions, setup func(*mcp.Server)) http.Handler {
	t.Helper()
	srv := newTasksTestServer(t, opts, setup)
	return NewHTTPServer(srv, models.Config{}, nil).Handler()
}

func newVerifiedTasksTestHandler(t *testing.T, userTokenFallback bool, opts tasksOptions) http.Handler {
	t.Helper()
	return newVerifiedHandler(newTasksTestServer(t, opts, addOwnerTestTools), userTokenFallback)
}

func newVerifiedHandler(srv *last9mcp.Last9MCPServer, userTokenFallback bool) http.Handler {
	cfg := models.Config{APIBaseURL: "https://api.example.test/api/v4/organizations/acme", UserTokenFallback: userTokenFallback}
	verifier := newUserTokenVerifier(func(context.Context, string) error { return nil })
	srv.Server.AddReceivingMiddleware(userTokenMiddleware(cfg, verifier))
	return NewHTTPServer(srv, models.Config{}, nil).Handler()
}

func newTasksTestServer(t *testing.T, opts tasksOptions, setup func(*mcp.Server)) *last9mcp.Last9MCPServer {
	t.Helper()
	srv, err := last9mcp.NewServerWithOptions("tasks-test", "0", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	setup(srv.Server)
	if err := registerTasks(srv, opts); err != nil {
		t.Fatal(err)
	}
	return srv
}

func addOwnerTestTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "until_cancelled", Annotations: readOnlyTool("Until Cancelled")}, func(ctx context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	})
	mcp.AddTool(s, &mcp.Tool{Name: "heavy_read", Annotations: readOnlyTool("Heavy Read")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "heavy-done"}}}, nil, nil
	})
	mcp.AddTool(s, &mcp.Tool{Name: "slow_read", Annotations: readOnlyTool("Slow Read")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
		<-time.After(50 * time.Millisecond)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow-done"}}}, nil, nil
	})
}

func ownerTestOptions(store TaskStore) tasksOptions {
	return tasksOptions{
		Store:             store,
		AdaptiveThreshold: 5 * time.Millisecond,
		HeavyTools:        map[string]struct{}{"until_cancelled": {}, "heavy_read": {}},
		ReadOnlyTools:     map[string]bool{"until_cancelled": true, "heavy_read": true, "slow_read": true},
	}
}

func taskUserClaims(email, tokenID string) map[string]any {
	return map[string]any{
		"iss":               "https://auth.example.test",
		"organization_slug": "acme",
		"email":             email,
		"jti":               tokenID,
		"aud":               "api.example.test",
		"exp":               time.Now().Add(time.Hour).Unix(),
	}
}

func bearerHeader(token string) http.Header {
	return http.Header{"Authorization": []string{"Bearer " + token}}
}

func startUntilCancelledTask(t *testing.T, client tasksHTTPClient, header http.Header) string {
	t.Helper()
	return startTask(t, client, header, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"until_cancelled","arguments":{}}}`)
}

func startTask(t *testing.T, client tasksHTTPClient, header http.Header, toolCall string) string {
	t.Helper()
	msg := client.rpcWithTasks(t, header, toolCall)
	result, ok := msg["result"].(map[string]any)
	if !ok || result["resultType"] != "task" {
		t.Fatalf("tool call did not return a task: %v", msg)
	}
	taskID := result["taskId"].(string)
	t.Cleanup(func() { client.rpcWithTasks(t, header, taskRequest("tasks/cancel", taskID)) })
	return taskID
}

func taskRequest(method, taskID string) string {
	return `{"jsonrpc":"2.0","id":3,"method":"` + method + `","params":{"taskId":"` + taskID + `","inputResponses":{"confirm":{"action":"accept"}}}}`
}

func assertTaskStatus(t *testing.T, msg map[string]any, want string) {
	t.Helper()
	result, ok := msg["result"].(map[string]any)
	if !ok || result["status"] != want {
		t.Fatalf("task status, want %s: %v", want, msg)
	}
}

func assertTaskNotFound(t *testing.T, method string, msg map[string]any) {
	t.Helper()
	rpcErr, ok := msg["error"].(map[string]any)
	if !ok || rpcErr["message"] != "task not found" || rpcErr["code"] != float64(jsonrpc.CodeInvalidParams) {
		t.Fatalf("%s: want -32602 task not found, got %v", method, msg)
	}
}

type tasksHTTPClient struct {
	handler http.Handler
}

func (c tasksHTTPClient) post(t *testing.T, sessionID, body string) (int, string, string) {
	t.Helper()
	header := http.Header{}
	if sessionID != "" {
		header.Set("Mcp-Session-Id", sessionID)
	}
	return c.postWithHeader(t, header, body)
}

func (c tasksHTTPClient) postWithHeader(t *testing.T, header http.Header, body string) (int, string, string) {
	t.Helper()
	reqCtx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)).WithContext(reqCtx)
	req.Header = header.Clone()
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	cancel()
	return rec.Code, rec.Header().Get("Mcp-Session-Id"), rec.Body.String()
}

func (c tasksHTTPClient) postWithTasks(t *testing.T, sessionID, body string) (int, string, string) {
	t.Helper()
	return c.post(t, sessionID, declareTasksCapability(t, body))
}

func (c tasksHTTPClient) postWithTasksAndHeader(t *testing.T, header http.Header, body string) (int, string, string) {
	t.Helper()
	return c.postWithHeader(t, header, declareTasksCapability(t, body))
}

func (c tasksHTTPClient) rpcWithTasks(t *testing.T, header http.Header, body string) map[string]any {
	t.Helper()
	_, _, raw := c.postWithTasksAndHeader(t, header, body)
	return decodeSSEOrJSONRPC(t, raw)
}

func declareTasksCapability(t *testing.T, body string) string {
	t.Helper()
	var request struct {
		JSONRPC string         `json:"jsonrpc"`
		ID      any            `json:"id"`
		Method  string         `json:"method"`
		Params  map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	request.Params["_meta"] = map[string]any{
		mcp.MetaKeyClientCapabilities: map[string]any{
			"extensions": map[string]any{tasksExtension: map[string]any{}},
		},
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func decodeSSEOrJSONRPC(t *testing.T, raw string) map[string]any {
	t.Helper()
	payload := strings.TrimSpace(raw)
	if strings.HasPrefix(payload, "event:") {
		for _, line := range strings.Split(payload, "\n") {
			if strings.HasPrefix(line, "data: ") {
				payload = strings.TrimPrefix(line, "data: ")
				break
			}
		}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(payload), &out); err != nil {
		t.Fatalf("decode JSON-RPC %q: %v", raw, err)
	}
	return out
}

func TestTasksCapabilityAdvertisedOnInitializeAndDiscover(t *testing.T) {
	srv := newRegisterTestServer(t)
	if err := registerTasks(srv, tasksOptions{Store: newMemoryTaskStore(16, time.Now)}); err != nil {
		t.Fatal(err)
	}
	handler := NewHTTPServer(srv, models.Config{}, nil).Handler()

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`
	status, _, raw := (tasksHTTPClient{handler}).post(t, "", initBody)
	if status != http.StatusOK {
		t.Fatalf("initialize status %d: %s", status, raw)
	}
	msg := decodeSSEOrJSONRPC(t, raw)
	caps := msg["result"].(map[string]any)["capabilities"].(map[string]any)
	exts := caps["extensions"].(map[string]any)
	if _, ok := exts[tasksExtension]; !ok {
		t.Fatalf("initialize missing %s extension: %v", tasksExtension, exts)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "discover-test", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if _, ok := cs.InitializeResult().Capabilities.Extensions[tasksExtension]; !ok {
		t.Fatalf("server/discover missing %s extension: %+v", tasksExtension, cs.InitializeResult().Capabilities.Extensions)
	}
}

func TestTasksNonCapableClientNeverGetsTaskHandle(t *testing.T) {
	store := newMemoryTaskStore(16, time.Now)
	handler := newTasksTestHandler(t, tasksOptions{
		Store:             store,
		AdaptiveThreshold: 5 * time.Millisecond,
		HeavyTools:        map[string]struct{}{"get_logs": {}},
		ReadOnlyTools:     map[string]bool{"get_logs": true, "slow_read": true},
	}, func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "get_logs", Annotations: readOnlyTool("Get Logs")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "logs-ok"}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "slow_read", Annotations: readOnlyTool("Slow Read")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			time.Sleep(25 * time.Millisecond)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow-ok"}}}, nil, nil
		})
	})

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"plain","version":"1"}}}`
	_, sessionID, _ := (tasksHTTPClient{handler}).post(t, "", initBody)
	for _, toolName := range []string{"get_logs", "slow_read"} {
		call := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"` + toolName + `","arguments":{}}}`
		status, _, raw := (tasksHTTPClient{handler}).post(t, sessionID, call)
		if status != http.StatusOK {
			t.Fatalf("%s status %d: %s", toolName, status, raw)
		}
		res := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
		if res["resultType"] == "task" {
			t.Fatalf("%s returned task handle to non-tasks client: %s", toolName, raw)
		}
	}
}

func TestTaskStoreSaturationIsRecordedForSynchronousFallbacks(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	store := newMemoryTaskStore(1, time.Now)
	if err := store.Create(TaskRecord{ID: "occupied", Status: taskStatusWorking}); err != nil {
		t.Fatal(err)
	}
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		return &mcp.CallToolResult{}, nil
	}
	dispatcher := taskDispatcher{
		opts: tasksOptions{
			Store:              store,
			AdaptiveThreshold:  time.Nanosecond,
			TaskTimeout:        time.Second,
			PollInterval:       time.Second,
			TTL:                time.Minute,
			SaturationReporter: newTaskSaturationReporter(time.Minute, time.Now),
		},
		next: next,
	}

	heavy := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs"}}
	if _, err := dispatcher.runHeavy(context.Background(), heavy, auth.ServerOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := dispatcher.runHeavy(context.Background(), heavy, auth.ServerOwner); err != nil {
		t.Fatal(err)
	}
	slowNext := make(chan struct{})
	dispatcher.next = func(context.Context, string, mcp.Request) (mcp.Result, error) {
		<-slowNext
		return &mcp.CallToolResult{}, nil
	}
	adaptive := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "slow_read"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = dispatcher.runAdaptive(context.Background(), adaptive, auth.ServerOwner)
	}()
	time.Sleep(time.Millisecond)
	close(slowNext)
	<-done

	output := logs.String()
	if count := strings.Count(output, `"msg":"MCP task store saturated; falling back to synchronous tool call"`); count != 2 {
		t.Fatalf("saturation log count = %d, want one per fallback path: %s", count, output)
	}
	for _, want := range []string{
		`"msg":"MCP task store saturated; falling back to synchronous tool call"`,
		`"tool":"get_logs"`,
		`"fallback":"heavy"`,
		`"tool":"slow_read"`,
		`"fallback":"adaptive"`,
	} {
		if !strings.Contains(output, want) {
			t.Errorf("logs missing %s: %s", want, output)
		}
	}
}

func TestTasksRequireCapabilityOnEachRequest(t *testing.T) {
	store := newMemoryTaskStore(16, time.Now)
	handler := newTasksTestHandler(t, tasksOptions{
		Store:         store,
		HeavyTools:    map[string]struct{}{"get_logs": {}},
		ReadOnlyTools: map[string]bool{"get_logs": true},
	}, func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "get_logs", Annotations: readOnlyTool("Get Logs")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "logs-ok"}}}, nil, nil
		})
	})

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}},"clientInfo":{"name":"task-client","version":"1"}}}`
	_, sessionID, _ := (tasksHTTPClient{handler}).post(t, "", initBody)
	_, _, raw := (tasksHTTPClient{handler}).post(t, sessionID, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_logs","arguments":{}}}`)
	if result := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any); result["resultType"] == "task" {
		t.Fatalf("initialize-time capability promoted request without capability metadata: %s", raw)
	}

	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		_, _, raw = (tasksHTTPClient{handler}).post(t, sessionID, `{"jsonrpc":"2.0","id":3,"method":"`+method+`","params":{}}`)
		errResult := decodeSSEOrJSONRPC(t, raw)["error"].(map[string]any)
		if code := int(errResult["code"].(float64)); code != mcp.CodeMissingRequiredClientCapabilities {
			t.Errorf("%s error code = %d, want %d: %s", method, code, mcp.CodeMissingRequiredClientCapabilities, raw)
		}
	}

	requestMeta := `"_meta":{"io.modelcontextprotocol/clientCapabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}}}`
	_, _, raw = (tasksHTTPClient{handler}).post(t, sessionID, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_logs","arguments":{},`+requestMeta+`}}`)
	if result := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any); result["resultType"] != "task" {
		t.Fatalf("per-request capability did not enable task response: %s", raw)
	}
	_, _, raw = (tasksHTTPClient{handler}).post(t, sessionID, `{"jsonrpc":"2.0","id":5,"method":"tasks/get","params":{`+requestMeta+`}}`)
	if code := int(decodeSSEOrJSONRPC(t, raw)["error"].(map[string]any)["code"].(float64)); code != int(jsonrpc.CodeInvalidParams) {
		t.Fatalf("capable tasks/get error code = %d, want %d: %s", code, jsonrpc.CodeInvalidParams, raw)
	}
}

func TestTasksDoNotPromoteToolsOutsideActiveToolset(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.ToolFilter = toolFilter(t, "logs", false, "")
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	handler := NewHTTPServer(server, cfg, nil).Handler()

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}},"clientInfo":{"name":"task-client","version":"1"}}}`
	_, sessionID, _ := (tasksHTTPClient{handler}).post(t, "", initBody)

	_, _, raw := (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_logs","arguments":{}}}`)
	if result := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any); result["resultType"] != "task" {
		t.Fatalf("served heavy tool did not return a task: %s", raw)
	}

	_, _, raw = (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"prometheus_range_query","arguments":{}}}`)
	if result, ok := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any); ok && result["resultType"] == "task" {
		t.Fatalf("tool outside active toolset returned a task: %s", raw)
	}
}

func TestTasksHeavyAllowlistAdaptiveAndWriteExclusion(t *testing.T) {
	// The threshold leaves fast_read ample headroom on a loaded -race runner;
	// slow_read blocks until released, so its promotion never depends on timing.
	const adaptiveThreshold = 250 * time.Millisecond
	store := newMemoryTaskStore(16, time.Now)
	var detachedAlive atomic.Bool
	releaseHeavy := make(chan struct{})
	releaseSlow := make(chan struct{})
	handler := newTasksTestHandler(t, tasksOptions{
		Store:             store,
		AdaptiveThreshold: adaptiveThreshold,
		PollInterval:      10 * time.Millisecond,
		HeavyTools:        map[string]struct{}{"get_logs": {}},
		ReadOnlyTools: map[string]bool{
			"get_logs":   true,
			"fast_read":  true,
			"slow_read":  true,
			"write_tool": false,
		},
	}, func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "get_logs", Annotations: readOnlyTool("Get Logs")}, func(ctx context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			parent, stop := stopWithRequest(ctx)
			defer stop()
			<-releaseHeavy
			if parent.Err() == nil {
				detachedAlive.Store(true)
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "heavy-done"}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "fast_read", Annotations: readOnlyTool("Fast Read")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fast-done"}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "slow_read", Annotations: readOnlyTool("Slow Read")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			<-releaseSlow
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow-done"}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "write_tool", Annotations: writeTool("Write Tool", false, false)}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			time.Sleep(adaptiveThreshold + 50*time.Millisecond)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "write-done"}}}, nil, nil
		})
	})

	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"extensions":{"io.modelcontextprotocol/tasks":{}}},"clientInfo":{"name":"task-client","version":"1"}}}`
	status, sessionID, _ := (tasksHTTPClient{handler}).post(t, "", initBody)
	if status != http.StatusOK || sessionID == "" {
		t.Fatalf("initialize failed: %d session=%q", status, sessionID)
	}

	_, _, raw := (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fast_read","arguments":{}}}`)
	fastRes := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
	if fastRes["resultType"] == "task" {
		t.Fatalf("fast_read unexpectedly promoted to task: %s", raw)
	}

	_, _, raw = (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_tool","arguments":{}}}`)
	writeRes := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
	if writeRes["resultType"] == "task" {
		t.Fatalf("write_tool unexpectedly promoted to task: %s", raw)
	}

	_, _, raw = (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_logs","arguments":{}}}`)
	heavyRes := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
	if heavyRes["resultType"] != "task" || heavyRes["status"] != "working" {
		t.Fatalf("get_logs did not return CreateTaskResult: %s", raw)
	}
	taskID := heavyRes["taskId"].(string)
	close(releaseHeavy)

	final := awaitTaskCompleted(t, handler, sessionID, taskID)
	if final["status"] != "completed" || !detachedAlive.Load() {
		t.Fatalf("heavy task did not complete with detached lifetime: final=%v detached=%v", final, detachedAlive.Load())
	}

	_, _, raw = (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"slow_read","arguments":{}}}`)
	slowRes := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
	if slowRes["resultType"] != "task" {
		t.Fatalf("slow_read did not promote to task: %s", raw)
	}
	close(releaseSlow)
	if final = awaitTaskCompleted(t, handler, sessionID, slowRes["taskId"].(string)); final["status"] != "completed" {
		t.Fatalf("slow_read task did not complete: %v", final)
	}
}

// awaitTaskCompleted polls tasks/get until the task completes or a generous
// deadline passes, returning the last observed task.
func awaitTaskCompleted(t *testing.T, handler http.Handler, sessionID, taskID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, _, raw := (tasksHTTPClient{handler}).postWithTasks(t, sessionID, `{"jsonrpc":"2.0","id":5,"method":"tasks/get","params":{"taskId":"`+taskID+`"}}`)
		task := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)
		if task["status"] == "completed" || time.Now().After(deadline) {
			return task
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTasksOwnerIsolationStoreFullTTLAndCancel(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	store := newMemoryTaskStore(1, func() time.Time { return now })
	releaseBlocking := make(chan struct{})
	cancelledSignal := make(chan struct{})
	srv := newTasksTestServer(t, tasksOptions{
		Store:             store,
		AdaptiveThreshold: 5 * time.Millisecond,
		TTL:               time.Minute,
		HeavyTools:        map[string]struct{}{"cancellable": {}, "blocking": {}, "fallback_heavy": {}},
		ReadOnlyTools:     map[string]bool{"cancellable": true, "blocking": true, "fallback_heavy": true},
	}, func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "cancellable", Annotations: readOnlyTool("Cancellable")}, func(ctx context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			<-ctx.Done()
			close(cancelledSignal)
			return nil, nil, ctx.Err()
		})
		mcp.AddTool(s, &mcp.Tool{Name: "blocking", Annotations: readOnlyTool("Blocking")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			<-releaseBlocking
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "blocking-done"}}}, nil, nil
		})
		mcp.AddTool(s, &mcp.Tool{Name: "fallback_heavy", Annotations: readOnlyTool("Fallback Heavy")}, func(_ context.Context, _ *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "inline-fallback"}}}, nil, nil
		})
	})
	handler := newVerifiedHandler(srv, false)

	client := tasksHTTPClient{handler}
	userA := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-a")))
	userB := bearerHeader(testUserJWT(t, taskUserClaims("ravi@example.test", "token-r")))

	_, _, raw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"blocking","arguments":{}}}`)
	taskID := decodeSSEOrJSONRPC(t, raw)["result"].(map[string]any)["taskId"].(string)

	_, _, rawB := client.postWithTasksAndHeader(t, userB, `{"jsonrpc":"2.0","id":4,"method":"tasks/get","params":{"taskId":"`+taskID+`"}}`)
	if decodeSSEOrJSONRPC(t, rawB)["error"] == nil {
		t.Fatalf("expected owner isolation error for clientB, got %s", rawB)
	}

	_, _, inlineRaw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fallback_heavy","arguments":{}}}`)
	inlineMsg := decodeSSEOrJSONRPC(t, inlineRaw)
	inlineRes, ok := inlineMsg["result"].(map[string]any)
	if !ok || inlineRes["resultType"] == "task" {
		t.Fatalf("expected inline fallback when store full, got %s", inlineRaw)
	}

	close(releaseBlocking)
	for range 30 {
		_, _, pollRaw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":7,"method":"tasks/get","params":{"taskId":"`+taskID+`"}}`)
		res := decodeSSEOrJSONRPC(t, pollRaw)["result"].(map[string]any)
		if res["status"] == "completed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	now = now.Add(2 * time.Minute)
	_, _, expiredRaw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":8,"method":"tasks/get","params":{"taskId":"`+taskID+`"}}`)
	if decodeSSEOrJSONRPC(t, expiredRaw)["error"] == nil {
		t.Fatalf("expected expired task error, got %s", expiredRaw)
	}

	_, _, cancelCallRaw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"cancellable","arguments":{}}}`)
	cancelID := decodeSSEOrJSONRPC(t, cancelCallRaw)["result"].(map[string]any)["taskId"].(string)
	_, _, cancelRaw := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":10,"method":"tasks/cancel","params":{"taskId":"`+cancelID+`"}}`)
	if errObj := decodeSSEOrJSONRPC(t, cancelRaw)["error"]; errObj != nil {
		t.Fatalf("tasks/cancel failed: %v", errObj)
	}
	select {
	case <-cancelledSignal:
	case <-time.After(time.Second):
		t.Fatal("cancellable handler ctx was not cancelled")
	}
	_, _, cancelAgain := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":11,"method":"tasks/cancel","params":{"taskId":"`+cancelID+`"}}`)
	if errObj := decodeSSEOrJSONRPC(t, cancelAgain)["error"]; errObj != nil {
		t.Fatalf("idempotent tasks/cancel failed: %v", errObj)
	}
	_, _, getCancelled := client.postWithTasksAndHeader(t, userA, `{"jsonrpc":"2.0","id":12,"method":"tasks/get","params":{"taskId":"`+cancelID+`"}}`)
	if status := decodeSSEOrJSONRPC(t, getCancelled)["result"].(map[string]any)["status"]; status != "cancelled" {
		t.Fatalf("status after cancel = %v, want cancelled", status)
	}
}

func TestTaskStoreKeepsCompletedTaskUntilAdvertisedTTL(t *testing.T) {
	now := time.Date(2026, 12, 19, 7, 0, 0, 0, time.UTC)
	store := newMemoryTaskStore(1, func() time.Time { return now })
	first := TaskRecord{
		ID:       "first",
		OwnerKey: "owner",
		Status:   taskStatusWorking,
		TTL:      5 * time.Minute,
	}
	if err := store.Create(first); err != nil {
		t.Fatalf("Create(first) error = %v", err)
	}
	if !store.Complete(first.ID, &mcp.CallToolResult{}) {
		t.Fatal("Complete(first) = false")
	}

	now = now.Add(time.Second)
	second := TaskRecord{
		ID:       "second",
		OwnerKey: "owner",
		Status:   taskStatusWorking,
		TTL:      5 * time.Minute,
	}
	if err := store.Create(second); !errors.Is(err, errTaskStoreFull) {
		t.Fatalf("Create(second) before first TTL error = %v, want %v", err, errTaskStoreFull)
	}
	if _, ok := store.Get(first.ID, first.OwnerKey); !ok {
		t.Fatal("completed task was removed before its advertised TTL")
	}

	now = now.Add(5 * time.Minute)
	if err := store.Create(second); err != nil {
		t.Fatalf("Create(second) after first TTL error = %v", err)
	}
	if _, ok := store.Get(first.ID, first.OwnerKey); ok {
		t.Fatal("completed task remained after its advertised TTL")
	}
}

func TestTasksInputRequiredAndUpdate(t *testing.T) {
	srv, err := last9mcp.NewServerWithOptions("tasks-input-test", "0", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	mcp.AddTool(srv.Server, &mcp.Tool{Name: "interactive", Annotations: readOnlyTool("Interactive")}, func(_ context.Context, req *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
		if req.Params.RequestState == "" {
			return &mcp.CallToolResult{
				RequestState: "step-1",
				InputRequests: mcp.InputRequestMap{
					"confirm": &mcp.ElicitParams{
						Mode:            "form",
						Message:         "continue?",
						RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
					},
				},
			}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "resumed-" + req.Params.RequestState}}}, nil, nil
	})
	store := newMemoryTaskStore(16, time.Now)
	if err := registerTasks(srv, tasksOptions{
		Store:         store,
		HeavyTools:    map[string]struct{}{"interactive": {}},
		ReadOnlyTools: map[string]bool{"interactive": true},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := srv.Server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "tasks-client", Version: "1"}, &mcp.ClientOptions{
		Capabilities: &mcp.ClientCapabilities{
			Extensions: map[string]any{tasksExtension: map[string]any{}},
		},
	})
	cs, err := client.Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	if err := mcp.AddSendingCustomMethod[*getTaskParams, *getTaskResult](client, "tasks/get"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*updateTaskParams, *tasksAckResult](client, "tasks/update"); err != nil {
		t.Fatal(err)
	}

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "interactive", Arguments: map[string]any{}}); err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	store.mu.Lock()
	if len(store.order) != 1 {
		store.mu.Unlock()
		t.Fatalf("expected 1 stored task, got %d", len(store.order))
	}
	taskID := store.order[0]
	store.mu.Unlock()

	var got *getTaskResult
	for range 30 {
		got, err = mcp.CallCustomMethod[*getTaskParams, *getTaskResult](ctx, cs, "tasks/get", &getTaskParams{TaskID: taskID})
		if err != nil {
			t.Fatalf("tasks/get failed: %v", err)
		}
		if got.Status == taskStatusInputRequired {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Status != taskStatusInputRequired || len(got.InputRequests) != 1 {
		t.Fatalf("expected input_required with 1 request, got %+v", got)
	}
	if _, err := mcp.CallCustomMethod[*updateTaskParams, *tasksAckResult](ctx, cs, "tasks/update", &updateTaskParams{
		TaskID:         taskID,
		InputResponses: mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"ok": true}}},
	}); err != nil {
		t.Fatalf("tasks/update failed: %v", err)
	}
	for range 30 {
		got, err = mcp.CallCustomMethod[*getTaskParams, *getTaskResult](ctx, cs, "tasks/get", &getTaskParams{TaskID: taskID})
		if err != nil {
			t.Fatalf("tasks/get after update failed: %v", err)
		}
		if got.Status == taskStatusCompleted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Status != taskStatusCompleted || got.Result == nil || len(got.Result.Content) == 0 {
		t.Fatalf("expected completed task result after update, got %+v", got)
	}
	if text, ok := got.Result.Content[0].(*mcp.TextContent); !ok || text.Text != "resumed-step-1" {
		t.Fatalf("unexpected resumed text: %#v", got.Result.Content[0])
	}
}

func TestUserTokenMiddlewareProtectsTaskMethods(t *testing.T) {
	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": []string{"api.example.test"}})
	cfg := models.Config{APIBaseURL: "https://api.example.test/api/v4/organizations/test", UserTokenFallback: false}
	verifier := newUserTokenVerifier(func(context.Context, string) error { return nil })
	mw := userTokenMiddleware(cfg, verifier)
	h := mw(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		return &tasksAckResult{ResultType: "complete"}, nil
	})

	req := &mcp.ServerRequest[*getTaskParams]{
		Params: &getTaskParams{TaskID: "t1"},
		Extra:  &mcp.RequestExtra{Header: http.Header{}},
	}
	if _, err := h(context.Background(), "tasks/get", req); err == nil {
		t.Fatal("expected JSON-RPC error when tasks/get lacks user token")
	}
	req.Params.Meta = mcp.Meta{"last9_user_token": valid}
	if _, err := h(context.Background(), "tasks/get", req); err != nil {
		t.Fatalf("valid tasks/get token failed: %v", err)
	}
}

func TestTaskOpensAfterTokenRefresh(t *testing.T) {
	handler := newVerifiedTasksTestHandler(t, false, ownerTestOptions(newMemoryTaskStore(16, time.Now)))
	client := tasksHTTPClient{handler}
	before := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-a")))
	after := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-b")))
	taskID := startUntilCancelledTask(t, client, before)

	assertTaskStatus(t, client.rpcWithTasks(t, after, taskRequest("tasks/get", taskID)), taskStatusWorking)
	if msg := client.rpcWithTasks(t, after, taskRequest("tasks/cancel", taskID)); msg["error"] != nil {
		t.Fatalf("tasks/cancel after refresh: %v", msg)
	}
	assertTaskStatus(t, client.rpcWithTasks(t, after, taskRequest("tasks/get", taskID)), taskStatusCancelled)
}

func TestTaskHiddenFromAnotherUser(t *testing.T) {
	handler := newVerifiedTasksTestHandler(t, false, ownerTestOptions(newMemoryTaskStore(16, time.Now)))
	client := tasksHTTPClient{handler}
	asha := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-a")))
	ravi := bearerHeader(testUserJWT(t, taskUserClaims("ravi@example.test", "token-r")))
	taskID := startUntilCancelledTask(t, client, asha)

	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		assertTaskNotFound(t, method, client.rpcWithTasks(t, ravi, taskRequest(method, taskID)))
	}
	assertTaskStatus(t, client.rpcWithTasks(t, asha, taskRequest("tasks/get", taskID)), taskStatusWorking)
}

func TestTaskOwnerIgnoresHeaders(t *testing.T) {
	handler := newVerifiedTasksTestHandler(t, false, ownerTestOptions(newMemoryTaskStore(16, time.Now)))
	client := tasksHTTPClient{handler}
	asha := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-a")))
	_, sessionID, _ := client.post(t, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"asha-client","version":"1"}}}`)
	if sessionID == "" {
		t.Fatal("initialize returned no session ID")
	}
	asha.Set("Mcp-Session-Id", sessionID)
	asha.Set("X-Last9-User", "asha@example.test")
	taskID := startUntilCancelledTask(t, client, asha)

	ravi := asha.Clone()
	ravi.Set("Authorization", "Bearer "+testUserJWT(t, taskUserClaims("ravi@example.test", "token-r")))
	assertTaskNotFound(t, "tasks/get", client.rpcWithTasks(t, ravi, taskRequest("tasks/get", taskID)))
}

func TestTasksShareServerOwnerWithoutVerifiedToken(t *testing.T) {
	store := newMemoryTaskStore(16, time.Now)
	handler := newVerifiedTasksTestHandler(t, true, ownerTestOptions(store))
	client := tasksHTTPClient{handler}
	asha := bearerHeader(testUserJWT(t, taskUserClaims("asha@example.test", "token-a")))
	asha.Set("Mcp-Session-Id", "session-1")
	ravi := bearerHeader(testUserJWT(t, taskUserClaims("ravi@example.test", "token-r")))
	ravi.Set("Mcp-Session-Id", "session-2")
	ravi.Set("X-Last9-User", "ravi@example.test")
	taskID := startUntilCancelledTask(t, client, asha)

	assertTaskStatus(t, client.rpcWithTasks(t, ravi, taskRequest("tasks/get", taskID)), taskStatusWorking)
	store.mu.Lock()
	owner := store.tasks[taskID].OwnerKey
	store.mu.Unlock()
	if owner != auth.ServerOwner {
		t.Fatalf("stored owner = %q, want %q", owner, auth.ServerOwner)
	}
}

func TestToolRunsWithoutTaskWhenOwnerUnknown(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	store := newMemoryTaskStore(16, time.Now)
	handler := newVerifiedTasksTestHandler(t, false, ownerTestOptions(store))
	client := tasksHTTPClient{handler}
	claims := taskUserClaims("asha@example.test", "token-a")
	delete(claims, "email")
	token := testUserJWT(t, claims)
	header := bearerHeader(token)

	for tool, want := range map[string]string{"heavy_read": "heavy-done", "slow_read": "slow-done"} {
		msg := client.rpcWithTasks(t, header, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+tool+`","arguments":{}}}`)
		result, ok := msg["result"].(map[string]any)
		if !ok || result["taskId"] != nil {
			t.Fatalf("%s did not return its own result: %v", tool, msg)
		}
		if text := result["content"].([]any)[0].(map[string]any)["text"]; text != want {
			t.Fatalf("%s text = %v, want %s", tool, text, want)
		}
	}

	store.mu.Lock()
	stored := len(store.tasks)
	store.mu.Unlock()
	if stored != 0 {
		t.Fatalf("stored tasks = %d, want 0", stored)
	}
	if err := store.Create(TaskRecord{ID: "shared", OwnerKey: auth.ServerOwner, Status: taskStatusWorking, TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"tasks/get", "tasks/update", "tasks/cancel"} {
		assertTaskNotFound(t, method, client.rpcWithTasks(t, header, taskRequest(method, "shared")))
	}

	output := logs.String()
	want := `"msg":"tool call ran without a task: caller has no owner"`
	if !strings.Contains(output, want) || !strings.Contains(output, `"error":"token has no email claim"`) {
		t.Fatalf("missing log: %s", output)
	}
	if strings.Contains(output, token) {
		t.Fatal("log contains the token")
	}
}

func TestResumedTaskUsesResumingToken(t *testing.T) {
	store := newMemoryTaskStore(1, time.Now)
	seen := make(chan string, 2)
	dispatcher := taskDispatcher{
		opts: tasksOptions{Store: store}.withDefaults(),
		next: func(ctx context.Context, _ string, req mcp.Request) (mcp.Result, error) {
			token, _ := auth.RequestTokenFromContext(ctx)
			seen <- token
			if req.(*mcp.CallToolRequest).Params.RequestState == "" {
				return &mcp.CallToolResult{RequestState: "step-1"}, nil
			}
			return &mcp.CallToolResult{}, nil
		},
	}
	tokenA := testUserJWT(t, taskUserClaims("asha@example.test", "token-a"))
	tokenB := testUserJWT(t, taskUserClaims("asha@example.test", "token-b"))

	ctxA := auth.WithRequestToken(context.Background(), tokenA)
	ownerA, err := auth.OwnerFromContext(ctxA)
	if err != nil {
		t.Fatal(err)
	}
	res, err := dispatcher.runHeavy(ctxA, &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "get_logs"}}, ownerA)
	if err != nil {
		t.Fatal(err)
	}
	taskID := res.(*createTaskResult).TaskID
	if got := receiveToken(t, seen); got != tokenA {
		t.Fatal("first run did not use the creating token")
	}
	awaitStoredStatus(t, store, taskID, taskStatusInputRequired)

	ctxB := auth.WithRequestToken(context.Background(), tokenB)
	ownerB, err := auth.OwnerFromContext(ctxB)
	if err != nil {
		t.Fatal(err)
	}
	resume, ok, err := store.ResumeInput(taskID, ownerB)
	if err != nil || !ok {
		t.Fatalf("ResumeInput with the refreshed token: ok=%v err=%v", ok, err)
	}
	resume(ctxB, mcp.InputResponseMap{})
	if got := receiveToken(t, seen); got != tokenB {
		t.Fatal("resumed run did not use the resuming token")
	}
	awaitStoredStatus(t, store, taskID, taskStatusCompleted)
}

func receiveToken(t *testing.T, seen <-chan string) string {
	t.Helper()
	select {
	case token := <-seen:
		return token
	case <-time.After(5 * time.Second):
		t.Fatal("tool was not called")
		return ""
	}
}

func awaitStoredStatus(t *testing.T, store *memoryTaskStore, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		status := store.tasks[taskID].Status
		store.mu.Unlock()
		if status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task status = %s, want %s", status, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestVerifiedOwnerResumesTaskAfterTokenRefresh(t *testing.T) {
	seen := make(chan string, 2)
	srv := newTasksTestServer(t, tasksOptions{
		Store:         newMemoryTaskStore(16, time.Now),
		HeavyTools:    map[string]struct{}{"interactive": {}},
		ReadOnlyTools: map[string]bool{"interactive": true},
	}, func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "interactive", Annotations: readOnlyTool("Interactive")}, func(ctx context.Context, req *mcp.CallToolRequest, _ taskToolArgs) (*mcp.CallToolResult, any, error) {
			token, _ := auth.RequestTokenFromContext(ctx)
			seen <- token
			if req.Params.RequestState == "" {
				return &mcp.CallToolResult{
					RequestState: "step-1",
					InputRequests: mcp.InputRequestMap{
						"confirm": &mcp.ElicitParams{
							Mode:            "form",
							Message:         "continue?",
							RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{"ok": map[string]any{"type": "boolean"}}},
						},
					},
				}, nil, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "resumed"}}}, nil, nil
		})
	})
	client := tasksHTTPClient{newVerifiedHandler(srv, false)}
	tokenA := testUserJWT(t, taskUserClaims("asha@example.test", "token-a"))
	tokenB := testUserJWT(t, taskUserClaims("asha@example.test", "token-b"))
	before, after := bearerHeader(tokenA), bearerHeader(tokenB)

	msg := client.rpcAt20260728(t, before, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"interactive","arguments":{}}}`)
	result, ok := msg["result"].(map[string]any)
	if !ok || result["resultType"] != "task" {
		t.Fatalf("interactive did not return a task: %v", msg)
	}
	taskID := result["taskId"].(string)
	if got := receiveToken(t, seen); got != tokenA {
		t.Fatal("first run did not use the creating token")
	}
	awaitTaskStatus(t, client, before, taskID, taskStatusInputRequired)

	if msg := client.rpcAt20260728(t, after, taskRequest("tasks/update", taskID)); msg["error"] != nil {
		t.Fatalf("tasks/update after refresh: %v", msg)
	}
	if got := receiveToken(t, seen); got != tokenB {
		t.Fatal("resumed run did not use the resuming token")
	}
	awaitTaskStatus(t, client, after, taskID, taskStatusCompleted)
}

func awaitTaskStatus(t *testing.T, client tasksHTTPClient, header http.Header, taskID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		msg := client.rpcAt20260728(t, header, taskRequest("tasks/get", taskID))
		result, ok := msg["result"].(map[string]any)
		if ok && result["status"] == want {
			return
		}
		if !ok || time.Now().After(deadline) {
			t.Fatalf("task status, want %s: %v", want, msg)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (c tasksHTTPClient) rpcAt20260728(t *testing.T, header http.Header, body string) map[string]any {
	t.Helper()
	const version = "2026-07-28"
	var request map[string]any
	if err := json.Unmarshal([]byte(declareTasksCapability(t, body)), &request); err != nil {
		t.Fatal(err)
	}
	params := request["params"].(map[string]any)
	params["_meta"].(map[string]any)[mcp.MetaKeyProtocolVersion] = version
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	versioned := header.Clone()
	versioned.Set("Mcp-Protocol-Version", version)
	versioned.Set("Mcp-Method", request["method"].(string))
	if name, ok := params["name"].(string); ok {
		versioned.Set("Mcp-Name", name)
	}
	_, _, raw := c.postWithHeader(t, versioned, string(encoded))
	return decodeSSEOrJSONRPC(t, raw)
}

func TestTaskOpensAfterTokenRefreshThroughServedHTTPSurface(t *testing.T) {
	release := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, constants.EndpointDatasources) {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
			http.Error(w, "released", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(api.Close)
	t.Cleanup(func() { close(release) })

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	cfg.HTTPMode = true
	cfg.UserTokenFallback = false
	registry := newSessionRegistry()
	build := toolsetServerBuilderWithSharedRegistry(cfg, registry)
	startup, err := build(cfg.ToolFilter.Tools)
	if err != nil {
		t.Fatalf("build startup server: %v", err)
	}
	client := tasksHTTPClient{servingHTTPServer(cfg, startup, build, registry).Handler()}

	header := func(email, tokenID string) http.Header {
		claims := taskUserClaims(email, tokenID)
		claims["aud"] = api.URL
		return bearerHeader(testUserJWT(t, claims))
	}
	before := header("asha@example.test", "token-a")
	after := header("asha@example.test", "token-b")
	ravi := header("ravi@example.test", "token-r")
	after.Set(toolsetsHeader, "logs")
	ravi.Set(toolsetsHeader, "logs")

	taskID := startTask(t, client, before, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_logs","arguments":{"logjson_query":[{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]}]}}]}}}`)

	assertTaskStatus(t, client.rpcWithTasks(t, after, taskRequest("tasks/get", taskID)), taskStatusWorking)
	assertTaskNotFound(t, "tasks/get", client.rpcWithTasks(t, ravi, taskRequest("tasks/get", taskID)))
}

func TestMemoryTaskStoreCancelsExpiredTasksAfterUnlock(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	store := newMemoryTaskStore(4, func() time.Time { return now })
	cancelled := false
	if err := store.Create(TaskRecord{
		ID:       "expiring",
		OwnerKey: "owner",
		Status:   taskStatusWorking,
		TTL:      time.Minute,
		Cancel: func() {
			cancelled = true
			// Acquiring the store mutex here deadlocks if prune invokes Cancel while locked.
			store.mu.Lock()
			store.mu.Unlock()
		},
	}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Minute)
	if _, ok := store.Get("expiring", "owner"); ok {
		t.Fatal("expired task returned by Get")
	}
	if !cancelled {
		t.Fatal("expired task cancel func was not called")
	}
}

func TestMemoryTaskStoreMixedTTLNextExpiry(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	store := newMemoryTaskStore(4, func() time.Time { return now })
	if err := store.Create(TaskRecord{ID: "long", OwnerKey: "owner", Status: taskStatusWorking, TTL: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(TaskRecord{ID: "short", OwnerKey: "owner", Status: taskStatusWorking, TTL: time.Minute}); err != nil {
		t.Fatal(err)
	}

	now = now.Add(time.Minute)
	if _, ok := store.Get("short", "owner"); ok {
		t.Fatal("short task still live after its TTL")
	}
	if _, ok := store.Get("long", "owner"); !ok {
		t.Fatal("long task expired before its TTL")
	}

	now = now.Add(4 * time.Minute)
	if _, ok := store.Get("long", "owner"); ok {
		t.Fatal("long task still live after its TTL")
	}
	if !store.nextExpiry.IsZero() {
		t.Fatalf("nextExpiry = %v after store emptied, want zero", store.nextExpiry)
	}
}

type countingTaskStore struct {
	*memoryTaskStore
	createCalls atomic.Int64
}

func (s *countingTaskStore) Create(rec TaskRecord) error {
	s.createCalls.Add(1)
	return s.memoryTaskStore.Create(rec)
}

func TestRunAdaptiveDefersTaskCreationAndPreservesCancellation(t *testing.T) {
	store := &countingTaskStore{memoryTaskStore: newMemoryTaskStore(4, time.Now)}
	call := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "fast_tool"}}

	fast := taskDispatcher{
		opts: tasksOptions{
			Store:             store,
			AdaptiveThreshold: time.Second,
			TaskTimeout:       time.Second,
			PollInterval:      time.Second,
			TTL:               time.Minute,
		},
		next: func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return &mcp.CallToolResult{}, nil
		},
	}
	if _, err := fast.runAdaptive(context.Background(), call, auth.ServerOwner); err != nil {
		t.Fatal(err)
	}
	if got := store.createCalls.Load(); got != 0 {
		t.Fatalf("fast call created %d task records, want 0", got)
	}

	cancelledCtx, cancelReq := context.WithCancel(context.Background())
	taskCancelled := make(chan struct{})
	slow := taskDispatcher{
		opts: fast.opts,
		next: func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
			cancelReq()
			<-ctx.Done()
			close(taskCancelled)
			return nil, ctx.Err()
		},
	}
	if _, err := slow.runAdaptive(cancelledCtx, call, auth.ServerOwner); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled adaptive call err = %v, want context.Canceled", err)
	}
	select {
	case <-taskCancelled:
	case <-time.After(time.Second):
		t.Fatal("task context was not cancelled when request context ended before threshold")
	}
	if got := store.createCalls.Load(); got != 0 {
		t.Fatalf("cancelled fast call created %d task records, want 0", got)
	}
}

func TestRunAdaptiveHandsOffNonHeavyCallAfterThreshold(t *testing.T) {
	store := &countingTaskStore{memoryTaskStore: newMemoryTaskStore(4, time.Now)}
	call := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "slow_read"}}
	release := make(chan struct{})
	d := taskDispatcher{
		opts: tasksOptions{
			Store:             store,
			AdaptiveThreshold: 10 * time.Millisecond,
			TaskTimeout:       time.Minute,
			PollInterval:      time.Second,
			TTL:               time.Minute,
		},
		next: func(context.Context, string, mcp.Request) (mcp.Result, error) {
			<-release
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow-done"}}}, nil
		},
	}

	res, err := d.runAdaptive(context.Background(), call, "alice")
	if err != nil {
		t.Fatal(err)
	}
	created, ok := res.(*createTaskResult)
	if !ok || created.Status != taskStatusWorking {
		t.Fatalf("result = %#v, want working CreateTaskResult", res)
	}
	if got := store.createCalls.Load(); got != 1 {
		t.Fatalf("Create calls = %d, want 1", got)
	}
	if _, ok := store.Get(created.TaskID, "bob"); ok {
		t.Fatal("another identity can read the handed-off task")
	}

	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec, ok := store.Get(created.TaskID, "alice")
		if !ok {
			t.Fatal("owner cannot read the handed-off task")
		}
		if rec.Status == taskStatusCompleted {
			if rec.ToolName != "slow_read" || rec.Result == nil {
				t.Fatalf("completed record = %+v", rec)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("task status = %q, want completed", rec.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunAdaptiveTaskClockStartsAtCallStart(t *testing.T) {
	callStart := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var toolRunning atomic.Bool
	// The clock jumps an hour once the tool runs, so a clock read at
	// handoff instead of call start shows up in createdAt and the TTL.
	clock := func() time.Time {
		if toolRunning.Load() {
			return callStart.Add(time.Hour)
		}
		return callStart
	}
	store := newMemoryTaskStore(4, clock)
	call := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "slow_read"}}
	release := make(chan struct{})
	defer close(release)
	d := taskDispatcher{
		opts: tasksOptions{
			Store:             store,
			AdaptiveThreshold: 10 * time.Millisecond,
			TaskTimeout:       time.Minute,
			PollInterval:      time.Second,
			TTL:               90 * time.Minute,
		},
		next: func(context.Context, string, mcp.Request) (mcp.Result, error) {
			toolRunning.Store(true)
			<-release
			return &mcp.CallToolResult{}, nil
		},
	}

	res, err := d.runAdaptive(context.Background(), call, auth.ServerOwner)
	if err != nil {
		t.Fatal(err)
	}
	created, ok := res.(*createTaskResult)
	if !ok {
		t.Fatalf("result = %#v, want CreateTaskResult", res)
	}
	want := callStart.Format(time.RFC3339Nano)
	if created.CreatedAt != want || created.LastUpdatedAt != want {
		t.Fatalf("createdAt=%s lastUpdatedAt=%s, want both %s", created.CreatedAt, created.LastUpdatedAt, want)
	}
	if !store.nextExpiry.Equal(callStart.Add(90 * time.Minute)) {
		t.Fatalf("nextExpiry = %v, want TTL counted from call start %v", store.nextExpiry, callStart.Add(90*time.Minute))
	}
}
