package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

const geminiExtensionURL = "https://app.last9.io/api/mcp?toolsets=investigate&ref=gemini-ext"

func TestGeminiExtensionManifest(t *testing.T) {
	raw, err := os.ReadFile("gemini-extension.json")
	if err != nil {
		t.Fatal(err)
	}

	pkgRaw, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pkgRaw, &pkg); err != nil {
		t.Fatalf("package.json: %v", err)
	}

	if err := validateGeminiExtension(raw, pkg.Version); err != nil {
		t.Fatalf("gemini-extension.json: %v", err)
	}
}

func TestGeminiExtensionManifestRejects(t *testing.T) {
	const valid = `{
  "name": "last9",
  "version": "1.2.3",
  "description": "d",
  "mcpServers": {"last9": {"url": "` + geminiExtensionURL + `", "type": "http"}}
}`
	if err := validateGeminiExtension([]byte(valid), "1.2.3"); err != nil {
		t.Fatalf("valid control rejected: %v", err)
	}

	server := func(extra string) string {
		return strings.Replace(valid, `"type": "http"`, `"type": "http", `+extra, 1)
	}
	cases := map[string]struct {
		manifest string
		want     string
	}{
		"version drift":   {strings.Replace(valid, "1.2.3", "1.2.2", 1), "version"},
		"missing url":     {strings.Replace(valid, `"url": "`+geminiExtensionURL+`", `, "", 1), "url"},
		"wider toolsets":  {strings.Replace(valid, "toolsets=investigate", "toolsets=all", 1), "url"},
		"sse type":        {strings.Replace(valid, `"type": "http"`, `"type": "sse"`, 1), "type"},
		"no last9 server": {strings.Replace(valid, `"last9": {`, `"other": {`, 1), "last9"},
		"second server":   {strings.Replace(valid, `"last9": {`, `"other": {"command": "sh"}, "last9": {`, 1), "last9"},
		"httpUrl":         {server(`"httpUrl": "x"`), "httpUrl"},
		"command":         {server(`"command": "x"`), "command"},
		"args":            {server(`"args": ["x"]`), "args"},
		"env":             {server(`"env": {"K": "v"}`), "env"},
		"headers":         {server(`"headers": {"Authorization": "Bearer x"}`), "headers"},
		"trust":           {server(`"trust": true`), "trust"},
		"oauth":           {server(`"oauth": {"enabled": true}`), "oauth"},
		"settings":        {strings.Replace(valid, `"description": "d",`, `"description": "d", "settings": [],`, 1), "settings"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := validateGeminiExtension([]byte(tc.manifest), "1.2.3")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}

// validateGeminiExtension checks the public, crawled manifest. Keys are
// allowlisted so it can never gain secrets, a local command or `trust`.
func validateGeminiExtension(raw []byte, pkgVersion string) error {
	var ext struct {
		Name        string                                `json:"name"`
		Version     string                                `json:"version"`
		Description string                                `json:"description"`
		MCPServers  map[string]map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &ext); err != nil {
		return err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := allowOnlyKeys(top, "name", "version", "description", "mcpServers"); err != nil {
		return err
	}

	if ext.Name != "last9" {
		return fmt.Errorf("name = %q, want last9", ext.Name)
	}
	if ext.Version == "" || ext.Version != pkgVersion {
		return fmt.Errorf("version = %q, want package.json version %q", ext.Version, pkgVersion)
	}
	if ext.Description == "" {
		return fmt.Errorf("description must be set for the Gemini gallery")
	}

	server, ok := ext.MCPServers["last9"]
	if !ok || len(ext.MCPServers) != 1 {
		return fmt.Errorf("mcpServers must contain only last9")
	}
	if err := allowOnlyKeys(server, "url", "type"); err != nil {
		return fmt.Errorf("mcpServers.last9: %w (hosted URL only; OAuth is discovered on 401)", err)
	}
	var url, typ string
	_ = json.Unmarshal(server["url"], &url)
	_ = json.Unmarshal(server["type"], &typ)
	if typ != "http" {
		return fmt.Errorf("type = %q, want http", typ)
	}
	if url != geminiExtensionURL {
		return fmt.Errorf("url = %q, want investigate toolset with gemini-ext attribution", url)
	}
	return nil
}

func allowOnlyKeys(obj map[string]json.RawMessage, allowed ...string) error {
	for key := range obj {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("unexpected key %q", key)
		}
	}
	return nil
}
