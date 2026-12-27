package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type servedTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Annotations *struct {
		ReadOnlyHint bool `json:"readOnlyHint"`
	} `json:"annotations"`
}

func dumpServedTools(t *testing.T, filter toolsets.Filter) []servedTool {
	t.Helper()
	var buf bytes.Buffer
	if err := dumpTools(&buf, filter); err != nil {
		t.Fatalf("dumpTools(%+v): %v", filter, err)
	}
	var out struct {
		Tools []servedTool `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
	return out.Tools
}

func servedNames(tools []servedTool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names
}

// readToolNames is the full served surface minus every writeTools entry.
func readToolNames(t *testing.T, filter toolsets.Filter) []string {
	t.Helper()
	var names []string
	for _, name := range servedNames(dumpServedTools(t, filter)) {
		if _, isWrite := writeTools[name]; !isWrite {
			names = append(names, name)
		}
	}
	return names
}

func withNames(names []string, extra ...string) []string {
	out := append(append([]string{}, names...), extra...)
	sort.Strings(out)
	return out
}

func TestDumpToolsReadOnlyServesOnlyReadTools(t *testing.T) {
	served := dumpServedTools(t, toolsets.Filter{ReadOnly: true})
	for _, tool := range served {
		// send_feedback is the one write read-only mode serves.
		if tool.Name != "send_feedback" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s: served in read-only mode without readOnlyHint: true", tool.Name)
		}
	}
	if got, want := servedNames(served), readToolNames(t, toolsets.Filter{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("read-only surface = %v\nwant all tools minus writeTools = %v", got, want)
	}
}

func TestDumpToolsReadOnlyAllowWriteTools(t *testing.T) {
	filter := toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}, "add_drop_rule": {}}}
	got := servedNames(dumpServedTools(t, filter))
	want := withNames(readToolNames(t, toolsets.Filter{}), "add_drop_rule", "create_alert")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("served = %v\nwant read tools plus add_drop_rule, create_alert = %v", got, want)
	}
}

func TestDumpToolsReadOnlyWithToolsets(t *testing.T) {
	alerts, err := toolsets.Parse("alerts")
	if err != nil {
		t.Fatal(err)
	}
	// create_dashboard is a real write tool outside alerts: it is not served,
	// and not an error, because both filters must pass.
	filter := toolsets.Filter{Tools: alerts, ReadOnly: true, AllowWrite: toolsets.Set{"mute_alert_group": {}, "create_dashboard": {}}}
	got := servedNames(dumpServedTools(t, filter))
	want := withNames(readToolNames(t, toolsets.Filter{Tools: alerts}), "mute_alert_group")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("served = %v\nwant alerts read tools plus mute_alert_group = %v", got, want)
	}
	if len(want) < 2 {
		t.Fatalf("alerts read surface unexpectedly empty: %v", want)
	}
}

// Routing sections may only name tools the same server serves, so a write
// tool admitted by --allow-write-tools must not route to a hidden sibling.
func TestDumpToolsReadOnlyRoutesNameOnlyServedTools(t *testing.T) {
	dashboards, err := toolsets.Parse("dashboards")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		filter toolsets.Filter
		routes []string // a route that must survive, proving the check is live
	}{
		{name: "create only", filter: toolsets.Filter{Tools: dashboards, ReadOnly: true, AllowWrite: toolsets.Set{"create_dashboard": {}}}, routes: []string{"validate_dashboard"}},
		{name: "create and update", filter: toolsets.Filter{Tools: dashboards, ReadOnly: true, AllowWrite: toolsets.Set{"create_dashboard": {}, "update_dashboard": {}}}, routes: []string{"update_dashboard"}},
		{name: "full read-only surface", filter: toolsets.Filter{ReadOnly: true}},
		{name: "full surface plus create_alert", filter: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tools := dumpServedTools(t, tt.filter)
			served := toolsets.Set{}
			for _, tool := range tools {
				served[tool.Name] = struct{}{}
			}
			routed := toolsets.Set{}
			for _, tool := range tools {
				for _, section := range prompts.Sections(tool.Description) {
					if !prompts.IsRoutingSection(section.Name) {
						continue
					}
					for _, name := range prompts.RouteNames(section.Body) {
						routed[name] = struct{}{}
						if !served.Allows(name) {
							t.Errorf("%s routes to unserved %s in %q", tool.Name, name, section.Name)
						}
					}
				}
			}
			for _, name := range tt.routes {
				if !routed.Allows(name) {
					t.Errorf("no served description routes to %s; routes = %v", name, routed)
				}
			}
		})
	}
}

// Prose and schemas are not trimmed like routes, so in read-only mode a served
// tool must not name a write tool anywhere: it would send the model to a tool
// the server rejects as unknown.
func TestDumpToolsReadOnlyNamesNoHiddenWriteTool(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{ReadOnly: true}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, raw := range out.Tools {
		var tool struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &tool); err != nil {
			t.Fatal(err)
		}
		for name := range writeTools {
			if regexp.MustCompile(`\b` + name + `\b`).Match(raw) {
				t.Errorf("%s names hidden write tool %s", tool.Name, name)
			}
		}
	}
}

// Dashboard descriptions name patch_dashboard only in trimmable routes, so
// admitting create and update without patch never points a model at it.
func TestDumpToolsAllowWriteWithoutPatchNamesNoPatchDashboard(t *testing.T) {
	dashboards, err := toolsets.Parse("dashboards")
	if err != nil {
		t.Fatal(err)
	}
	filter := toolsets.Filter{Tools: dashboards, ReadOnly: true, AllowWrite: toolsets.Set{"create_dashboard": {}, "update_dashboard": {}}}
	for _, tool := range dumpServedTools(t, filter) {
		if strings.Contains(tool.Description, "patch_dashboard") {
			t.Errorf("%s names unserved patch_dashboard:\n%s", tool.Name, tool.Description)
		}
	}
}

func TestDumpToolsRejectsBadAllowWriteNames(t *testing.T) {
	tests := []struct {
		name    string
		allow   string
		wantErr string
	}{
		{name: "unknown name", allow: "create_alrt", wantErr: `unknown tool "create_alrt"`},
		{name: "read tool name", allow: "get_alerts", wantErr: `"get_alerts" is read-only`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter := toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{tt.allow: {}, "create_alert": {}}}
			err := dumpTools(&bytes.Buffer{}, filter)
			if err == nil {
				t.Fatalf("dumpTools with --allow-write-tools=%s succeeded, want a startup error", tt.allow)
			}
			if !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), "create_alert") {
				t.Fatalf("error %q should contain %q and list the valid write tools", err, tt.wantErr)
			}
		})
	}
}

func TestRegisterIfAllowedReadOnlyFailsClosedWithoutAnnotations(t *testing.T) {
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{ReadOnly: true})
	tools := []*mcp.Tool{
		{Name: "unannotated_tool"},
		{Name: "write_tool", Annotations: writeTool("Write", false, false)},
		{Name: "read_tool", Annotations: readOnlyTool("Read")},
	}
	for _, tool := range tools {
		if err := registerIfAllowed(server, gate, tool, noopHandler); err != nil {
			t.Fatalf("register %s: %v", tool.Name, err)
		}
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatalf("register admitted tools: %v", err)
	}
	if names := registeredToolNames(t, server); !reflect.DeepEqual(names, []string{"read_tool"}) {
		t.Fatalf("served tools = %v, want [read_tool]", names)
	}
}

func TestHTTPModeHonorsReadOnly(t *testing.T) {
	server, err := last9mcp.NewServerWithOptions("last9-mcp", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: toolsets.Filter{ReadOnly: true}}
	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatalf("registerAllTools: %v", err)
	}
	ts := httptest.NewServer(server.NewStreamableHTTPHandler(&mcp.StreamableHTTPOptions{Stateless: true}))
	defer ts.Close()

	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "read-only-http-test", Version: Version}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: ts.URL}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer session.Close()
	var listed []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		listed = append(listed, tool.Name)
		if tool.Name != "send_feedback" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s: listed over HTTP in read-only mode without readOnlyHint: true", tool.Name)
		}
	}
	sort.Strings(listed)
	if want := readToolNames(t, toolsets.Filter{}); !reflect.DeepEqual(listed, want) {
		t.Fatalf("HTTP tools/list = %v\nwant %v", listed, want)
	}
}

type headerTransport map[string]string

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for key, value := range h {
		r.Header.Set(key, value)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func TestUserScopesNarrowToReadOnly(t *testing.T) {
	const scopeNote = "## Read-only access"
	const writeToolsNote = "Write/mutation tools remain direct MCP tools"
	tests := []struct {
		name          string
		filter        toolsets.Filter
		headers       map[string]string
		query         string
		wantWrite     bool
		wantNote      bool
		wantCode      bool
		wantWriteNote bool
		wantAbsent    string
	}{
		{name: "no header keeps writes", wantWrite: true},
		{name: "blank header keeps writes", headers: map[string]string{userScopesHeader: " "}, wantWrite: true},
		{name: "write scope keeps writes", headers: map[string]string{userScopesHeader: "read write delete"}, wantWrite: true},
		{name: "read scope hides writes", headers: map[string]string{userScopesHeader: "read"}, wantNote: true},
		{name: "comma and case are accepted", headers: map[string]string{userScopesHeader: "READ,Delete"}, wantNote: true},
		{name: "intersects with toolsets", headers: map[string]string{userScopesHeader: "read", toolsetsHeader: "alerts"}, wantNote: true, wantAbsent: "get_logs"},
		{name: "read scope in code mode", headers: map[string]string{userScopesHeader: "read"}, query: "?mode=code", wantNote: true, wantCode: true},
		{name: "write scope in code mode", headers: map[string]string{userScopesHeader: "read write"}, query: "?mode=code", wantWrite: true, wantCode: true, wantWriteNote: true},
		{name: "write scope never widens a read-only startup", filter: toolsets.Filter{ReadOnly: true}, headers: map[string]string{userScopesHeader: "write"}, wantNote: true},
		{name: "read scope on a read-only startup keeps it", filter: toolsets.Filter{ReadOnly: true}, headers: map[string]string{userScopesHeader: "read"}, wantNote: true},
		{name: "read-only startup without header notes it", filter: toolsets.Filter{ReadOnly: true}, wantNote: true},
		{name: "read scope hides allowed writes", filter: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}, headers: map[string]string{userScopesHeader: "read"}, wantNote: true},
		{name: "write scope keeps allowed writes", filter: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}, headers: map[string]string{userScopesHeader: "read write"}, wantWrite: true, wantNote: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testToolRegistrationConfig()
			cfg.ToolFilter = tt.filter
			registry := newSessionRegistry()
			build := toolsetServerBuilderWithSharedRegistry(cfg, registry)
			startup, err := build(cfg.ToolFilter.Tools)
			if err != nil {
				t.Fatalf("build startup server: %v", err)
			}
			server := httptest.NewServer(servingHTTPServer(cfg, startup, build, registry).Handler())
			t.Cleanup(server.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			t.Cleanup(cancel)
			client := mcp.NewClient(&mcp.Implementation{Name: "scope-test", Version: "1.0"}, nil)
			transport := &mcp.StreamableClientTransport{
				Endpoint:   server.URL + "/mcp" + tt.query,
				HTTPClient: &http.Client{Transport: headerTransport(tt.headers)},
			}
			session, err := client.Connect(ctx, transport, nil)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { _ = session.Close() })

			served := map[string]bool{}
			for tool, err := range session.Tools(ctx, nil) {
				if err != nil {
					t.Fatalf("tools/list: %v", err)
				}
				served[tool.Name] = true
			}
			if served["create_alert"] != tt.wantWrite {
				t.Errorf("create_alert served = %v, want %v", served["create_alert"], tt.wantWrite)
			}
			if !served["get_alert_config"] && !tt.wantCode {
				t.Errorf("read tool get_alert_config missing")
			}
			if served["execute_code"] != tt.wantCode {
				t.Errorf("execute_code served = %v, want %v", served["execute_code"], tt.wantCode)
			}
			if tt.wantAbsent != "" && served[tt.wantAbsent] {
				t.Errorf("%s served outside the requested toolsets", tt.wantAbsent)
			}
			instructions := session.InitializeResult().Instructions
			if got := strings.Contains(instructions, scopeNote); got != tt.wantNote {
				t.Errorf("instructions mention read-only access = %v, want %v", got, tt.wantNote)
			}
			if got := strings.Contains(instructions, writeToolsNote); got != tt.wantWriteNote {
				t.Errorf("instructions say write tools remain direct = %v, want %v", got, tt.wantWriteNote)
			}
		})
	}
}

// Only run() owns the webhook dispatcher; servers built for tests or for
// narrowed HTTP modes must leave no background event worker behind.
func TestServingHTTPServerStartsNoEventWorker(t *testing.T) {
	cfg := testToolRegistrationConfig()
	build := toolsetServerBuilder(cfg)
	startup, err := build(cfg.ToolFilter.Tools)
	if err != nil {
		t.Fatalf("build startup server: %v", err)
	}
	_ = servingHTTPServer(cfg, startup, build, newSessionRegistry())

	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	if bytes.Contains(buf, []byte("events.(*Manager).startWebhookDispatcher")) {
		t.Fatalf("webhook dispatcher left running:\n%s", buf)
	}
}
