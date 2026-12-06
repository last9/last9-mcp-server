package main

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
)

func clearFilterEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"LAST9_TOOLSETS", "LAST9_MCP_TOOLSETS",
		"LAST9_READ_ONLY", "LAST9_MCP_READ_ONLY",
		"LAST9_ALLOW_WRITE_TOOLS", "LAST9_MCP_ALLOW_WRITE_TOOLS",
		"LAST9_CODE_MODE", "LAST9_MCP_CODE_MODE",
		"LAST9_CODE_MODE_DIRECT_TOOLS", "LAST9_MCP_CODE_MODE_DIRECT_TOOLS",
	} {
		t.Setenv(key, "")
	}
}

func TestSetupConfigCodeModeDirectTools(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	clearFilterEnv(t)
	os.Args = []string{"last9-mcp", "--code-mode", "--code-mode-direct-tools=list_datasources, get_current_time"}

	cfg, err := SetupConfig(models.Config{RefreshToken: "test-token"})
	if err != nil {
		t.Fatalf("SetupConfig: %v", err)
	}
	want := toolsets.Set{"list_datasources": {}, "get_current_time": {}}
	if !reflect.DeepEqual(cfg.CodeModeDirectTools, want) {
		t.Fatalf("CodeModeDirectTools = %v, want %v", cfg.CodeModeDirectTools, want)
	}
}

func TestSetupConfigCodeModeDirectToolsFlagOverridesEnv(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	clearFilterEnv(t)
	t.Setenv("LAST9_MCP_CODE_MODE_DIRECT_TOOLS", "get_current_time")
	os.Args = []string{"last9-mcp", "--code-mode", "--code-mode-direct-tools=list_datasources"}

	cfg, err := SetupConfig(models.Config{RefreshToken: "test-token"})
	if err != nil {
		t.Fatalf("SetupConfig: %v", err)
	}
	want := toolsets.Set{"list_datasources": {}}
	if !reflect.DeepEqual(cfg.CodeModeDirectTools, want) {
		t.Fatalf("CodeModeDirectTools = %v, want flag value %v", cfg.CodeModeDirectTools, want)
	}
}

const allowWriteNeedsReadOnly = "--allow-write-tools requires --read-only"

type filterFlagCase struct {
	name    string
	env     map[string]string
	args    []string
	want    toolsets.Filter
	wantErr string // substring of the expected startup error; "" expects none
}

func filterFlagCases(t *testing.T) []filterFlagCase {
	t.Helper()
	alerts, err := toolsets.Parse("alerts")
	if err != nil {
		t.Fatal(err)
	}
	return []filterFlagCase{
		{name: "defaults serve everything", want: toolsets.Filter{}},
		{name: "env true", env: map[string]string{"LAST9_MCP_READ_ONLY": "true"}, want: toolsets.Filter{ReadOnly: true}},
		{name: "env 1", env: map[string]string{"LAST9_MCP_READ_ONLY": "1"}, want: toolsets.Filter{ReadOnly: true}},
		{name: "env false", env: map[string]string{"LAST9_MCP_READ_ONLY": "false"}, want: toolsets.Filter{}},
		{name: "env garbage is a startup error", env: map[string]string{"LAST9_MCP_READ_ONLY": "maybe"}, wantErr: "maybe"},
		{name: "alias env true", env: map[string]string{"LAST9_READ_ONLY": "true"}, want: toolsets.Filter{ReadOnly: true}},
		{name: "alias env true wins over prefixed false", env: map[string]string{"LAST9_READ_ONLY": "true", "LAST9_MCP_READ_ONLY": "false"}, want: toolsets.Filter{ReadOnly: true}},
		{name: "alias env false wins over prefixed true", env: map[string]string{"LAST9_READ_ONLY": "false", "LAST9_MCP_READ_ONLY": "true"}, want: toolsets.Filter{}},
		{name: "flag", args: []string{"--read-only"}, want: toolsets.Filter{ReadOnly: true}},
		{name: "flag false overrides env true", env: map[string]string{"LAST9_MCP_READ_ONLY": "true"}, args: []string{"--read-only=false"}, want: toolsets.Filter{}},
		{name: "env allow list", env: map[string]string{"LAST9_MCP_READ_ONLY": "true", "LAST9_MCP_ALLOW_WRITE_TOOLS": "create_alert,patch_alert"}, want: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}, "patch_alert": {}}}},
		{name: "alias env allow list", env: map[string]string{"LAST9_READ_ONLY": "true", "LAST9_ALLOW_WRITE_TOOLS": "create_alert"}, want: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}},
		{name: "alias env allow list wins over prefixed", env: map[string]string{"LAST9_READ_ONLY": "true", "LAST9_ALLOW_WRITE_TOOLS": "create_alert", "LAST9_MCP_ALLOW_WRITE_TOOLS": "patch_alert"}, want: toolsets.Filter{ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}},
		{name: "empty env allow list", env: map[string]string{"LAST9_MCP_READ_ONLY": "true", "LAST9_MCP_ALLOW_WRITE_TOOLS": " "}, want: toolsets.Filter{ReadOnly: true}},
		{name: "allow list without read-only is a startup error", args: []string{"--allow-write-tools=create_alert"}, wantErr: allowWriteNeedsReadOnly},
		{name: "env allow list without read-only is a startup error", env: map[string]string{"LAST9_MCP_ALLOW_WRITE_TOOLS": "create_alert"}, wantErr: allowWriteNeedsReadOnly},
		{name: "alias env allow list without read-only is a startup error", env: map[string]string{"LAST9_ALLOW_WRITE_TOOLS": "create_alert"}, wantErr: allowWriteNeedsReadOnly},
		{name: "env allow list with env read-only false is a startup error", env: map[string]string{"LAST9_MCP_READ_ONLY": "false", "LAST9_MCP_ALLOW_WRITE_TOOLS": "create_alert"}, wantErr: allowWriteNeedsReadOnly},
		{name: "env allow list with flag read-only false is a startup error", env: map[string]string{"LAST9_MCP_READ_ONLY": "true", "LAST9_MCP_ALLOW_WRITE_TOOLS": "create_alert"}, args: []string{"--read-only=false"}, wantErr: allowWriteNeedsReadOnly},
		{name: "all three flags", args: []string{"--toolsets=alerts", "--read-only", "--allow-write-tools=create_alert"}, want: toolsets.Filter{Tools: alerts, ReadOnly: true, AllowWrite: toolsets.Set{"create_alert": {}}}},
	}
}

func setFilterEnv(t *testing.T, env map[string]string) {
	t.Helper()
	clearFilterEnv(t)
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func TestParseDumpToolFilter(t *testing.T) {
	for _, tt := range filterFlagCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			setFilterEnv(t, tt.env)
			got, err := parseDumpToolFilter(tt.args)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parseDumpToolFilter(%v) = %+v, %v; want error containing %q", tt.args, got, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDumpToolFilter(%v): %v", tt.args, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("parseDumpToolFilter(%v) = %+v, want %+v", tt.args, got, tt.want)
			}
		})
	}
}

func TestSetupConfigToolFilter(t *testing.T) {
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	for _, tt := range filterFlagCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			setFilterEnv(t, tt.env)
			os.Args = append([]string{"last9-mcp"}, tt.args...)
			cfg, err := SetupConfig(models.Config{RefreshToken: "test-token"})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("SetupConfig(%v) filter = %+v, %v; want error containing %q", tt.args, cfg.ToolFilter, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("SetupConfig(%v): %v", tt.args, err)
			}
			if !reflect.DeepEqual(cfg.ToolFilter, tt.want) {
				t.Fatalf("SetupConfig(%v) filter = %+v, want %+v", tt.args, cfg.ToolFilter, tt.want)
			}
		})
	}
}
