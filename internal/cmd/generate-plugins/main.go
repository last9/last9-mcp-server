package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	last9skills "last9-mcp/skills"
)

const serverURL = "https://app.last9.io/api/v4/organizations/${LAST9_ORG_SLUG}/mcp"

// identifier matches every snake_case word; generateAmp keeps only served tool names.
var identifier = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\b`)

var generatedClients = []string{"amp", "claude", "codex", "cursor", "skills"}

func main() {
	out := flag.String("out", "plugins", "generated bundle directory")
	tools := flag.String("tools", "", "dump-tools JSON used for write schemas")
	flag.Parse()
	if err := generate(*out, *tools); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(out, toolsPath string) error {
	for _, client := range generatedClients {
		if err := os.RemoveAll(filepath.Join(out, client)); err != nil {
			return err
		}
	}
	for _, client := range []string{"claude", "cursor"} {
		if err := copySkills(filepath.Join(out, client, "skills")); err != nil {
			return err
		}
	}
	if err := copySkills(filepath.Join(out, "codex", ".agents", "skills")); err != nil {
		return err
	}
	if err := copySkills(filepath.Join(out, "codex", "skills")); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(out, "claude", ".claude-plugin", "plugin.json"), manifest("last9")); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(out, "cursor", ".cursor-plugin", "plugin.json"), manifest("last9")); err != nil {
		return err
	}
	codexManifest := manifest("last9")
	codexManifest["hooks"] = "./hooks/hooks.json"
	codexManifest["skills"] = "./skills/"
	codexManifest["mcpServers"] = "./.mcp.json"
	codexManifest["interface"] = map[string]any{
		"displayName": "Last9", "shortDescription": "Investigate production with Last9 telemetry.",
		"longDescription": "Use Last9 skills and its hosted MCP server to investigate production telemetry and manage observability resources.",
		"developerName":   "Last9", "category": "Developer Tools", "websiteURL": "https://last9.io/mcp",
		"capabilities":  []string{"Skills", "MCP", "Write guard"},
		"defaultPrompt": []string{"Investigate the current production incident with Last9."},
	}
	if err := writeJSON(filepath.Join(out, "codex", ".codex-plugin", "plugin.json"), codexManifest); err != nil {
		return err
	}
	for _, client := range []string{"claude", "cursor", "codex"} {
		if err := writeJSON(filepath.Join(out, client, ".mcp.json"), map[string]any{
			"mcpServers": map[string]any{"last9": map[string]string{"type": "http", "url": serverURL}},
		}); err != nil {
			return err
		}
	}
	if err := copySkills(filepath.Join(out, "skills")); err != nil {
		return err
	}
	if err := generateCodexGuard(filepath.Join(out, "codex"), toolsPath); err != nil {
		return err
	}
	return generateAmp(filepath.Join(out, "amp", "last9"), toolsPath)
}

func generateCodexGuard(dst, toolsPath string) error {
	if toolsPath == "" {
		return fmt.Errorf("-tools is required")
	}
	data, err := os.ReadFile(toolsPath)
	if err != nil {
		return err
	}
	var dump struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
			Annotations struct {
				ReadOnly bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(data, &dump); err != nil {
		return fmt.Errorf("decode tools: %w", err)
	}
	schemas := map[string]any{}
	for _, tool := range dump.Tools {
		if !tool.Annotations.ReadOnly {
			schemas[tool.Name] = tool.InputSchema
		}
	}
	if err := writeJSON(filepath.Join(dst, "hooks", "write-tool-schemas.json"), schemas); err != nil {
		return err
	}
	if err := copyTree("internal/pluginbundle/codex", filepath.Join(dst, "hooks")); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dst, "hooks", "hooks.json"), map[string]any{
		"description": "Opt-in validation for Last9 write-tool arguments.",
		"hooks": map[string]any{"PreToolUse": []any{map[string]any{
			"matcher": "^mcp__last9__", "hooks": []any{map[string]any{
				"type": "command", "command": "python3 ${PLUGIN_ROOT}/hooks/validate_last9_write.py", "timeout": 5,
			}},
		}}},
	})
}

func manifest(name string) map[string]any {
	return map[string]any{
		"name": name, "version": "0.1.0", "description": "Investigate production telemetry and manage Last9 observability resources.",
		"author": map[string]string{"name": "Last9"}, "homepage": "https://last9.io/mcp", "repository": "https://github.com/last9/last9-mcp-server", "license": "Apache-2.0",
	}
}

func generateAmp(dst, toolsPath string) error {
	served, err := servedToolNames(toolsPath)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir("skills")
	if err != nil {
		return err
	}
	var names, tools []string
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
		err := filepath.WalkDir(filepath.Join("skills", entry.Name()), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, name := range identifier.FindAllString(string(body), -1) {
				if served[name] && !seen[name] {
					seen[name] = true
					tools = append(tools, name)
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	sort.Strings(names)
	sort.Strings(tools)
	body := "---\nname: last9\ndescription: Use Last9 telemetry and workflows to investigate incidents, query observability data, build dashboards, and author alerts.\n---\n\nLoad the focused skill under `references/skills/` that matches the task. Available skills:\n\n"
	for _, name := range names {
		body += "- `" + name + "`\n"
	}
	if err := writeFile(filepath.Join(dst, "SKILL.md"), []byte(body)); err != nil {
		return err
	}
	if err := copySkills(filepath.Join(dst, "references", "skills")); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dst, "mcp.json"), map[string]any{
		"last9": map[string]any{"url": serverURL, "includeTools": tools},
	})
}

func servedToolNames(toolsPath string) (map[string]bool, error) {
	data, err := os.ReadFile(toolsPath)
	if err != nil {
		return nil, err
	}
	var dump struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(data, &dump); err != nil {
		return nil, fmt.Errorf("decode tools: %w", err)
	}
	served := make(map[string]bool, len(dump.Tools))
	for _, tool := range dump.Tools {
		served[tool.Name] = true
	}
	return served, nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return writeSourceFile(filepath.Join(dst, rel), data, entry)
	})
}

func copySkills(dst string) error {
	return filepath.WalkDir("skills", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel("skills", path)
		if err != nil {
			return err
		}
		if !strings.Contains(rel, string(filepath.Separator)) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(rel, ".md") {
			data, err = last9skills.Render(filepath.ToSlash(rel), data)
			if err != nil {
				return err
			}
		}
		return writeSourceFile(filepath.Join(dst, rel), data, entry)
	})
}

// writeSourceFile keeps a source file's executable bit so scripts that skills
// invoke directly stay runnable from every generated bundle.
func writeSourceFile(path string, data []byte, src fs.DirEntry) error {
	info, err := src.Info()
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if info.Mode().Perm()&0o111 != 0 {
		perm = 0o755
	}
	return writeFileMode(path, data, perm)
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'))
}

func writeFile(path string, data []byte) error {
	return writeFileMode(path, data, 0o644)
}

func writeFileMode(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strings.ReplaceAll(string(data), "\r\n", "\n")), perm)
}
