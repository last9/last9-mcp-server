package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/dashboards"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testToolRegistrationConfig() models.Config {
	return models.Config{
		APIBaseURL: "http://example.test",
		OrgSlug:    "test-org",
		Region:     "us-east-1",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func schemaAsMap(t *testing.T, schema any) map[string]any {
	t.Helper()

	raw, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("json.Marshal(schema) error = %v", err)
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("json.Unmarshal(schema) error = %v", err)
	}
	return out
}

func toolByName(t *testing.T, tools []*mcp.Tool, name string) *mcp.Tool {
	t.Helper()

	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func TestServiceQueryRegionSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range []string{"get_service_logs", "get_service_traces"} {
		schema := schemaAsMap(t, toolByName(t, tools, name).InputSchema)
		properties := schema["properties"].(map[string]any)
		if _, ok := properties["region"]; !ok {
			t.Errorf("%s served schema rejects the region argument", name)
		}
	}
}

func assertRegisteredDashboardSchema(t *testing.T, tool *mcp.Tool, required []string) {
	t.Helper()

	schema := schemaAsMap(t, tool.InputSchema)
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("%s InputSchema missing properties: %v", tool.Name, schema)
	}

	dashboard, ok := props["dashboard"].(map[string]any)
	if !ok {
		t.Fatalf("%s InputSchema missing dashboard property: %v", tool.Name, props)
	}
	if dashboard["type"] != "object" {
		t.Fatalf("%s dashboard type: want object, got %v", tool.Name, dashboard["type"])
	}

	requiredRaw, ok := schema["required"].([]any)
	if !ok {
		t.Fatalf("%s InputSchema missing required list: %v", tool.Name, schema)
	}
	requiredSet := make(map[string]bool, len(requiredRaw))
	for _, field := range requiredRaw {
		if s, ok := field.(string); ok {
			requiredSet[s] = true
		}
	}
	for _, field := range required {
		if !requiredSet[field] {
			t.Fatalf("%s required fields missing %q: %v", tool.Name, field, requiredRaw)
		}
	}
}

func TestRegisterIfAllowedConvertsSchemaPanicToError(t *testing.T) {
	server, err := last9mcp.NewServerWithOptions("test-last9-mcp", "test", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Shutdown(context.Background())

	type badIn struct {
		Ch chan int `json:"ch"`
	}
	gate := newToolGate(toolsets.Filter{})
	err = registerIfAllowed(server, gate, &mcp.Tool{Name: "bad_tool", Description: "bad"}, func(_ context.Context, _ *mcp.CallToolRequest, _ badIn) (*mcp.CallToolResult, any, error) {
		return nil, nil, nil
	})
	if err != nil {
		t.Fatalf("queueing an admitted tool returned error: %v", err)
	}
	err = gate.registerAdmitted()
	if err == nil {
		t.Fatal("expected registration error for invalid tool schema")
	}
	if !strings.Contains(err.Error(), "bad_tool") {
		t.Fatalf("error should name tool: %v", err)
	}
}

func TestRegisterAllTools_ExposesDashboardObjectSchemas(t *testing.T) {
	server, err := last9mcp.NewServerWithOptions("test-last9-mcp", "test", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	defer server.Shutdown(context.Background())

	cfg := testToolRegistrationConfig()
	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatal(err)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "test"}, nil)
	clientSession, err := client.Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer clientSession.Close()

	list, err := clientSession.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	assertRegisteredDashboardSchema(t, toolByName(t, list.Tools, "create_dashboard"), []string{"dashboard"})
	assertRegisteredDashboardSchema(t, toolByName(t, list.Tools, "update_dashboard"), []string{"id", "dashboard"})

	if got, want := schemaAsMap(t, toolByName(t, list.Tools, "create_dashboard").InputSchema), normalizedSchemaMap(t, dashboards.GetCreateDashboardInputSchema()); !reflect.DeepEqual(got, want) {
		t.Fatalf("create_dashboard InputSchema mismatch:\ngot  %v\nwant %v", got, want)
	}
	if got, want := schemaAsMap(t, toolByName(t, list.Tools, "update_dashboard").InputSchema), normalizedSchemaMap(t, dashboards.GetUpdateDashboardInputSchema()); !reflect.DeepEqual(got, want) {
		t.Fatalf("update_dashboard InputSchema mismatch:\ngot  %v\nwant %v", got, want)
	}

	for _, name := range []string{"list_dashboard_snapshots", "get_dashboard_snapshot", "delete_dashboard_snapshot", "validate_dashboard"} {
		_ = toolByName(t, list.Tools, name)
	}
	if got, want := schemaAsMap(t, toolByName(t, list.Tools, "validate_dashboard").InputSchema), normalizedSchemaMap(t, dashboards.GetValidateDashboardInputSchema()); !reflect.DeepEqual(got, want) {
		t.Fatalf("validate_dashboard InputSchema mismatch:\ngot  %v\nwant %v", got, want)
	}
}

func TestRegisterAllToolsExposesOrientationOutputSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range []string{"list_datasources", "get_workspace_overview"} {
		tool := toolByName(t, tools, name)
		if tool.OutputSchema == nil {
			t.Errorf("%s has no output schema", name)
			continue
		}
		if got := schemaAsMap(t, tool.OutputSchema)["type"]; got != "object" {
			t.Errorf("%s output schema type = %v, want object", name, got)
		}
	}
}

func TestGetDashboardSchemaAcceptsEitherIDSpelling(t *testing.T) {
	tools, _ := servedSurface(t)
	schema := schemaAsMap(t, toolByName(t, tools, "get_dashboard").InputSchema)
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("get_dashboard InputSchema missing properties: %v", schema)
	}
	for _, name := range []string{"id", "dashboard_id"} {
		property, ok := properties[name].(map[string]any)
		if !ok || property["type"] != "string" {
			t.Errorf("property %q must be a string: %v", name, property)
		}
	}
	if required, exists := schema["required"]; exists {
		t.Errorf("neither ID spelling can be unconditionally required: %v", required)
	}
	for _, keyword := range forbiddenRootSchemaKeywords {
		if _, exists := schema[keyword]; exists {
			t.Errorf("get_dashboard InputSchema root must not use %s", keyword)
		}
	}
}

func normalizedSchemaMap(t *testing.T, schema any) map[string]any {
	t.Helper()
	m := schemaAsMap(t, schema)
	normalizeSchema(m, false)
	return m
}
