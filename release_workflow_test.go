package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestMCPRegistryInstallationMetadata(t *testing.T) {
	type input struct {
		Name       string `json:"name"`
		IsRequired bool   `json:"isRequired"`
		IsSecret   bool   `json:"isSecret"`
		Value      string `json:"value"`
		Default    string `json:"default"`
	}
	var server struct {
		Name     string `json:"name"`
		Version  string `json:"version"`
		Packages []struct {
			RegistryType string `json:"registryType"`
			Identifier   string `json:"identifier"`
			Version      string `json:"version"`
			Transport    struct {
				Type string `json:"type"`
			} `json:"transport"`
			EnvironmentVariables []input `json:"environmentVariables"`
		} `json:"packages"`
		Remotes []struct {
			Type      string           `json:"type"`
			URL       string           `json:"url"`
			Variables map[string]input `json:"variables"`
		} `json:"remotes"`
	}
	var pkg struct {
		Name    string `json:"name"`
		MCPName string `json:"mcpName"`
	}
	for path, target := range map[string]any{"server.json": &server, "package.json": &pkg} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	if server.Name != "io.github.last9/last9-mcp-server" || pkg.MCPName != server.Name {
		t.Fatal("registry identity and npm ownership marker must match the Last9 namespace")
	}
	if len(server.Packages) != 1 || len(server.Remotes) != 1 {
		t.Fatal("registry must offer both npm stdio and hosted installation")
	}
	local := server.Packages[0]
	if local.RegistryType != "npm" || local.Identifier != pkg.Name || local.Transport.Type != "stdio" {
		t.Fatal("local installation must use the published npm package over stdio")
	}
	if server.Version == "" || local.Version != server.Version {
		t.Fatal("registry and npm installation versions must match")
	}
	if len(local.EnvironmentVariables) != 1 {
		t.Fatal("local installation must request a refresh token")
	}
	token := local.EnvironmentVariables[0]
	if token.Name != "LAST9_REFRESH_TOKEN" || !token.IsRequired || !token.IsSecret || token.Value != "" || token.Default != "" {
		t.Fatal("refresh token must be a required secret with no supplied value or default")
	}
	remote := server.Remotes[0]
	if remote.Type != "streamable-http" || remote.URL != "https://app.last9.io/api/v4/organizations/{org_slug}/mcp" {
		t.Fatal("hosted installation must use the organization-specific Streamable HTTP endpoint")
	}
	org, ok := remote.Variables["org_slug"]
	if !ok || !org.IsRequired || org.Value != "" || org.Default != "" {
		t.Fatal("hosted installation must ask for the user's organization rather than preselect one")
	}
}

func TestHomebrewDispatchIsIndependentAndFailsOnHTTPError(t *testing.T) {
	raw, err := os.ReadFile(".github/workflows/release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	jobStarts := regexp.MustCompile(`(?m)^  [a-z][a-z0-9-]*:\n`).FindAllStringIndex(workflow, -1)
	jobs := make(map[string]string, len(jobStarts))
	for i, start := range jobStarts {
		end := len(workflow)
		if i+1 < len(jobStarts) {
			end = jobStarts[i+1][0]
		}
		name := strings.TrimSuffix(strings.TrimSpace(workflow[start[0]:start[1]]), ":")
		jobs[name] = workflow[start[0]:end]
	}
	dispatchJob := jobs["dispatch-homebrew-tap"]
	if dispatchJob == "" {
		t.Fatal("release workflow must define a dispatch-homebrew-tap job")
	}
	for _, want := range []string{
		"needs: tag-and-release",
		"if: needs.tag-and-release.outputs.version_changed == 'true'",
		"curl -fsS",
		"needs.tag-and-release.outputs.new_version",
	} {
		if !strings.Contains(dispatchJob, want) {
			t.Errorf("dispatch-homebrew-tap job missing %q", want)
		}
	}

	tagJob := jobs["tag-and-release"]
	if strings.Contains(tagJob, "Trigger homebrew-tap update workflow") {
		t.Error("tag-and-release must not dispatch homebrew-tap; its failure would block artifact publishing")
	}
}
