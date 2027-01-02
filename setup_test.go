package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildSetupURL(t *testing.T) {
	cases := []struct {
		name         string
		opts         setupOptions
		wantPath     string
		wantRef      string
		wantToolsets string
	}{
		{
			name:         "default universal investigate",
			opts:         setupOptions{toolsets: "investigate"},
			wantPath:     "/api/mcp",
			wantRef:      "cli-setup",
			wantToolsets: "investigate",
		},
		{
			name:     "org scoped all toolsets",
			opts:     setupOptions{orgSlug: "acme corp", toolsets: "all"},
			wantPath: "/api/v4/organizations/acme%20corp/mcp",
			wantRef:  "cli-setup",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildSetupURL(tc.opts)
			parsed, err := url.Parse(raw)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", raw, err)
			}
			if parsed.EscapedPath() != tc.wantPath {
				t.Fatalf("path = %q, want %q", parsed.EscapedPath(), tc.wantPath)
			}
			q := parsed.Query()
			if q.Get("ref") != tc.wantRef {
				t.Fatalf("ref = %q, want %q", q.Get("ref"), tc.wantRef)
			}
			if q.Get("toolsets") != tc.wantToolsets {
				t.Fatalf("toolsets = %q, want %q", q.Get("toolsets"), tc.wantToolsets)
			}
			for key := range q {
				if key != "ref" && key != "toolsets" {
					t.Fatalf("query param %q is not forwarded by the hosted proxy", key)
				}
			}
		})
	}
}

func TestParseSetupOptionsRejectsUnservableFlags(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"unknown toolset", []string{"--toolsets", "investigate,logz"}, `unknown toolset "logz"`},
		// The hosted proxy forwards only ref and toolsets, so a readonly query param would be dropped.
		{"read-only", []string{"--read-only"}, "flag provided but not defined: -read-only"},
		// flag.Parse stops at the first positional, so the trailing --dry-run would be ignored.
		{"positional before flags", []string{"cursor", "--dry-run"}, `unexpected argument "cursor"`},
		{"positional after flags", []string{"--dry-run", "cursor"}, `unexpected argument "cursor"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseSetupOptions(tc.args, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("parseSetupOptions(%q) error = %v, want containing %q", tc.args, err, tc.wantErr)
			}
		})
	}

	opts, err := parseSetupOptions([]string{"--toolsets", "logs,traces"}, io.Discard)
	if err != nil || opts.toolsets != "logs,traces" {
		t.Fatalf("parseSetupOptions(valid toolsets) = %+v, %v", opts, err)
	}
	opts, err = parseSetupOptions([]string{"--toolsets", "logs,all"}, io.Discard)
	if err != nil || opts.toolsets != "" {
		t.Fatalf("parseSetupOptions(all) = %+v, %v; want empty toolsets for the full catalog", opts, err)
	}
}

// `all` overrides the other names in a spec, which is easy to miss in `logs,all`.
func TestParseSetupOptionsNotesWhenAllWidensToolsets(t *testing.T) {
	cases := []struct {
		spec     string
		wantNote bool
	}{
		{"logs,all", true},
		{"ALL, traces", true},
		{"all", false},
		{"logs,traces", false},
	}
	for _, tc := range cases {
		var stderr bytes.Buffer
		if _, err := parseSetupOptions([]string{"--toolsets", tc.spec}, &stderr); err != nil {
			t.Fatalf("parseSetupOptions(%q): %v", tc.spec, err)
		}
		if got := strings.Contains(stderr.String(), "full tool catalog"); got != tc.wantNote {
			t.Fatalf("--toolsets %q: stderr = %q, want note = %v", tc.spec, stderr.String(), tc.wantNote)
		}
	}
}

func TestRunSetupHelpSucceeds(t *testing.T) {
	for _, arg := range []string{"--help", "-h"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if err := runSetup([]string{arg}, &stdout, &stderr); err != nil {
				t.Fatalf("runSetup(%q) error = %v, want nil", arg, err)
			}
			if !strings.Contains(stderr.String(), "-clients") {
				t.Fatalf("runSetup(%q) stderr = %q, want usage", arg, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("runSetup(%q) stdout = %q, want nothing configured", arg, stdout.String())
			}
		})
	}
}

func TestUpsertJSONMCPServerPreservesExistingEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".cursor", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	existing := `{"mcpServers":{"other":{"url":"https://other.example/mcp"}},"extra":true}`
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	err := upsertJSONMCPServer(path, map[string]any{"type": "http", "url": "https://app.last9.io/api/mcp?ref=cli-setup"})
	if err != nil {
		t.Fatalf("upsertJSONMCPServer: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["extra"] != true {
		t.Fatalf("expected extra=true preserved, got %#v", got["extra"])
	}
	servers := got["mcpServers"].(map[string]any)
	if _, ok := servers["other"]; !ok {
		t.Fatalf("expected existing server 'other' preserved")
	}
	last9 := servers["last9"].(map[string]any)
	if last9["url"] != "https://app.last9.io/api/mcp?ref=cli-setup" {
		t.Fatalf("unexpected last9 entry: %#v", last9)
	}
}

func TestUpsertJSONMCPServerReplacesNullConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	if err := os.WriteFile(path, []byte("null\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := upsertJSONMCPServer(path, map[string]any{"url": "https://app.last9.io/api/mcp"}); err != nil {
		t.Fatalf("upsertJSONMCPServer: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.MCPServers["last9"]["url"] != "https://app.last9.io/api/mcp" {
		t.Fatalf("unexpected config: %s", raw)
	}
}

func TestDetectClients(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codeium", "windsurf"), 0o755); err != nil {
		t.Fatal(err)
	}
	// ~/.copilot belongs to the Copilot CLI, not VS Code.
	if err := os.MkdirAll(filepath.Join(home, ".copilot"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := setupEnv{
		homeDir: home,
		stat:    os.Stat,
		lookPath: func(bin string) (string, error) {
			if bin == "claude" || bin == "codex" {
				return "/usr/local/bin/" + bin, nil
			}
			return "", errors.New("not found")
		},
	}

	got := strings.Join(detectClients(env), ",")
	want := "claude-code,cursor,codex,windsurf"
	if got != want {
		t.Fatalf("detectClients = %q, want %q", got, want)
	}
}

func TestExecuteSetupDryRunAndUnknownClient(t *testing.T) {
	home := t.TempDir()
	var stdout, stderr bytes.Buffer
	var ran []string
	env := setupEnv{
		homeDir:  home,
		stat:     os.Stat,
		lookPath: func(string) (string, error) { return "", errors.New("not found") },
		runCmd: func(name string, args ...string) error {
			ran = append(ran, name)
			return nil
		},
		stdout: &stdout,
		stderr: &stderr,
	}

	opts := setupOptions{
		clientsRaw: "cursor,claude-code",
		toolsets:   "investigate",
		skills:     true,
		dryRun:     true,
	}
	if err := executeSetup(opts, env); err != nil {
		t.Fatalf("executeSetup dry-run: %v", err)
	}
	if len(ran) != 0 {
		t.Fatalf("dry-run executed commands: %v", ran)
	}
	if _, err := os.Stat(filepath.Join(home, ".cursor", "mcp.json")); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote cursor config")
	}
	if !strings.Contains(stdout.String(), "toolsets=investigate") {
		t.Fatalf("expected toolsets=investigate in output, got:\n%s", stdout.String())
	}

	if err := executeSetup(setupOptions{clientsRaw: "unknown"}, env); err == nil {
		t.Fatal("expected error for unknown client")
	}
}

func TestExecuteSetupConfiguresRemainingClientsAfterFailure(t *testing.T) {
	home := t.TempDir()
	env := setupEnv{
		homeDir: home,
		runCmd: func(name string, args ...string) error {
			return errors.New("exit status 1")
		},
		stdout: &bytes.Buffer{},
	}

	err := executeSetup(setupOptions{clientsRaw: "claude-code,cursor"}, env)
	if err == nil || !strings.Contains(err.Error(), "claude-code") {
		t.Fatalf("executeSetup error = %v, want one naming claude-code", err)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".cursor", "mcp.json")); statErr != nil {
		t.Fatalf("cursor not configured after claude-code failed: %v", statErr)
	}
}

func TestConfigureSetupClientCommands(t *testing.T) {
	const serverURL = "https://app.last9.io/api/v4/organizations/acme/mcp?ref=cli-setup&toolsets=investigate"
	cases := []struct {
		client string
		want   []string
	}{
		{"claude-code", []string{"claude", "mcp", "add", "--scope", "user", "--transport", "http", "last9", serverURL}},
		{"codex", []string{"codex", "mcp", "add", "last9", "--url", serverURL}},
		{"gemini", []string{"gemini", "mcp", "add", "--scope", "user", "--transport", "http", "last9", serverURL}},
		{"vscode", []string{"code", "--add-mcp", `{"name":"last9","type":"http","url":"` + serverURL + `"}`}},
	}
	for _, tc := range cases {
		t.Run(tc.client, func(t *testing.T) {
			home := t.TempDir()
			var ran []string
			env := setupEnv{
				homeDir: home,
				runCmd: func(name string, args ...string) error {
					ran = append([]string{name}, args...)
					return nil
				},
				stdout: &bytes.Buffer{},
			}
			if err := configureSetupClient(tc.client, serverURL, false, env); err != nil {
				t.Fatalf("configureSetupClient(%q): %v", tc.client, err)
			}
			if !slices.Equal(ran, tc.want) {
				t.Fatalf("ran %q, want %q", ran, tc.want)
			}
			if entries, _ := os.ReadDir(home); len(entries) != 0 {
				t.Fatalf("CLI-configured client wrote files under home: %v", entries)
			}
		})
	}
}

// Interactive installers such as `npx skills add` prompt the user, so child
// processes must read setup's own stdin rather than an immediate EOF.
func TestDefaultSetupEnvForwardsStdin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	input, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := input.WriteString("yes\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	origStdin := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = origStdin })

	var stdout, stderr bytes.Buffer
	env, err := defaultSetupEnv(&stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := runCommandOrDryRun(env, false, "sh", "-c", `read answer && [ "$answer" = yes ]`); err != nil {
		t.Fatalf("child did not read forwarded stdin: %v (stderr: %s)", err, stderr.String())
	}
}

func TestExecuteSetupRunsSkillsWhenNoClientsDetected(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		var ran [][]string
		var stdout, stderr bytes.Buffer
		env := setupEnv{
			homeDir:  t.TempDir(),
			stat:     os.Stat,
			lookPath: func(string) (string, error) { return "", errors.New("not found") },
			runCmd: func(name string, args ...string) error {
				ran = append(ran, append([]string{name}, args...))
				return nil
			},
			stdout: &stdout,
			stderr: &stderr,
		}
		if err := executeSetup(setupOptions{skills: true, dryRun: dryRun}, env); err != nil {
			t.Fatalf("dryRun=%v: executeSetup: %v", dryRun, err)
		}
		if dryRun {
			if len(ran) != 0 {
				t.Fatalf("dryRun=true executed commands: %v", ran)
			}
			continue
		}
		want := []string{"npx", "-y", "skills", "add", "last9/last9-mcp-server"}
		if len(ran) != 1 || !slices.Equal(ran[0], want) {
			t.Fatalf("ran = %v, want [%v]", ran, want)
		}
	}
}

// The printed command is what users copy into a shell, so it must survive word
// splitting and `&`/`"` in the URL and VS Code's JSON argument.
func TestRunCommandOrDryRunPrintsShellSafeCommand(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}
	const serverURL = "https://app.last9.io/api/mcp?ref=cli-setup&toolsets=logs%2Ctraces"
	for _, client := range []string{"claude-code", "vscode"} {
		t.Run(client, func(t *testing.T) {
			var stdout bytes.Buffer
			var ran []string
			env := setupEnv{
				runCmd: func(name string, args ...string) error {
					ran = append([]string{name}, args...)
					return nil
				},
				stdout: &stdout,
			}
			if err := configureSetupClient(client, serverURL, true, env); err != nil {
				t.Fatalf("%s: configureSetupClient dry-run: %v", client, err)
			}
			dryLine := stdout.String()
			stdout.Reset()
			if err := configureSetupClient(client, serverURL, false, env); err != nil {
				t.Fatalf("%s: configureSetupClient: %v", client, err)
			}
			for prefix, line := range map[string]string{"[dry-run] ": dryLine, "Running: ": stdout.String()} {
				printed, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), prefix)
				if !ok {
					t.Fatalf("%s: output %q lacks prefix %q", client, line, prefix)
				}
				out, err := exec.Command("sh", "-c", `printf '%s\n' `+printed).Output()
				if err != nil {
					t.Fatalf("%s: sh could not run printed command %q: %v", client, printed, err)
				}
				if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, ran) {
					t.Fatalf("%s: shell splits printed %q into %q, want %q", client, printed, got, ran)
				}
			}
		})
	}
}

// A dry run only prints the plan; follow-up advice belongs to a real run.
func TestExecuteSetupFollowUpHintsOnlyAfterRealRun(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		var stdout bytes.Buffer
		env := setupEnv{homeDir: t.TempDir(), stdout: &stdout}
		if err := executeSetup(setupOptions{clientsRaw: "cursor", dryRun: dryRun}, env); err != nil {
			t.Fatalf("dryRun=%v: executeSetup: %v", dryRun, err)
		}
		for _, hint := range []string{"Optional: install Last9 Agent Skills", "Next: complete OAuth sign-in"} {
			if got := strings.Contains(stdout.String(), hint); got == dryRun {
				t.Fatalf("dryRun=%v: output contains %q = %v:\n%s", dryRun, hint, got, stdout.String())
			}
		}
	}
}
