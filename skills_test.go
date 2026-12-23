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
	if found != 11 {
		t.Errorf("found %d skills, want 11", found)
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
		"diagnose-error-rate/SKILL.md":                          "de7c6443c474af8119349e21e80b396a7ad9fd496be6479598c2d1135825c4a3",
		"exception-root-cause-investigation/SKILL.md":           "8c570d11ed6baa5bb6321f84eeda44b78438942f75a0fd929ff903386d22f94a",
		"investigate-latency-spike/SKILL.md":                    "5dad5bfb71b6391f4b75da6335abf0f8df07a379304f93c3efd0af21f265e15d",
		"last9-dashboards/SKILL.md":                             "42e43c2e0d1c27d0dad11aa5a156c1b726ca0d887cd56b82e8c2f02030be67e0",
		"last9-dashboards/references/dashboard_examples.md":     "4f08f4cf5cb4bd60407a07f174b566ddd876fc49b1d4b3b585aa47d2ae412ec1",
		"last9-query-languages/SKILL.md":                        "9ff863b3d2c12a626eb6cdc576b2cd030e61babb9d4e217cbfd367dc322bc704",
		"last9-query-languages/references/logjson.md":           "010e073fac83e5042441639f3c18ad1b9e72027d34043ed3f0bbedccea9cac18",
		"last9-query-languages/references/metrics.md":           "d07e4f4c260d7e5c769a17edf08532cd9869a54e140ef8196b0a237d30d3fd75",
		"last9-query-languages/references/service_logs.md":      "39f1fcc4a1f087ea5863eb6c8942fc987c3a45a8a43e57275258c452abb2f776",
		"last9-query-languages/references/tracejson.md":         "a93bc99204a922871776314ee433271503305dee71229f541e765cc931f1f233",
		"on-call-runbook/SKILL.md":                              "8bd1f9c0d3ce9717759f5b8012c42bb33b47b3de7e08e4926097ddf9ea870e9c",
		"on-call-runbook/references/tool_recipes.md":            "18b42201443a587ecac63cc8f1b97ea08c27038c8797e7c188215852ce619124",
		"scoped-log-attribute-discovery/SKILL.md":               "6470c0e42bc841585981db575252f61a097cc0aeb3710b3d5197129311df603d",
		"scoped-log-attribute-discovery/references/partials.md": "f69fa92e593dd01f745c71d6a21ca0b53cf9baf775e9b6f16f0a5cfd8057cfd3",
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
