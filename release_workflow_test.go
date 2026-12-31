package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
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
	if len(local.EnvironmentVariables) == 0 {
		t.Fatal("local installation must request a refresh token")
	}
	token := local.EnvironmentVariables[0]
	if token.Name != "LAST9_REFRESH_TOKEN" || !token.IsRequired || !token.IsSecret || token.Value != "" || token.Default != "" {
		t.Fatal("refresh token must be a required secret with no supplied value or default")
	}
	var optionalNames []string
	for _, optional := range local.EnvironmentVariables[1:] {
		optionalNames = append(optionalNames, optional.Name)
	}
	wantNames := []string{"LAST9_EVENTS_CURSOR_KEY", "LAST9_EVENTS_WEBHOOK_KEY", "LAST9_CONFIRMATION_KEY"}
	if !reflect.DeepEqual(optionalNames, wantNames) {
		t.Fatalf("optional environment variables: got %v, want %v", optionalNames, wantNames)
	}
	for _, optional := range local.EnvironmentVariables[1:] {
		if optional.IsRequired || !optional.IsSecret || optional.Value != "" || optional.Default != "" {
			t.Fatalf("%s must be an optional secret with no supplied value or default", optional.Name)
		}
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
			wantURL := "https://app.last9.io/api/mcp"
			switch host {
			case "portable":
				readJSON(t, root+"/mcp.json", &config)
				wantTransport = "streamable-http"
				if config.Schema != "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json" {
					t.Fatal("portable MCP configuration must declare its schema")
				}
			case "cursor":
				const cursorRoot = "plugins/cursor"
				readJSON(t, cursorRoot+"/.cursor-plugin/plugin.json", &config)
				if config.Name != portable.Name || config.Version != portable.Version || config.License != portable.License {
					t.Fatal("compatibility manifest identity, version, and license must match the portable plugin")
				}
				var marketplace struct {
					Name    string                   `json:"name"`
					Plugins []pluginMarketplaceEntry `json:"plugins"`
				}
				readJSON(t, ".cursor-plugin/marketplace.json", &marketplace)
				if marketplace.Name != "last9-plugins" || len(marketplace.Plugins) != 1 {
					t.Fatal("marketplace must contain the Last9 plugin")
				}
				entry := marketplace.Plugins[0]
				if err := validatePluginMarketplaceEntry(entry); err != nil {
					t.Fatal(err)
				}
				if entry.Name != portable.Name || filepath.ToSlash(filepath.Clean(entry.Source)) != cursorRoot {
					t.Fatal("cursor marketplace must resolve plugins/cursor")
				}
				readJSON(t, cursorRoot+"/mcp.json", &config)
				wantURL = "https://app.last9.io/api/mcp?ref=cursor-marketplace&toolsets=investigate"
			default:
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
			if len(config.MCPServers) != 1 || server["type"] != wantTransport || server["url"] != wantURL {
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

// workflowValue decodes the workflow at path and returns the value at keys.
func workflowValue(t *testing.T, path string, keys ...string) any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := yaml.Unmarshal(raw, &value); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	for _, key := range keys {
		node, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s: %s is not a mapping", path, key)
		}
		if value, ok = node[key]; !ok {
			t.Fatalf("%s: missing %s", path, strings.Join(keys, "."))
		}
	}
	return value
}

// Reverting any of these gates leaves the workflows valid while closed
// unmerged PRs regain the release suite or PR pushes regain duplicate runs.
func TestWorkflowRunGates(t *testing.T) {
	cases := []struct {
		name string
		path string
		keys []string
		want any
	}{
		{
			name: "release tests run only for merged PRs and release branch pushes",
			path: ".github/workflows/release.yaml",
			keys: []string{"jobs", "test", "if"},
			want: "(github.event_name == 'pull_request' && github.event.pull_request.merged == true) || " +
				"(github.event_name == 'push' && startsWith(github.ref, 'refs/heads/release-'))",
		},
		{
			name: "CI push runs only on branches without a PR run",
			path: ".github/workflows/test.yaml",
			keys: []string{"on", "push", "branches"},
			want: []any{"main", "release-**"},
		},
		{
			name: "CI runs share one group per PR or ref",
			path: ".github/workflows/test.yaml",
			keys: []string{"concurrency", "group"},
			want: "${{ github.workflow }}-${{ github.event.pull_request.number || github.ref }}",
		},
		{
			name: "CI cancels superseded runs except on main and release branches",
			path: ".github/workflows/test.yaml",
			keys: []string{"concurrency", "cancel-in-progress"},
			want: "${{ github.ref != 'refs/heads/main' && !startsWith(github.ref, 'refs/heads/release-') }}",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := workflowValue(t, tc.path, tc.keys...); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("%s: %s = %#v, want %#v", tc.path, strings.Join(tc.keys, "."), got, tc.want)
			}
		})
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
		"push: true",
	)
	// A merged PR runs on pull_request: closed, which gets read-only cache
	// access, so a fatal export would fail the build and skip the manifest.
	if !strings.Contains(job, "cache-to: type=gha,mode=max,scope=mcp-${{ matrix.arch }},ignore-error=true") {
		t.Error("build-docker cache export must set ignore-error=true; a denied cache write must not block the release image")
	}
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

// stepRunScript returns the block `run: |` script of the named step in job,
// with the step's indentation removed.
func stepRunScript(t *testing.T, job, step string) string {
	t.Helper()
	start := strings.Index(job, "- name: "+step+"\n")
	if start < 0 {
		t.Fatalf("job has no %q step", step)
	}
	body := job[start+len("- name: "):]
	if next := strings.Index(body, "- name: "); next >= 0 {
		body = body[:next]
	}
	_, script, ok := strings.Cut(body, "run: |\n")
	if !ok {
		t.Fatalf("step %q has no block run: script", step)
	}
	const indent = "          "
	var lines []string
	for _, line := range strings.Split(script, "\n") {
		if line != "" && !strings.HasPrefix(line, indent) {
			break
		}
		lines = append(lines, strings.TrimPrefix(line, indent))
	}
	return strings.Join(lines, "\n")
}

// tag-and-release pushes the version tag before GoReleaser runs, so a rerun
// after a timeout reaches the tag step with the tag already on the remote.
// It must resume when that tag marks the merge commit and refuse otherwise.
func TestReleaseTagStepResumesOnlyAtMergeCommit(t *testing.T) {
	for _, tool := range []string{"bash", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed: %v", tool, err)
		}
	}
	script := stepRunScript(t, releaseWorkflowJobs(t)["tag-and-release"], "Create tag if version changed")
	if strings.Contains(script, "${{") {
		t.Fatal("tag step must read TAG and MERGE_SHA from env, not interpolate expressions into the script")
	}

	const tag = "v9.9.9"
	cases := []struct {
		name       string
		existingAt string // "", "merge" or "other": where the remote tag points before the step runs
		wantErr    bool
	}{
		{name: "first run creates the tag"},
		{name: "rerun resumes at the merge commit", existingAt: "merge"},
		{name: "rerun refuses a tag on another commit", existingAt: "other", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			git := func(wd string, args ...string) string {
				t.Helper()
				cmd := exec.Command("git", args...)
				cmd.Dir = wd
				cmd.Env = isolatedGitEnv()
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			src := filepath.Join(dir, "src")
			remote := filepath.Join(dir, "remote.git")
			work := filepath.Join(dir, "work")
			git(dir, "init", "-q", "-b", "main", src)
			git(src, "commit", "-q", "--allow-empty", "-m", "other")
			other := git(src, "rev-parse", "HEAD")
			git(src, "commit", "-q", "--allow-empty", "-m", "merge")
			merge := git(src, "rev-parse", "HEAD")
			switch tc.existingAt {
			case "merge":
				git(src, "tag", tag, merge)
			case "other":
				git(src, "tag", tag, other)
			}
			git(dir, "clone", "-q", "--bare", src, remote)
			git(dir, "clone", "-q", remote, work)
			git(work, "checkout", "-q", merge)

			cmd := exec.Command("bash", "-e", "-c", script)
			cmd.Dir = work
			cmd.Env = append(isolatedGitEnv(), "TAG="+tag, "MERGE_SHA="+merge)
			out, err := cmd.CombinedOutput()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("tag step accepted %s on a commit other than the merge commit\n%s", tag, out)
				}
				if got := git(remote, "rev-parse", tag+"^{commit}"); got != other {
					t.Errorf("remote %s moved to %s; the step must not rewrite an existing tag", tag, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("tag step failed: %v\n%s", err, out)
			}
				if got := git(remote, "rev-parse", tag+"^{commit}"); got != merge {
					t.Errorf("remote %s points to %s, want merge commit %s", tag, got, merge)
				}
			})
		}

		badInputs := []struct {
			name     string
			tag      string
			mergeSHA string
		}{
			{name: "prerelease tag", tag: "v9.9.9-rc.1"},
			{name: "injected tag", tag: "v9.9.9;$(touch sentinel)"},
			{name: "invalid merge sha", tag: tag, mergeSHA: "not-a-sha"},
		}
		for _, tc := range badInputs {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				git := func(wd string, args ...string) string {
					t.Helper()
					cmd := exec.Command("git", args...)
					cmd.Dir = wd
					cmd.Env = isolatedGitEnv()
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("git %v: %v\n%s", args, err, out)
					}
					return strings.TrimSpace(string(out))
				}
				src := filepath.Join(dir, "src")
				remote := filepath.Join(dir, "remote.git")
				work := filepath.Join(dir, "work")
				git(dir, "init", "-q", "-b", "main", src)
				git(src, "commit", "-q", "--allow-empty", "-m", "merge")
				merge := git(src, "rev-parse", "HEAD")
				git(dir, "clone", "-q", "--bare", src, remote)
				git(dir, "clone", "-q", remote, work)
				git(work, "checkout", "-q", merge)

				sha := tc.mergeSHA
				if sha == "" {
					sha = merge
				}
				cmd := exec.Command("bash", "-e", "-c", script)
				cmd.Dir = work
				cmd.Env = append(isolatedGitEnv(), "TAG="+tc.tag, "MERGE_SHA="+sha)
				out, err := cmd.CombinedOutput()
				if err == nil {
					t.Fatalf("tag step accepted %s\n%s", tc.name, out)
				}
				if _, statErr := os.Stat(filepath.Join(work, "sentinel")); statErr == nil {
					t.Fatal("command injection created sentinel file")
				}
				if tags := git(remote, "tag"); tags != "" {
					t.Errorf("remote tags = %q, want empty", tags)
				}
			})
		}
	}

// isolatedGitEnv keeps the developer's git config and hooks out of the test.
func isolatedGitEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
}

type parsedWorkflow struct {
	Permissions any `yaml:"permissions"`
	Jobs        map[string]struct {
		Needs       any               `yaml:"needs"`
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			Name string         `yaml:"name"`
			Uses string         `yaml:"uses"`
			Run  string         `yaml:"run"`
			With map[string]any `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func parseWorkflowFile(t *testing.T, path string) parsedWorkflow {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc parsedWorkflow
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return doc
}

func workflowNeedsList(needs any) []string {
	switch v := needs.(type) {
	case string:
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func TestWorkflowRunStepsHaveNoExpressionInterpolation(t *testing.T) {
	files, err := filepath.Glob(".github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no workflow files found")
	}
	for _, path := range files {
		doc := parseWorkflowFile(t, path)
		for jobName, job := range doc.Jobs {
			for i, step := range job.Steps {
				if strings.Contains(step.Run, "${{") {
					t.Errorf("%s job %s step %d (%s) interpolates ${{ in run script; pass via env instead",
						path, jobName, i, step.Name)
				}
			}
		}
	}
}

func TestWorkflowLeastPrivilegeDefaults(t *testing.T) {
	rel := parseWorkflowFile(t, ".github/workflows/release.yaml")
	perms, ok := rel.Permissions.(map[string]any)
	if !ok || len(perms) != 0 {
		t.Errorf(".github/workflows/release.yaml must declare top-level permissions: {}, got %#v", rel.Permissions)
	}
	testDoc := parseWorkflowFile(t, ".github/workflows/test.yaml")
	if !reflect.DeepEqual(testDoc.Permissions, map[string]any{"contents": "read"}) {
		t.Errorf(".github/workflows/test.yaml top-level permissions = %#v, want {contents: read}", testDoc.Permissions)
	}

	files, err := filepath.Glob(".github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		doc := parseWorkflowFile(t, path)
		for jobName, job := range doc.Jobs {
			if job.Permissions["contents"] == "write" {
				continue
			}
			for i, step := range job.Steps {
				if !strings.HasPrefix(step.Uses, "actions/checkout@") {
					continue
				}
				val, hasKey := step.With["persist-credentials"]
				if !hasKey || val != false {
					t.Errorf("%s job %s step %d (%s) must set persist-credentials: false",
						path, jobName, i, step.Name)
				}
			}
		}
	}
}

func TestDockerBuildRequiresTestsToPass(t *testing.T) {
	doc := parseWorkflowFile(t, ".github/workflows/release.yaml")
	buildJob, ok := doc.Jobs["build-docker"]
	if !ok {
		t.Fatal("release workflow missing build-docker job")
	}
	needs := workflowNeedsList(buildJob.Needs)
	hasTest := false
	hasTag := false
	for _, n := range needs {
		if n == "test" {
			hasTest = true
		}
		if n == "tag-and-release" {
			hasTag = true
		}
	}
	if !hasTest || !hasTag {
		t.Errorf("build-docker needs = %v, want both test and tag-and-release", needs)
	}
	if !strings.Contains(buildJob.If, "needs.test.result == 'success'") {
		t.Errorf("build-docker if must require needs.test.result == 'success', got %q", buildJob.If)
	}
	for _, name := range []string{"build-docker", "docker-manifest"} {
		job := doc.Jobs[name]
		want := "needs.tag-and-release.result == 'success' && needs.tag-and-release.outputs.version_changed == 'true'"
		if !strings.Contains(job.If, want) {
			t.Errorf("%s if must contain %q, got %q", name, want, job.If)
		}
	}
}

func TestReleaseWorkflowScriptsRejectInjection(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed: %v", tool, err)
		}
	}

	jobs := releaseWorkflowJobs(t)
	resolveTagsScript := stepRunScript(t, jobs["docker-manifest"], "Resolve final tags")
	createManifestScript := stepRunScript(t, jobs["docker-manifest"], "Create and push multi-arch manifests")
	verifyManifestScript := stepRunScript(t, jobs["docker-manifest"], "Verify manifest list")
	resolveMetaScript := stepRunScript(t, jobs["build-docker"], "Resolve version + build metadata")
	checkVersionScript := stepRunScript(t, jobs["tag-and-release"], "Check if version changed in package.json")
	npmGetVersionScript := stepRunScript(t, jobs["publish-npm"], "Get version from package.json")
	npmCheckScript := stepRunScript(t, jobs["publish-npm"], "Check if version already published")
	homebrewScript := stepRunScript(t, jobs["dispatch-homebrew-tap"], "Trigger homebrew-tap update workflow")

	const validSHA = "0123456789abcdef0123456789abcdef01234567"

	writePkg := func(t *testing.T, dir, version string) {
		t.Helper()
		raw, err := json.Marshal(map[string]string{"version": version})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "package.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

	setupDockerStub := func(t *testing.T, dir string) (string, string) {
		t.Helper()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0700); err != nil {
			t.Fatal(err)
		}
		dockerLog := filepath.Join(dir, "docker.log")
		stub := "#!/usr/bin/env bash\nprintf '%s\\n' \"$*\" >> \"$DOCKER_LOG\"\n"
		if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(stub), 0700); err != nil {
			t.Fatal(err)
		}
		return binDir, dockerLog
	}

	runBash := func(t *testing.T, dir, script, extraPath string, extraEnv ...string) (string, string, error) {
		t.Helper()
		outFile := filepath.Join(dir, "github_output")
		if err := os.WriteFile(outFile, nil, 0600); err != nil {
			t.Fatal(err)
		}
		pathEnv := os.Getenv("PATH")
		if extraPath != "" {
			pathEnv = extraPath + string(os.PathListSeparator) + pathEnv
		}
		cmd := exec.Command("bash", "-c", script)
		cmd.Dir = dir
		cmd.Env = append([]string{
			"PATH=" + pathEnv,
			"HOME=" + dir,
			"GITHUB_OUTPUT=" + outFile,
		}, extraEnv...)
		out, err := cmd.CombinedOutput()
		ghOut, _ := os.ReadFile(outFile)
		return string(out), string(ghOut), err
	}

	t.Run("resolve final tags accepts valid release and branch", func(t *testing.T) {
		dir := t.TempDir()
		writePkg(t, dir, "0.28.0")
		out, ghOut, err := runBash(t, dir, resolveTagsScript, "",
			"GITHUB_SHA="+validSHA, "VERSION_CHANGED=true", "NEW_VERSION=0.28.0")
		if err != nil {
			t.Fatalf("valid release failed: %v\n%s", err, out)
		}
		if !strings.Contains(ghOut, "final_tags=v0.28.0 latest\n") {
			t.Errorf("unexpected release output:\n%s", ghOut)
		}

		dir2 := t.TempDir()
		writePkg(t, dir2, "0.28.0")
		out, ghOut, err = runBash(t, dir2, resolveTagsScript, "",
			"GITHUB_SHA="+validSHA, "GITHUB_REF=refs/heads/release-alpha", "VERSION_CHANGED=false")
		if err != nil {
			t.Fatalf("valid branch failed: %v\n%s", err, out)
		}
		if !strings.Contains(ghOut, "final_tags=release-alpha release-alpha-v0.28.0\n") {
			t.Errorf("unexpected branch output:\n%s", ghOut)
		}
	})

	t.Run("resolve final tags rejects crafted branch or version", func(t *testing.T) {
		cases := []struct {
			name    string
			ref     string
			version string
		}{
			{"semicolon in branch", "refs/heads/release-x;$(touch sentinel)", "0.28.0"},
			{"single quote in branch", "refs/heads/release-x'$(touch sentinel)'", "0.28.0"},
			{"slash in branch", "refs/heads/release-x/y", "0.28.0"},
			{"leading dash in branch", "refs/heads/-release", "0.28.0"},
			{"leading dot in branch", "refs/heads/.release", "0.28.0"},
			{"oversized tag", "refs/heads/release-" + strings.Repeat("a", 125), "0.28.0"},
			{"semicolon in version", "refs/heads/release-alpha", "0.28.0;$(touch sentinel)"},
			{"multiline version", "refs/heads/release-alpha", "0.28.0\nfinal_tags=x"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writePkg(t, dir, tc.version)
				out, _, err := runBash(t, dir, resolveTagsScript, "",
					"GITHUB_SHA="+validSHA, "GITHUB_REF="+tc.ref, "VERSION_CHANGED=false")
				if err == nil {
					t.Fatalf("expected failure for %s, succeeded:\n%s", tc.name, out)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "sentinel")); statErr == nil {
					t.Fatal("command injection created sentinel file")
				}
			})
		}

		for _, ver := range []string{"0.28.0-rc.1", "0.28.0;$(touch sentinel)"} {
			t.Run("release NEW_VERSION="+ver, func(t *testing.T) {
				dir := t.TempDir()
				writePkg(t, dir, "0.28.0")
				out, _, err := runBash(t, dir, resolveTagsScript, "",
					"GITHUB_SHA="+validSHA, "VERSION_CHANGED=true", "NEW_VERSION="+ver)
				if err == nil {
					t.Fatalf("expected failure for NEW_VERSION %q, succeeded:\n%s", ver, out)
				}
				if _, statErr := os.Stat(filepath.Join(dir, "sentinel")); statErr == nil {
					t.Fatal("command injection created sentinel file")
				}
			})
		}
	})

	t.Run("manifest steps accept valid tags and reject injection", func(t *testing.T) {
		dir := t.TempDir()
		binDir, dockerLog := setupDockerStub(t, dir)
		out, _, err := runBash(t, dir, createManifestScript, binDir,
			"REPO=example.invalid/mcp-server", "SHA_SHORT=0123456", "FINAL_TAGS=release-alpha release-alpha-v0.28.0",
			"DOCKER_LOG="+dockerLog)
		if err != nil {
			t.Fatalf("create manifest failed: %v\n%s", err, out)
		}
		out, _, err = runBash(t, dir, verifyManifestScript, binDir,
			"REPO=example.invalid/mcp-server", "FINAL_TAGS=release-alpha release-alpha-v0.28.0",
			"DOCKER_LOG="+dockerLog)
		if err != nil {
			t.Fatalf("verify manifest failed: %v\n%s", err, out)
		}
		logged, err := os.ReadFile(dockerLog)
		if err != nil {
			t.Fatal(err)
		}
		wantLines := []string{
			"buildx imagetools create -t example.invalid/mcp-server:release-alpha example.invalid/mcp-server:sha-0123456-amd64 example.invalid/mcp-server:sha-0123456-arm64",
			"buildx imagetools create -t example.invalid/mcp-server:release-alpha-v0.28.0 example.invalid/mcp-server:sha-0123456-amd64 example.invalid/mcp-server:sha-0123456-arm64",
			"buildx imagetools inspect example.invalid/mcp-server:release-alpha",
		}
		for _, want := range wantLines {
			if !strings.Contains(string(logged), want) {
				t.Errorf("docker log missing %q:\n%s", want, logged)
			}
		}

		badTags := []struct {
			name       string
			tags       string
			createOnly bool
		}{
			{name: "semicolon", tags: "release-x;$(touch sentinel)"},
			{name: "single quote", tags: "release-x'$(touch sentinel)'"},
			{name: "multiline", tags: "release-alpha\n$(touch sentinel)"},
			{name: "leading dash", tags: "-bad"},
			{name: "valid first then bad second", tags: "release-alpha -bad", createOnly: true},
			{name: "empty", tags: ""},
		}
		for _, tc := range badTags {
			for stepName, script := range map[string]string{
				"create": createManifestScript,
				"verify": verifyManifestScript,
			} {
				if tc.createOnly && stepName != "create" {
					continue
				}
				t.Run(stepName+"/"+tc.name, func(t *testing.T) {
					badDir := t.TempDir()
					badBin, badLog := setupDockerStub(t, badDir)
					out, _, err := runBash(t, badDir, script, badBin,
						"REPO=example.invalid/mcp-server", "SHA_SHORT=0123456", "FINAL_TAGS="+tc.tags,
						"DOCKER_LOG="+badLog)
					if err == nil {
						t.Fatalf("expected failure for %s, succeeded:\n%s", tc.name, out)
					}
					if _, statErr := os.Stat(filepath.Join(badDir, "sentinel")); statErr == nil {
						t.Fatal("command injection created sentinel file")
					}
					if _, statErr := os.Stat(badLog); statErr == nil {
						t.Fatal("docker should not be invoked for invalid FINAL_TAGS")
					}
				})
			}
		}
	})

	t.Run("build-docker metadata validates version", func(t *testing.T) {
		dir := t.TempDir()
		writePkg(t, dir, "0.28.0")
		out, ghOut, err := runBash(t, dir, resolveMetaScript, "",
			"GITHUB_SHA="+validSHA, "VERSION_CHANGED=false")
		if err != nil {
			t.Fatalf("valid branch version failed: %v\n%s", err, out)
		}
		if !strings.Contains(ghOut, "version=0.28.0\n") || !strings.Contains(ghOut, "sha_short=0123456\n") {
			t.Errorf("unexpected metadata output:\n%s", ghOut)
		}

		dirRel := t.TempDir()
		writePkg(t, dirRel, "0.28.0")
		out, ghOut, err = runBash(t, dirRel, resolveMetaScript, "",
			"GITHUB_SHA="+validSHA, "VERSION_CHANGED=true", "NEW_VERSION=0.28.0")
		if err != nil {
			t.Fatalf("valid release version failed: %v\n%s", err, out)
		}
		if !strings.Contains(ghOut, "version=0.28.0\n") {
			t.Errorf("unexpected release metadata output:\n%s", ghOut)
		}

		for _, ver := range []string{"0.28.0-rc.1", "0.28.0;$(touch sentinel)", "0.28.0\nfoo=bar"} {
			d := t.TempDir()
			writePkg(t, d, ver)
			out, _, err := runBash(t, d, resolveMetaScript, "",
				"GITHUB_SHA="+validSHA, "VERSION_CHANGED=false")
			if err == nil {
				t.Fatalf("expected failure for branch version %q, succeeded:\n%s", ver, out)
			}
			if _, statErr := os.Stat(filepath.Join(d, "sentinel")); statErr == nil {
				t.Fatal("command injection created sentinel file")
			}

			dRel := t.TempDir()
			writePkg(t, dRel, "0.28.0")
			out, _, err = runBash(t, dRel, resolveMetaScript, "",
				"GITHUB_SHA="+validSHA, "VERSION_CHANGED=true", "NEW_VERSION="+ver)
			if err == nil {
				t.Fatalf("expected failure for NEW_VERSION %q, succeeded:\n%s", ver, out)
			}
			if _, statErr := os.Stat(filepath.Join(dRel, "sentinel")); statErr == nil {
				t.Fatal("command injection created sentinel file")
			}
		}
	})

	t.Run("tag-and-release version check validates sha and semver", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skipf("git not installed: %v", err)
		}
		dir := t.TempDir()
		git := func(args ...string) string {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = isolatedGitEnv()
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		git("init", "-q", "-b", "main")
		writePkg(t, dir, "0.27.0")
		git("add", "package.json")
		git("commit", "-q", "-m", "prev")
		prev := git("rev-parse", "HEAD")
		writePkg(t, dir, "0.28.0")
		git("add", "package.json")
		git("commit", "-q", "-m", "next")

		out, ghOut, err := runBash(t, dir, checkVersionScript, "", "PREV_COMMIT="+prev)
		if err != nil {
			t.Fatalf("valid version check failed: %v\n%s", err, out)
		}
		for _, want := range []string{"old_version=0.27.0\n", "new_version=0.28.0\n", "changed=true\n"} {
			if !strings.Contains(ghOut, want) {
				t.Errorf("version check output missing %q:\n%s", want, ghOut)
			}
		}

		if out, _, err := runBash(t, dir, checkVersionScript, "", "PREV_COMMIT=not-a-sha"); err == nil {
			t.Fatalf("expected failure for invalid PREV_COMMIT, succeeded:\n%s", out)
		}
		for _, badVer := range []string{"0.28.0-rc.1", "0.28.0;$(touch sentinel)"} {
			writePkg(t, dir, badVer)
			if out, _, err := runBash(t, dir, checkVersionScript, "", "PREV_COMMIT="+prev); err == nil {
				t.Fatalf("expected failure for version %q, succeeded:\n%s", badVer, out)
			}
			if _, statErr := os.Stat(filepath.Join(dir, "sentinel")); statErr == nil {
				t.Fatal("command injection created sentinel file")
			}
		}
	})

	t.Run("publish-npm validates version and checks exact match", func(t *testing.T) {
		dir := t.TempDir()
		writePkg(t, dir, "0.28.0")
		out, ghOut, err := runBash(t, dir, npmGetVersionScript, "")
		if err != nil {
			t.Fatalf("valid npm get version failed: %v\n%s", err, out)
		}
		if !strings.Contains(ghOut, "version=0.28.0\n") {
			t.Errorf("unexpected npm version output:\n%s", ghOut)
		}
		for _, badVer := range []string{"0.28.0-rc.1", "0.28.0;$(touch sentinel)"} {
			d := t.TempDir()
			writePkg(t, d, badVer)
			if out, _, err := runBash(t, d, npmGetVersionScript, ""); err == nil {
				t.Fatalf("expected failure for npm version %q, succeeded:\n%s", badVer, out)
			}
			if _, statErr := os.Stat(filepath.Join(d, "sentinel")); statErr == nil {
				t.Fatal("command injection created sentinel file")
			}
		}

		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0700); err != nil {
			t.Fatal(err)
		}
		npmStub := "#!/usr/bin/env bash\nif [ -z \"${NPM_STUB_OUT:-}\" ]; then exit 1; fi\nprintf '%s\\n' \"$NPM_STUB_OUT\"\n"
		if err := os.WriteFile(filepath.Join(binDir, "npm"), []byte(npmStub), 0700); err != nil {
			t.Fatal(err)
		}
		cases := []struct {
			stubOut string
			want    string
		}{
			{"0.28.0", "exists=true\n"},
			{"0.28.0-rc.1", "exists=false\n"},
			{"", "exists=false\n"},
		}
		for _, tc := range cases {
			out, ghOut, err := runBash(t, dir, npmCheckScript, binDir,
				"VERSION=0.28.0", "NPM_STUB_OUT="+tc.stubOut)
			if err != nil {
				t.Fatalf("npm check failed for %q: %v\n%s", tc.stubOut, err, out)
			}
			if !strings.Contains(ghOut, tc.want) {
				t.Errorf("npm check for %q = %q, want %q", tc.stubOut, ghOut, tc.want)
			}
		}
	})

	t.Run("dispatch-homebrew-tap builds safe JSON payload", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		if err := os.MkdirAll(binDir, 0700); err != nil {
			t.Fatal(err)
		}
		curlLog := filepath.Join(dir, "curl.log")
		curlStub := "#!/usr/bin/env bash\nprintf '%s\\n' \"$@\" > \"$CURL_LOG\"\n"
		if err := os.WriteFile(filepath.Join(binDir, "curl"), []byte(curlStub), 0700); err != nil {
			t.Fatal(err)
		}
		out, _, err := runBash(t, dir, homebrewScript, binDir,
			"VERSION=0.28.0", "HOMEBREW_TAP_TOKEN=test-token", "CURL_LOG="+curlLog)
		if err != nil {
			t.Fatalf("homebrew dispatch failed: %v\n%s", err, out)
		}
		logged, err := os.ReadFile(curlLog)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(logged), "\n"), "\n")
		wantAuth := false
		wantPayload := false
		for i := 0; i+1 < len(lines); i++ {
			if lines[i] == "-H" && lines[i+1] == "Authorization: Bearer test-token" {
				wantAuth = true
			}
			if lines[i] == "-d" && lines[i+1] == `{"event_type":"update-last9-mcp","client_payload":{"tag":"v0.28.0"}}` {
				wantPayload = true
			}
		}
		if !wantAuth || !wantPayload {
			t.Errorf("unexpected curl args (wantAuth=%v wantPayload=%v):\n%s", wantAuth, wantPayload, logged)
		}
	})
}
