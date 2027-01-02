package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"last9-mcp/internal/toolsets"
	agentskills "last9-mcp/skills"
)

var skillNamePattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)
var skillToolNamePattern = regexp.MustCompile(`\b(?:acknowledge|add|analyze|attach|create|delete|describe|detach|did|execute|get|grafana|list|mute|patch|preview|prometheus|reassign|recommend|search|send|set|update|validate)_[a-z0-9_]+\b`)
var skillToolsetsPattern = regexp.MustCompile(`last9-toolsets: "([a-z ]+)"`)
var skillDescriptionPattern = regexp.MustCompile(`(?m)^description: (.+)$`)

func TestSkillToolNamePatternIncludesDidYouMean(t *testing.T) {
	if !skillToolNamePattern.MatchString("did_you_mean") {
		t.Fatal("skill tool scanner does not match did_you_mean")
	}
}

func TestAgentSkillsStructure(t *testing.T) {
	entries, err := os.ReadDir("skills")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		found++
		name := entry.Name()
		if !skillNamePattern.MatchString(name) {
			t.Errorf("invalid skill directory %q", name)
		}
		path := filepath.Join("skills", name, "SKILL.md")
		body, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if lines := strings.Count(string(body), "\n") + 1; lines > 500 {
			t.Errorf("%s has %d lines; maximum is 500", path, lines)
		}
		if !strings.HasPrefix(string(body), "---\nname: "+name+"\n") {
			t.Errorf("%s frontmatter name must match its directory", path)
		}
		match := skillDescriptionPattern.FindSubmatch(body)
		if match == nil {
			t.Errorf("%s has no description", path)
		} else if err := validateSkillDescription(path, string(match[1])); err != nil {
			t.Error(err)
		}
	}
	if found != 21 {
		t.Errorf("found %d skills, want 21", found)
	}
}

func TestAgentSkillDescriptionLimit(t *testing.T) {
	if err := validateSkillDescription("SKILL.md", strings.Repeat("a", 1024)); err != nil {
		t.Fatalf("1024-character description: %v", err)
	}
	if err := validateSkillDescription("SKILL.md", strings.Repeat("a", 1025)); err == nil {
		t.Fatal("1025-character description passed validation")
	}
}

func TestAgentSkillMetadataUsesBlockMapping(t *testing.T) {
	entries, err := filepath.Glob("skills/*/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range entries {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "metadata: {") {
			t.Errorf("%s uses a flow mapping rejected by the reference validator", path)
		}
	}
}

func validateSkillDescription(path string, description string) error {
	if length := utf8.RuneCountInString(description); length > 1024 {
		return fmt.Errorf("%s description has %d characters; maximum is 1024", path, length)
	}
	return nil
}

// Every declared toolset must be the only one serving at least one named tool,
// so dropping any of them would leave the workflow short of a tool. A single
// declared toolset is exempt: an empty spec means every toolset.
func TestAgentSkillToolsetsAreFocused(t *testing.T) {
	for _, skill := range loadSkillToolsets(t) {
		if len(skill.declared) < 2 {
			continue
		}
		for _, dropped := range skill.declared {
			var rest []string
			for _, declared := range skill.declared {
				if declared != dropped {
					rest = append(rest, declared)
				}
			}
			set, err := toolsets.Parse(strings.Join(rest, ","))
			if err != nil {
				t.Fatal(err)
			}
			needed := false
			for _, name := range skill.tools {
				if !set.Allows(name) {
					needed = true
					break
				}
			}
			if !needed {
				t.Errorf("%s declares surplus toolset %q", skill.path, dropped)
			}
		}
	}
}

func TestAgentSkillContentCompatibility(t *testing.T) {
	want := map[string]string{
		"analyze-slow-queries/SKILL.md":                         "b521510578715154d3a789013085caf5dc749cc4f8eedb1072fc9621df5e6c99",
		"author-alert/SKILL.md":                                 "f71eb37a4030360a3b7695d56223d9501a8ea38a232a49b089f3d8f4395d7f4e",
		"diagnose-error-rate/SKILL.md":                          "c9b23f3e8e915b9e290f6f1a7657f2ab341f41c5c468bf888636658a6e01a8a1",
		"exception-root-cause-investigation/SKILL.md":           "63afa54db8e5a3344758a185de9ceeb6883f786d89b9f4c2551f1c3ea28d567a",
		"investigate-latency-spike/SKILL.md":                    "471071938d21837cde02d7a5ec4c927a62b8eeacb09df67dadc3724baffe7cbd",
		"last9-dashboards/SKILL.md":                             "42e43c2e0d1c27d0dad11aa5a156c1b726ca0d887cd56b82e8c2f02030be67e0",
		"last9-dashboards/references/dashboard_examples.md":     "4f08f4cf5cb4bd60407a07f174b566ddd876fc49b1d4b3b585aa47d2ae412ec1",
		"last9-query-languages/SKILL.md":                        "9ff863b3d2c12a626eb6cdc576b2cd030e61babb9d4e217cbfd367dc322bc704",
		"last9-query-languages/references/logjson.md":           "942fd014fc23b20e431963c88df2f11d95e15ebfe54bc4f7911e8719fbe8ba56",
		"last9-query-languages/references/metrics.md":           "d07e4f4c260d7e5c769a17edf08532cd9869a54e140ef8196b0a237d30d3fd75",
		"last9-query-languages/references/service_logs.md":      "f9b2331ec2dd25308ca357c6b44766e0a7d3e19aac6fd5585813448abeb0b453",
		"last9-query-languages/references/tracejson.md":         "a93bc99204a922871776314ee433271503305dee71229f541e765cc931f1f233",
		"on-call-runbook/SKILL.md":                              "5502a3520551f150bbce4e13c20e27c8862a3490455c127d366b750a2b36c9f5",
		"on-call-runbook/references/tool_recipes.md":            "18b42201443a587ecac63cc8f1b97ea08c27038c8797e7c188215852ce619124",
		"scoped-log-attribute-discovery/SKILL.md":               "6470c0e42bc841585981db575252f61a097cc0aeb3710b3d5197129311df603d",
		"scoped-log-attribute-discovery/references/partials.md": "c78fef27dd69f9fa81282a27bcfd7046f4dd1d6c0aa889ccbdf07171c90b5f12",
		"investigate-latency-spike/references/investigation.md": "91ea9857afee1fcb75a2a0b4f6bac76bcb5243168be6f11ad313e0e90e87ec87",
		"author-alert/references/alerting.md":                   "1cc4497211d307be900dddaac88a7548fdc570e9b5c11ef7de8018de3fde9b1c",
	}
	for path, digest := range want {
		body, err := agentskills.Body(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(body))); got != digest {
			t.Errorf("%s content digest = %s, want %s", path, got, digest)
		}
	}
}

func TestTraceJSONExceptionCountingGuidance(t *testing.T) {
	body, err := agentskills.Body("last9-query-languages/references/tracejson.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range []string{
		"trace-derived exception counter occurrences, not spans containing exceptions",
		"service, span name, span kind, and environment",
		"defaults to 20 ranked rows",
		"check the result for truncation before summing rows",
	} {
		if !strings.Contains(body, required) {
			t.Errorf("tracejson exception guidance missing %q", required)
		}
	}
}

// The served manual must state the same regexp label-key grammar that
// validateRegexpParseLabels enforces, or models keep generating rejected keys.
func TestLogJSONRegexpLabelKeyGuidance(t *testing.T) {
	body, err := agentskills.Body("last9-query-languages/references/logjson.md")
	if err != nil {
		t.Fatal(err)
	}
	const required = `regexp keys must be 1-based capture group numbers ("$1", "$2", …; not "$0" or "$name")`
	if !strings.Contains(body, required) {
		t.Errorf("logjson regexp labels guidance missing %q", required)
	}
}

func TestAgentSkillsOnlyNameRegisteredTools(t *testing.T) {
	toolsSource, err := os.ReadFile("tools.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, match := range regexp.MustCompile(`Name:\s+"([a-z0-9_]+)"`).FindAllStringSubmatch(string(toolsSource), -1) {
		registered[match[1]] = true
	}
	nonTools := map[string]bool{
		"add_panel": true, "create_dashboard_guide": true, "search_stats": true,
		"set_title": true, "set_variable": true, "update_panel": true,
		"mute_until": true,
	}
	err = filepath.WalkDir("skills", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		body, readErr := agentskills.Body(strings.TrimPrefix(path, "skills/"))
		if readErr != nil {
			return readErr
		}
		for _, name := range skillToolNamePattern.FindAllString(body, -1) {
			if !registered[name] && !nonTools[name] {
				t.Errorf("%s names unregistered tool %q", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAgentSkillToolsetsServeNamedTools(t *testing.T) {
	servedByToolsets := make(map[string]map[string]bool)
	for _, skill := range loadSkillToolsets(t) {
		declared := strings.Join(skill.declared, ",")
		if declared == "none" {
			declared = "logs"
		}
		served, ok := servedByToolsets[declared]
		if ok {
			for _, name := range skill.tools {
				if !served[name] {
					t.Errorf("%s names %q but its declared toolsets do not serve it", skill.path, name)
				}
			}
			continue
		}
		set, err := toolsets.Parse(declared)
		if err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := dumpTools(&output, toolsets.Filter{Tools: set}); err != nil {
			t.Fatal(err)
		}
		var dump struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(output.Bytes(), &dump); err != nil {
			t.Fatal(err)
		}
		served = make(map[string]bool, len(dump.Tools))
		for _, tool := range dump.Tools {
			served[tool.Name] = true
		}
		servedByToolsets[declared] = served
		for _, name := range skill.tools {
			if !served[name] {
				t.Errorf("%s names %q but its declared toolsets do not serve it", skill.path, name)
			}
		}
	}
}

type skillToolsets struct {
	path     string
	declared []string
	tools    []string // registered tools named in the workflow body
}

func loadSkillToolsets(t *testing.T) []skillToolsets {
	t.Helper()
	registered := registeredToolNamesFromSource(t)
	var skills []skillToolsets
	err := filepath.WalkDir("skills", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Base(path) != "SKILL.md" {
			return err
		}
		document, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		match := skillToolsetsPattern.FindSubmatch(document)
		if match == nil {
			t.Errorf("%s has no last9-toolsets metadata", path)
			return nil
		}
		skill := skillToolsets{path: path, declared: strings.Fields(string(match[1]))}
		skillDir := filepath.Dir(path)
		readErr = filepath.WalkDir(skillDir, func(documentPath string, documentEntry os.DirEntry, walkErr error) error {
			if walkErr != nil || documentEntry.IsDir() || filepath.Ext(documentPath) != ".md" {
				return walkErr
			}
			body, bodyErr := agentskills.Body(strings.TrimPrefix(documentPath, "skills/"))
			if bodyErr != nil {
				return bodyErr
			}
			for _, name := range skillToolNamePattern.FindAllString(body, -1) {
				if registered[name] {
					skill.tools = append(skill.tools, name)
				}
			}
			return nil
		})
		if readErr != nil {
			return readErr
		}
		skills = append(skills, skill)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return skills
}

func registeredToolNamesFromSource(t *testing.T) map[string]bool {
	t.Helper()
	toolsSource, err := os.ReadFile("tools.go")
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, match := range regexp.MustCompile(`Name:\s+"([a-z0-9_]+)"`).FindAllStringSubmatch(string(toolsSource), -1) {
		registered[match[1]] = true
	}
	return registered
}

func TestQuerySkillParameterTablesMatchServedSchemas(t *testing.T) {
	var output bytes.Buffer
	if err := dumpTools(&output, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var dump struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(output.Bytes(), &dump); err != nil {
		t.Fatal(err)
	}
	schemas := make(map[string]map[string]bool, len(dump.Tools))
	for _, tool := range dump.Tools {
		props := make(map[string]bool, len(tool.InputSchema.Properties))
		for prop := range tool.InputSchema.Properties {
			props[prop] = true
		}
		schemas[tool.Name] = props
	}

	rowPattern := regexp.MustCompile("(?m)^\\|\\s*`([a-z0-9_]+)`\\s*\\|[^|]+\\|([^|]+)\\|")
	paramPattern := regexp.MustCompile("`([a-z0-9_]+)`")
	for _, path := range []string{"skills/last9-logs/SKILL.md", "skills/last9-traces/SKILL.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		section := strings.SplitN(string(raw), "## Tool parameters at a glance", 2)
		if len(section) != 2 {
			t.Fatalf("%s missing Tool parameters at a glance section", path)
		}
		table := strings.SplitN(section[1], "\n## ", 2)[0]
		rows := rowPattern.FindAllStringSubmatch(table, -1)
		if len(rows) == 0 {
			t.Fatalf("%s Tool parameters at a glance table has no rows", path)
		}
		for _, row := range rows {
			toolName := row[1]
			props, ok := schemas[toolName]
			if !ok {
				t.Errorf("%s documents unknown tool %q", path, toolName)
				continue
			}
			for _, match := range paramPattern.FindAllStringSubmatch(row[2], -1) {
				param := match[1]
				if !props[param] {
					t.Errorf("%s documents unknown parameter %q for %s", path, param, toolName)
				}
			}
		}
		if path == "skills/last9-logs/SKILL.md" && strings.Contains(string(raw), "get_service_logs` (simple: `service`") {
			t.Errorf("%s step 5 uses `service` instead of `service_name` for get_service_logs", path)
		}
	}
}
