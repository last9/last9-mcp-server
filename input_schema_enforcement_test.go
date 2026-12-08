package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestInputSchemasRejectInvalidArguments(t *testing.T) {
	cfg := testToolRegistrationConfig()
	session := connectLiveToolSession(t, &cfg)
	ctx := context.Background()
	var names []string
	var problems []string
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		names = append(names, tool.Name)
		schema := schemaAsMap(t, tool.InputSchema)
		if accepted, detail := inputProbeAccepted(t, session, tool.Name, map[string]any{"__probe": true}); accepted {
			problems = append(problems, tool.Name+" accepted an unknown property"+detail)
		}
		if len(stringList(schema["required"])) > 0 {
			if accepted, detail := inputProbeAccepted(t, session, tool.Name, map[string]any{}); accepted {
				problems = append(problems, tool.Name+" accepted an empty argument object"+detail)
			}
		}
		prop, wrong, ok := wrongTypedProperty(schema)
		if !ok {
			continue
		}
		if accepted, detail := inputProbeAccepted(t, session, tool.Name, map[string]any{prop: wrong}); accepted {
			problems = append(problems, tool.Name+" accepted "+prop+" with the wrong JSON type"+detail)
		}
	}
	if len(names) != 89 {
		t.Errorf("served %d tools, want 89", len(names))
	}
	if len(problems) > 0 {
		t.Fatalf("input schema enforcement:\n%s", strings.Join(problems, "\n"))
	}
}

func inputProbeAccepted(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) (bool, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return false, ""
	}
	if result == nil || result.IsError {
		return false, ""
	}
	return true, ""
}

func wrongTypedProperty(schema map[string]any) (string, any, bool) {
	props, _ := schema["properties"].(map[string]any)
	var name string
	var prop map[string]any
	for key, value := range props {
		sub, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if name == "" || key < name {
			name, prop = key, sub
		}
	}
	if prop == nil {
		return "", nil, false
	}
	types := schemaTypeList(prop)
	if len(types) == 0 {
		return "", nil, false
	}
	if !schemaTypeAllows("boolean", types) {
		return name, true, true
	}
	if !schemaTypeAllows("string", types) {
		return name, "x", true
	}
	if !schemaTypeAllows("array", types) {
		return name, []any{}, true
	}
	return "", nil, false
}

func TestNewlyTypedToolsPublishObjectOutputSchemas(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, name := range []string{
		"describe_metric",
		"get_alert_groups",
		"get_current_time",
		"get_databases",
		"get_emerging_log_patterns",
		"get_log_patterns",
		"get_log_services",
		"get_metric_status",
		"grafana_list_datasources",
		"grafana_list_folder_dashboards",
		"grafana_list_folders",
		"grafana_search_dashboards",
		"list_dashboards",
		"search_docs",
	} {
		tool := toolByName(t, tools, name)
		schema := schemaAsMap(t, tool.OutputSchema)
		if schema["type"] != "object" {
			t.Errorf("%s output schema type = %v, want object", name, schema["type"])
		}
		if _, ok := schema["description"]; ok {
			t.Errorf("%s output schema repeats a description", name)
		}
	}
}

func TestHandlerRequiredFieldsAreRequiredInTheSchema(t *testing.T) {
	tools, _ := servedSurface(t)
	want := map[string]string{
		"get_service_dependency_graph":      "service_name",
		"get_log_attributes_for_pipeline":   "pipeline",
		"get_trace_attributes_for_pipeline": "pipeline",
	}
	for name, field := range want {
		schema := schemaAsMap(t, toolByName(t, tools, name).InputSchema)
		if !slices.Contains(stringList(schema["required"]), field) {
			t.Errorf("%s schema does not require %s", name, field)
		}
	}
}
