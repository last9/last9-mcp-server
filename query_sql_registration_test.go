package main

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestQuerySQLRegistrationIsOptIn(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
		want    bool
	}{
		{name: "disabled by default"},
		{name: "enabled", enabled: true, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := testToolRegistrationConfig()
			cfg.EnableSQLTool = tt.enabled
			tools := registeredToolsForConfig(t, cfg)
			var found *mcp.Tool
			for _, tool := range tools {
				if tool.Name == "query_sql" {
					found = tool
				}
			}
			if (found != nil) != tt.want {
				t.Fatalf("query_sql present = %v, want %v", found != nil, tt.want)
			}
			if found != nil && (found.Annotations == nil || !found.Annotations.ReadOnlyHint || found.Annotations.OpenWorldHint == nil || *found.Annotations.OpenWorldHint) {
				t.Fatalf("annotations = %#v, want read-only and closed-world", found.Annotations)
			}
			if found != nil {
				if violations := toolMetadataViolations(found, map[string]bool{resourceURISQL: true}); len(violations) != 0 {
					t.Fatalf("metadata violations: %v", violations)
				}
				if found.Description != prompts.QuerySQLDescription {
					t.Fatal("query_sql description does not match embedded markdown")
				}
				schema := schemaAsMap(t, found.InputSchema)
				if got, want := schema["required"], []any{"sql", "start_time_iso", "end_time_iso"}; !reflect.DeepEqual(got, want) {
					t.Fatalf("required = %v, want %v", got, want)
				}
				properties := schema["properties"].(map[string]any)
				for _, name := range []string{"sql", "start_time_iso", "end_time_iso", "limit", "region"} {
					if properties[name] == nil {
						t.Errorf("schema missing %q", name)
					}
				}
				if got, want := properties["limit"].(map[string]any)["type"], []any{"null", "integer"}; !reflect.DeepEqual(got, want) {
					t.Errorf("limit type = %v, want %v", got, want)
				}
			}
		})
	}
}

func TestQuerySQLRegistrationHonorsToolsets(t *testing.T) {
	for _, tt := range []struct {
		toolset string
		want    bool
	}{
		{toolset: "logs", want: true},
		{toolset: "traces", want: true},
		{toolset: "metrics"},
	} {
		t.Run(tt.toolset, func(t *testing.T) {
			allowed, err := toolsets.Parse(tt.toolset)
			if err != nil {
				t.Fatal(err)
			}
			cfg := testToolRegistrationConfig()
			cfg.EnableSQLTool = true
			cfg.ToolFilter = toolsets.Filter{Tools: allowed}
			found := false
			for _, tool := range registeredToolsForConfig(t, cfg) {
				if tool.Name == "query_sql" {
					found = true
				}
			}
			if found != tt.want {
				t.Fatalf("query_sql present = %v, want %v", found, tt.want)
			}
		})
	}
}

func TestSetupConfigReadsEnableSQLTool(t *testing.T) {
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	for _, tt := range []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{name: "default off"},
		{name: "environment", env: "true", want: true},
		{name: "flag", args: []string{"--enable_sql_tool"}, want: true},
		{name: "flag overrides environment", env: "true", args: []string{"--enable_sql_tool=false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LAST9_ENABLE_SQL_TOOL", tt.env)
			os.Args = append([]string{"last9-mcp"}, tt.args...)
			cfg, err := SetupConfig(models.Config{RefreshToken: "test-token"})
			if err != nil {
				t.Fatal(err)
			}
			if cfg.EnableSQLTool != tt.want {
				t.Fatalf("EnableSQLTool = %v, want %v", cfg.EnableSQLTool, tt.want)
			}
		})
	}
}

func TestDumpToolsReadsEnableSQLTool(t *testing.T) {
	for _, tt := range []struct {
		name string
		env  string
		args []string
		want bool
	}{
		{name: "default off"},
		{name: "environment", env: "true", want: true},
		{name: "flag", args: []string{"--enable_sql_tool"}, want: true},
		{name: "flag overrides environment", env: "true", args: []string{"--enable_sql_tool=false"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("LAST9_ENABLE_SQL_TOOL", tt.env)
			_, _, got, err := parseDumpArgsWithSQL(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("enable SQL = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQuerySQLInstructionsRouteToReference(t *testing.T) {
	instructions, err := serverInstructions(map[string]struct{}{"query_sql": {}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"`query_sql`", "last9://reference/sql"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("instructions missing %q:\n%s", want, instructions)
		}
	}
}

func registeredToolsForConfig(t *testing.T, cfg models.Config) []*mcp.Tool {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("test", "test", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatal(err)
	}
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	list, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return list.Tools
}
