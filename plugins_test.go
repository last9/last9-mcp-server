package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"last9-mcp/internal/toolsets"
)

func TestCursorPluginBundle(t *testing.T) {
	manifestData, err := os.ReadFile(filepath.Join("plugins", "cursor", ".cursor-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest["name"]; got != "last9" {
		t.Fatalf("name = %v, want last9", got)
	}
	if got := manifest["displayName"]; got != "Last9 Observability" {
		t.Fatalf("displayName = %v, want Last9 Observability", got)
	}
	if got := manifest["logo"]; got != "assets/logo.png" {
		t.Fatalf("logo = %v, want assets/logo.png", got)
	}
	logo, err := os.Open(filepath.Join("plugins", "cursor", "assets", "logo.png"))
	if err != nil {
		t.Fatalf("cursor logo missing: %v", err)
	}
	defer logo.Close()
	if _, err := png.DecodeConfig(logo); err != nil {
		t.Fatalf("cursor logo is not a valid PNG: %v", err)
	}
	if _, err := os.Stat(filepath.Join("plugins", "cursor", ".mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("plugins/cursor/.mcp.json must not exist, got err=%v", err)
	}

	mcpData, err := os.ReadFile(filepath.Join("plugins", "cursor", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mcpConfig struct {
		MCPServers map[string]struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(mcpData, &mcpConfig); err != nil {
		t.Fatal(err)
	}
	srv := mcpConfig.MCPServers["last9"]
	if srv.Type != "http" {
		t.Fatalf("mcpServers.last9.type = %q, want http", srv.Type)
	}
	const wantURL = "https://app.last9.io/api/mcp?ref=cursor-marketplace&toolsets=investigate"
	if srv.URL != wantURL {
		t.Fatalf("mcpServers.last9.url = %q, want %q", srv.URL, wantURL)
	}
}

// TestOpenAIPluginBundle pins the portable Agent Plugins layout OpenAI accepts for
// submission: root plugin.json and mcp.json with their schemas, skills/ discovered by path.
// See https://developers.openai.com/plugins/build/plugins#plugin-structure.
func TestOpenAIPluginBundle(t *testing.T) {
	root := filepath.Join("plugins", "openai")
	if info, err := os.Stat(filepath.Join(root, "skills")); err != nil || !info.IsDir() {
		t.Fatalf("skills/ must be a directory at the plugin root: %v", err)
	}
	// A Codex-format leftover would make OpenAI read a second, conflicting manifest.
	for _, name := range []string{".codex-plugin", ".mcp.json", "hooks"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("%s must not exist in the portable OpenAI bundle (stat err: %v)", name, err)
		}
	}

	var manifest map[string]any
	readJSONFile(t, filepath.Join(root, "plugin.json"), &manifest)
	wantManifest := map[string]any{
		"$schema":     "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":        "last9",
		"version":     "0.1.0",
		"description": "Investigate production telemetry and manage Last9 observability resources.",
		"author":      map[string]any{"name": "Last9"},
		"homepage":    "https://last9.io/mcp",
		"repository":  "https://github.com/last9/last9-mcp-server",
		"license":     "Apache-2.0",
	}
	if !reflect.DeepEqual(manifest, wantManifest) {
		t.Fatalf("plugin.json = %#v, want %#v", manifest, wantManifest)
	}

	const wantURL = "https://app.last9.io/api/mcp?ref=openai&toolsets=investigate"
	var mcpConfig map[string]any
	mcpData := readJSONFile(t, filepath.Join(root, "mcp.json"), &mcpConfig)
	wantMCP := map[string]any{
		"$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
		"mcpServers": map[string]any{"last9": map[string]any{
			"type": "streamable-http",
			"url":  wantURL,
			// OpenAI rejects fixed remote servers without complete auth metadata; Last9
			// publishes these endpoints at /.well-known/oauth-authorization-server/api/mcp.
			"extensions": map[string]any{"com.openai": map[string]any{"auth": map[string]any{
				"type":             "oauth",
				"authorizationUrl": "https://app.last9.io/api/mcp/oauth/authorize",
				"tokenUrl":         "https://app.last9.io/api/mcp/oauth/token",
				"registrationUrl":  "https://app.last9.io/api/mcp/oauth/register",
				"client":           map[string]any{"mode": "dcr"},
			}}},
		}},
	}
	if !reflect.DeepEqual(mcpConfig, wantMCP) {
		t.Fatalf("mcp.json = %#v, want %#v", mcpConfig, wantMCP)
	}
	// Submission reviewers read and copy this file; keep the URL literal, not \u0026-escaped.
	if !strings.Contains(string(mcpData), wantURL) {
		t.Fatalf("mcp.json does not contain the literal URL %q:\n%s", wantURL, mcpData)
	}
}

// TestOpenAIPluginSkillsMatchConnection keeps the bundle to the skills the server
// serves for the toolsets its mcp.json selects, so every shipped workflow can run.
func TestOpenAIPluginSkillsMatchConnection(t *testing.T) {
	root := filepath.Join("plugins", "openai")
	var mcpConfig struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	readJSONFile(t, filepath.Join(root, "mcp.json"), &mcpConfig)
	serverURL, err := url.Parse(mcpConfig.MCPServers["last9"].URL)
	if err != nil {
		t.Fatal(err)
	}
	filter, err := toolsets.NewFilter(serverURL.Query().Get("toolsets"), false, "")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := loadSkillCatalogForTest(t, filter)
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, len(catalog))
	for i, skill := range catalog {
		want[i] = skill.Frontmatter.Name
	}
	entries, err := os.ReadDir(filepath.Join(root, "skills"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if !slices.Equal(got, want) {
		t.Fatalf("bundled skills = %v, want the skills served for %s: %v", got, serverURL, want)
	}
}

func readJSONFile(t *testing.T, path string, value any) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return data
}

func TestCodexWriteGuardUsesPluginRoot(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("plugins", "codex", "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command   string `json:"command"`
				OnFailure string `json:"onFailure"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	command := config.Hooks["PreToolUse"][0].Hooks[0].Command
	if !strings.Contains(command, "${PLUGIN_ROOT}/") {
		t.Fatalf("command = %q, want a path rooted at ${PLUGIN_ROOT}", command)
	}
	if got := config.Hooks["PreToolUse"][0].Hooks[0].OnFailure; got != "" {
		t.Fatalf("onFailure = %q, want unsupported field omitted", got)
	}
}

func TestGeneratedPluginsAreCurrent(t *testing.T) {
	out := t.TempDir()
	unmanaged := filepath.Join(out, "last9", "plugin.json")
	if err := os.MkdirAll(filepath.Dir(unmanaged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unmanaged, []byte("unmanaged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	toolsPath := filepath.Join(t.TempDir(), "tools.json")
	var tools bytes.Buffer
	if err := dumpTools(&tools, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolsPath, tools.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", "./internal/cmd/generate-plugins", "-out", out, "-tools", toolsPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate plugins: %v\n%s", err, output)
	}
	for _, client := range []string{"amp", "claude", "codex", "cursor", "openai"} {
		assertSameTree(t, filepath.Join("plugins", client), filepath.Join(out, client))
	}
	if data, err := os.ReadFile(unmanaged); err != nil || string(data) != "unmanaged\n" {
		t.Fatalf("unmanaged plugin = %q, %v", data, err)
	}
}

func TestGeneratedPluginSkillsAreRendered(t *testing.T) {
	for _, client := range []string{"amp", "claude", "codex", "cursor", "openai", "skills"} {
		root := filepath.Join("plugins", client)
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if filepath.Ext(path) == ".md" && strings.Contains(string(data), "{{") {
				t.Errorf("%s contains an unrendered template action", path)
			}
			if entry.Name() == "SKILL.md" && strings.Contains(path, "diagnose-error-rate") && !strings.Contains(string(data), "get_emerging_log_patterns") {
				t.Errorf("%s omits the shared log novelty step", path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAgentSkillValidationCIHasNoSecrets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(".github", "workflows", "test.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	start := strings.Index(workflow, "\n  skill-validation:\n")
	end := strings.Index(workflow, "\n  test:\n")
	if start < 0 || end < start {
		t.Fatal("Agent Skill validation must run in its own job before the credentialed test job")
	}
	validationJob := workflow[start:end]
	if strings.Contains(validationJob, "secrets.") {
		t.Fatal("Agent Skill validation job must not receive repository secrets")
	}
	if !strings.Contains(validationJob, "cache: false") {
		t.Fatal("Agent Skill validation job must not share writable Go caches with credentialed tests")
	}
	if !strings.Contains(validationJob, "skills-ref validate") {
		t.Fatal("Agent Skill validation job must run skills-ref")
	}
	if strings.Contains(workflow[end:], "skills-ref") {
		t.Fatal("credentialed test job must not install or execute skills-ref")
	}
}

func TestAmpIncludesServedToolsNamedBySkills(t *testing.T) {
	var tools bytes.Buffer
	if err := dumpTools(&tools, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var dump struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(tools.Bytes(), &dump); err != nil {
		t.Fatal(err)
	}
	served := make(map[string]bool, len(dump.Tools))
	for _, tool := range dump.Tools {
		served[tool.Name] = true
	}

	data, err := os.ReadFile(filepath.Join("plugins", "amp", "last9", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]struct {
		IncludeTools []string `json:"includeTools"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	included := make(map[string]bool, len(config["last9"].IncludeTools))
	for _, name := range config["last9"].IncludeTools {
		included[name] = true
		if !served[name] {
			t.Errorf("includeTools contains unserved tool %q", name)
		}
	}
	err = filepath.WalkDir(filepath.Join("plugins", "amp", "last9"), func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for name := range served {
			if !included[name] && regexp.MustCompile(`\b`+name+`\b`).Match(body) {
				t.Errorf("%s names served tool %q missing from includeTools", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// get_session_replay's description sends agents to search_replays for journeys,
// so Amp must allow both or the pointer dead-ends.
func TestAmpIncludesBothReplayTools(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("plugins", "amp", "last9", "mcp.json"))
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]struct {
		IncludeTools []string `json:"includeTools"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"get_session_replay", "search_replays"} {
		if !slices.Contains(config["last9"].IncludeTools, name) {
			t.Errorf("Amp includeTools is missing %q", name)
		}
	}
}

func TestCodexWriteGuard(t *testing.T) {
	script := filepath.Join("plugins", "codex", "hooks", "validate_last9_write.py")
	tests := []struct {
		name  string
		event string
		code  int
	}{
		{"valid write", `{"tool_name":"mcp__last9__acknowledge_alert","tool_input":{"alert_group_id":"g","rule_id":"r","rule_type":"metric"}}`, 0},
		{"missing write field", `{"tool_name":"mcp__last9__acknowledge_alert","tool_input":{"rule_id":"r","rule_type":"metric"}}`, 2},
		{"unknown write field", `{"tool_name":"mcp__last9__acknowledge_alert","tool_input":{"alert_group_id":"g","rule_id":"r","rule_type":"metric","extra":true}}`, 2},
		{"valid nullable array", `{"tool_name":"mcp__last9__add_drop_rule","tool_input":{"name":"drop debug","filters":[{"key":"attributes[\"level\"]","value":"debug","operator":"equals","conjunction":"and"}]}}`, 0},
		{"invalid nullable array", `{"tool_name":"mcp__last9__add_drop_rule","tool_input":{"name":"drop debug","filters":"not-an-array"}}`, 2},
		{"conditional requires layout", `{"tool_name":"mcp__last9__create_dashboard","tool_input":{"dashboard":{"name":"x","panels":[{"name":"chart","queries":[],"visualization":{"type":"line"}}]}}}`, 2},
		{"read unaffected", `{"tool_name":"mcp__last9__get_alerts","tool_input":{}}`, 0},
		{"other server tool unaffected", `{"tool_name":"mcp__other__create_dashboard","tool_input":"not-an-object"}`, 0},
		{"empty input fails open", ``, 0},
		{"malformed input fails open", `{`, 0},
		{"array root fails open", `[]`, 0},
		{"null root fails open", `null`, 0},
		{"missing tool name fails open", `{"tool_input":{}}`, 0},
		{"null tool name fails open", `{"tool_name":null,"tool_input":{}}`, 0},
		{"numeric tool name fails open", `{"tool_name":5,"tool_input":{}}`, 0},
		{"write without tool input fails open", `{"tool_name":"mcp__last9__acknowledge_alert"}`, 0},
		{"write with non-object tool input fails open", `{"tool_name":"mcp__last9__acknowledge_alert","tool_input":"x"}`, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.Command("python3", script)
			cmd.Stdin = strings.NewReader(tt.event)
			output, err := cmd.CombinedOutput()
			if strings.Contains(string(output), "Traceback") {
				t.Fatalf("unexpected traceback:\n%s", output)
			}
			if tt.code == 0 && err != nil {
				t.Fatal(err)
			}
			if tt.code != 0 {
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != tt.code {
					t.Fatalf("exit = %v, want %d", err, tt.code)
				}
			}
		})
	}
}

func TestCodexWriteGuardIntegerSemantics(t *testing.T) {
	script := filepath.Join("plugins", "codex", "hooks", "validate_last9_write.py")
	fields := []struct {
		name     string
		event    string
		tooSmall string
		tooLarge string
	}{
		{"acknowledge mute_until", `{"tool_name":"mcp__last9__acknowledge_alert","tool_input":{"alert_group_id":"g","rule_id":"r","rule_type":"metric","mute_until":%s}}`, "", ""},
		{"attach channel_id", `{"tool_name":"mcp__last9__attach_notification_channel","tool_input":{"alert_group_id":"g","channel_id":%s,"severity":"breach"}}`, "", ""},
		{"delete channel_id", `{"tool_name":"mcp__last9__delete_notification_channel","tool_input":{"channel_id":%s}}`, "", ""},
		{"detach attachment_id", `{"tool_name":"mcp__last9__detach_notification_channel","tool_input":{"attachment_id":%s}}`, "", ""},
		{"create panel version", `{"tool_name":"mcp__last9__create_dashboard","tool_input":{"dashboard":{"name":"x","panels":[{"name":"p","version":%s,"visualization":{"type":"section"}}]}}}`, "0", "2"},
		{"create logs row_limit", `{"tool_name":"mcp__last9__create_dashboard","tool_input":{"dashboard":{"name":"x","panels":[{"name":"p","queries":[],"layout":{"x":0,"y":0,"w":1,"h":1},"visualization":{"type":"logs","logs_config":{"columns":[],"row_limit":%s}}}]}}}`, "0", "1001"},
		{"update panel version", `{"tool_name":"mcp__last9__update_dashboard","tool_input":{"id":"d","dashboard":{"name":"x","panels":[{"name":"p","version":%s,"visualization":{"type":"section"}}]}}}`, "0", "2"},
		{"update logs row_limit", `{"tool_name":"mcp__last9__update_dashboard","tool_input":{"id":"d","dashboard":{"name":"x","panels":[{"name":"p","queries":[],"layout":{"x":0,"y":0,"w":1,"h":1},"visualization":{"type":"logs","logs_config":{"columns":[],"row_limit":%s}}}]}}}`, "0", "1001"},
	}
	for _, field := range fields {
		for _, value := range []struct {
			name string
			json string
			code int
		}{
			{"integer literal", "1", 0},
			{"equivalent decimal", "1.0", 0},
			{"fraction", "1.5", 2},
			{"boolean", "true", 2},
			{"below minimum", field.tooSmall, 2},
			{"above maximum", field.tooLarge, 2},
		} {
			if value.json == "" {
				continue
			}
			t.Run(field.name+"/"+value.name, func(t *testing.T) {
				cmd := exec.Command("python3", script)
				cmd.Stdin = strings.NewReader(fmt.Sprintf(field.event, value.json))
				output, err := cmd.CombinedOutput()
				if value.code == 0 && err != nil {
					t.Fatalf("valid value rejected: %v\n%s", err, output)
				}
				if value.code != 0 {
					exit, ok := err.(*exec.ExitError)
					if !ok || exit.ExitCode() != value.code {
						t.Fatalf("exit = %v, want %d\n%s", err, value.code, output)
					}
				}
			})
		}
	}
}

func assertSameTree(t *testing.T, wantRoot, gotRoot string) {
	t.Helper()
	err := filepath.WalkDir(wantRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(wantRoot, path)
		if err != nil {
			return err
		}
		want, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		got, err := os.ReadFile(filepath.Join(gotRoot, rel))
		if err != nil {
			t.Errorf("generated file %s: %v", rel, err)
			return nil
		}
		if string(got) != string(want) {
			t.Errorf("generated file %s is stale", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
