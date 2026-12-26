package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func validatePluginManifestKeys(raw []byte) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	forbidden := map[string]bool{
		"Authorization": true,
		"args":          true,
		"command":       true,
		"commands":      true,
		"env":           true,
		"headers":       true,
		"hooks":         true,
	}
	var check func(any) error
	check = func(value any) error {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				if forbidden[key] {
					return fmt.Errorf("forbidden plugin manifest key %q", key)
				}
				if err := check(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := check(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return check(value)
}

type pluginMarketplaceEntry struct {
	Name       string          `json:"name"`
	Source     string          `json:"source"`
	MCPServers json.RawMessage `json:"mcpServers"`
}

func validatePluginMarketplaceEntry(entry pluginMarketplaceEntry) error {
	if len(entry.MCPServers) != 0 {
		return fmt.Errorf("marketplace plugin %q must not define MCP connection settings", entry.Name)
	}
	return nil
}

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
		Version string `json:"version"`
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
	if server.Version == "" || local.Version != server.Version || server.Version != pkg.Version {
		t.Fatal("registry and npm installation versions must match package.json")
	}
	if len(local.EnvironmentVariables) != 1 {
		t.Fatal("local installation must request a refresh token")
	}
	token := local.EnvironmentVariables[0]
	if token.Name != "LAST9_REFRESH_TOKEN" || !token.IsRequired || !token.IsSecret || token.Value != "" || token.Default != "" {
		t.Fatal("refresh token must be a required secret with no supplied value or default")
	}
	remote := server.Remotes[0]
	if remote.Type != "streamable-http" || remote.URL != "https://app.last9.io/api/mcp" {
		t.Fatal("hosted installation must use the shared Streamable HTTP endpoint")
	}
	if len(remote.Variables) != 0 {
		t.Fatal("hosted installation must not request URL template variables")
	}
}

func TestPluginInstallationMetadata(t *testing.T) {
	readJSON := func(t *testing.T, path string, target any) {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := validatePluginManifestKeys(raw); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	type manifest struct {
		Schema     string                       `json:"$schema"`
		Name       string                       `json:"name"`
		Version    string                       `json:"version"`
		License    string                       `json:"license"`
		MCPServers map[string]map[string]string `json:"mcpServers"`
	}
	const root = "plugins/last9"
	var portable manifest
	readJSON(t, root+"/plugin.json", &portable)
	if portable.Schema != "https://agent-plugins.org/schemas/1.0.0/plugin.schema.json" || portable.Name != "last9" || portable.Version == "" || portable.License != "Apache-2.0" {
		t.Fatal("portable plugin must declare its schema, Last9 identity, version, and license")
	}
	for _, host := range []string{"portable", "claude", "cursor"} {
		t.Run(host, func(t *testing.T) {
			var config manifest
			wantTransport := "http"
			if host == "portable" {
				readJSON(t, root+"/mcp.json", &config)
				wantTransport = "streamable-http"
				if config.Schema != "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json" {
					t.Fatal("portable MCP configuration must declare its schema")
				}
			} else {
				readJSON(t, root+"/."+host+"-plugin/plugin.json", &config)
				if config.Name != portable.Name || config.Version != portable.Version || config.License != portable.License {
					t.Fatal("compatibility manifest identity, version, and license must match the portable plugin")
				}
				var marketplace struct {
					Name    string                   `json:"name"`
					Plugins []pluginMarketplaceEntry `json:"plugins"`
				}
				readJSON(t, "."+host+"-plugin/marketplace.json", &marketplace)
				if marketplace.Name != "last9-plugins" || len(marketplace.Plugins) != 1 {
					t.Fatal("marketplace must contain the Last9 plugin")
				}
				entry := marketplace.Plugins[0]
				if err := validatePluginMarketplaceEntry(entry); err != nil {
					t.Fatal(err)
				}
				if entry.Name != portable.Name || filepath.ToSlash(filepath.Clean(entry.Source)) != root {
					t.Fatal("marketplace must resolve the packaged plugin, not the server repository root")
				}
			}
			server := config.MCPServers["last9"]
			if len(config.MCPServers) != 1 || server["type"] != wantTransport || server["url"] != "https://app.last9.io/api/mcp" {
				t.Fatal("plugin must connect to the shared endpoint with the host's transport spelling")
			}
			if len(server) != 2 {
				t.Fatal("hosted plugin must not embed credentials, local commands, or extra connection settings")
			}
		})
	}
}

func TestPluginManifestRejectsForbiddenTopLevelKeys(t *testing.T) {
	tests := map[string]string{
		"top-level hooks": `{"name":"last9","hooks":{}}`,
		"nested commands": `{"name":"last9","metadata":{"commands":[]}}`,
	}
	for name, manifest := range tests {
		t.Run(name, func(t *testing.T) {
			if err := validatePluginManifestKeys([]byte(manifest)); err == nil {
				t.Fatal("plugin manifest accepted a forbidden key")
			}
		})
	}
}

func TestMarketplaceRejectsConnectionSettings(t *testing.T) {
	entry := pluginMarketplaceEntry{
		Name:       "last9",
		Source:     "plugins/last9",
		MCPServers: json.RawMessage(`{"last9":{"url":"https://example.invalid/mcp"}}`),
	}
	if err := validatePluginMarketplaceEntry(entry); err == nil {
		t.Fatal("marketplace entry with connection settings was accepted")
	}
}

func releaseWorkflowJobs(t *testing.T) map[string]string {
	t.Helper()
	return workflowJobs(t, ".github/workflows/release.yaml")
}

func workflowJobs(t *testing.T, path string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(path)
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
	return jobs
}

func requireJobContains(t *testing.T, jobs map[string]string, name string, wants ...string) string {
	t.Helper()
	job := jobs[name]
	if job == "" {
		t.Fatalf("release workflow must define a %s job", name)
	}
	for _, want := range wants {
		if !strings.Contains(job, want) {
			t.Errorf("%s job missing %q", name, want)
		}
	}
	return job
}

func TestHomebrewDispatchIsIndependentAndFailsOnHTTPError(t *testing.T) {
	jobs := releaseWorkflowJobs(t)
	requireJobContains(t, jobs, "dispatch-homebrew-tap",
		"needs: tag-and-release",
		"needs.tag-and-release.result == 'success' && needs.tag-and-release.outputs.version_changed == 'true'",
		"curl -fsS",
		"needs.tag-and-release.outputs.new_version",
	)

	tagJob := jobs["tag-and-release"]
	if strings.Contains(tagJob, "Trigger homebrew-tap update workflow") {
		t.Error("tag-and-release must not dispatch homebrew-tap; its failure would block artifact publishing")
	}
}

// Manual dispatch re-runs one downstream publish for an existing release, so
// each re-runnable job must gate on its target and validate the free-form
// version before any step uses it.
func TestManualDispatchRerunsOnlySelectedPublish(t *testing.T) {
	jobs := releaseWorkflowJobs(t)
	targets := map[string]string{
		"dispatch-homebrew-tap": "inputs.target == 'homebrew' || inputs.target == 'both'",
		"publish-mcp-registry":  "inputs.target == 'registry' || inputs.target == 'both'",
	}
	for name, target := range targets {
		job := requireJobContains(t, jobs, name,
			"always() &&",
			"github.event_name == 'workflow_dispatch' && ("+target+")",
			"VERSION: ${{ needs.tag-and-release.outputs.new_version || inputs.version }}",
			"name: Validate version input",
			`=~ ^[0-9]+\.[0-9]+\.[0-9]+$`,
		)
		steps := job[strings.Index(job, "steps:"):]
		if first := strings.Index(steps, "- name:"); !strings.HasPrefix(steps[first:], "- name: Validate version input") {
			t.Errorf("%s must validate the dispatched version before any other step", name)
		}
		for _, line := range strings.Split(steps, "\n") {
			if strings.Contains(line, "inputs.version") && !strings.Contains(line, "ref: v${{") {
				t.Errorf("%s interpolates inputs.version outside checkout ref; pass it through env: %s", name, strings.TrimSpace(line))
			}
		}
	}
	for _, name := range []string{"tag-and-release", "publish-npm", "build-docker", "docker-manifest"} {
		if strings.Contains(jobs[name], "workflow_dispatch") {
			t.Errorf("%s must stay skipped on manual dispatch so nothing is re-tagged or rebuilt", name)
		}
	}
}

func TestRegistryPublishWaitsForNpmPropagation(t *testing.T) {
	job := requireJobContains(t, releaseWorkflowJobs(t), "publish-mcp-registry",
		"needs.publish-npm.result == 'success'",
		`npm view "@last9/mcp-server@${VERSION}" version`,
	)
	wait := strings.Index(job, "name: Wait for npm package to be visible")
	login := strings.Index(job, "name: Authenticate to MCP Registry")
	publish := strings.Index(job, "name: Publish to MCP Registry")
	if wait < 0 || publish < 0 || wait > publish {
		t.Error("publish-mcp-registry must wait for the npm version before publishing; the registry 404s on propagation lag")
	}
	// The registry JWT lives five minutes and the wait can take ten.
	if login < 0 || login < wait || login > publish {
		t.Error("publish-mcp-registry must authenticate after the npm wait and before publishing; a token from before the wait can expire")
	}
}

// Setup steps share the job budget with `go test`, so a job deadline at or
// near the Go timeout kills a stalled suite before Go dumps goroutine stacks.
func TestJobDeadlinesLeaveHeadroomAboveGoTestTimeouts(t *testing.T) {
	const headroomMinutes = 5
	jobTimeout := regexp.MustCompile(`(?m)^    timeout-minutes: (\d+)$`)
	goTestTimeout := regexp.MustCompile(`go test [^\n]*-timeout (\d+)m`)
	for _, path := range []string{".github/workflows/release.yaml", ".github/workflows/test.yaml"} {
		for name, job := range workflowJobs(t, path) {
			goTests := goTestTimeout.FindAllStringSubmatch(job, -1)
			if len(goTests) == 0 {
				continue
			}
			deadline := jobTimeout.FindStringSubmatch(job)
			if deadline == nil {
				t.Errorf("%s: job %s runs go test without timeout-minutes", path, name)
				continue
			}
			var testMinutes int
			for _, m := range goTests {
				testMinutes += atoiOrFatal(t, m[1])
			}
			if limit := atoiOrFatal(t, deadline[1]); limit < testMinutes+headroomMinutes {
				t.Errorf("%s: job %s has timeout-minutes %d; go test timeouts total %dm, so it needs at least %d",
					path, name, limit, testMinutes, testMinutes+headroomMinutes)
			}
		}
	}
}

func atoiOrFatal(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The gha cache backend needs the runner's cache URL and token, which only
// actions receive; a `docker buildx build --cache-to type=gha` in a run: step
// fails the build and so blocks the image push.
func TestDockerBuildCacheGoesThroughBuildPushAction(t *testing.T) {
	job := requireJobContains(t, releaseWorkflowJobs(t), "build-docker",
		"uses: docker/setup-buildx-action@v3",
		"uses: docker/build-push-action@v6",
		"cache-from: type=gha,scope=mcp-${{ matrix.arch }}",
		"cache-to: type=gha,mode=max,scope=mcp-${{ matrix.arch }}",
		"push: true",
	)
	for _, flag := range []string{"--cache-from", "--cache-to"} {
		if strings.Contains(job, flag) {
			t.Errorf("build-docker passes %s on the CLI; run: steps have no gha cache credentials", flag)
		}
	}
}

// Cache mounts are not exported to the gha cache, and release runners start
// empty. A mount at /go/pkg/mod would keep downloaded modules out of the
// cached `go mod download` layer and hide them from the build step.
func TestDockerfileKeepsModulesInCachedLayer(t *testing.T) {
	raw, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "target=/go/pkg/mod") {
		t.Error("Dockerfile must not cache-mount /go/pkg/mod; modules belong in the layer the gha cache restores")
	}
}
