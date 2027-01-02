package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"last9-mcp/internal/toolsets"
)

const (
	defaultUniversalMCPURL = "https://app.last9.io/api/mcp"
	last9SetupRef          = "cli-setup"
)

var validSetupClients = []string{
	"claude-code",
	"cursor",
	"vscode",
	"codex",
	"windsurf",
	"gemini",
}

type setupOptions struct {
	clientsRaw string
	orgSlug    string
	toolsets   string
	skills     bool
	dryRun     bool
}

type setupEnv struct {
	homeDir  string
	lookPath func(string) (string, error)
	stat     func(string) (os.FileInfo, error)
	runCmd   func(name string, args ...string) error
	stdout   io.Writer
	stderr   io.Writer
}

func defaultSetupEnv(stdout, stderr io.Writer) (setupEnv, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return setupEnv{}, fmt.Errorf("resolve home directory: %w", err)
	}
	return setupEnv{
		homeDir:  home,
		lookPath: exec.LookPath,
		stat:     os.Stat,
		runCmd: func(name string, args ...string) error {
			cmd := exec.Command(name, args...)
			cmd.Stdin = os.Stdin
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			return cmd.Run()
		},
		stdout: stdout,
		stderr: stderr,
	}, nil
}

func runSetup(args []string, stdout, stderr io.Writer) error {
	opts, err := parseSetupOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		// The flag set has already printed usage; asking for help is not a failure.
		return nil
	}
	if err != nil {
		return err
	}
	env, err := defaultSetupEnv(stdout, stderr)
	if err != nil {
		return err
	}
	return executeSetup(opts, env)
}

func parseSetupOptions(args []string, stderr io.Writer) (setupOptions, error) {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)

	var opts setupOptions
	fs.StringVar(&opts.clientsRaw, "clients", "", "Comma-separated clients: claude-code,cursor,vscode,codex,windsurf,gemini,all")
	fs.StringVar(&opts.orgSlug, "org", "", "Optional Last9 organization slug (omit for universal OAuth URL)")
	fs.StringVar(&opts.toolsets, "toolsets", "investigate", "Toolset preset to configure (or 'all' for full catalog)")
	fs.BoolVar(&opts.skills, "skills", false, "Also install Last9 Agent Skills via npx")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "Print planned changes without writing files or running commands")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	if fs.NArg() > 0 {
		return opts, fmt.Errorf("unexpected argument %q: setup takes only flags (use --clients to choose clients)", fs.Arg(0))
	}
	set, err := toolsets.Parse(opts.toolsets)
	if err != nil {
		return opts, err
	}
	if set == nil {
		if specNamesOtherThanAll(opts.toolsets) {
			fmt.Fprintf(stderr, "note: --toolsets %q contains \"all\", so clients get the full tool catalog\n", opts.toolsets)
		}
		opts.toolsets = ""
	}
	return opts, nil
}

func specNamesOtherThanAll(spec string) bool {
	for _, name := range strings.Split(spec, ",") {
		if name = strings.TrimSpace(name); name != "" && !strings.EqualFold(name, "all") {
			return true
		}
	}
	return false
}

func executeSetup(opts setupOptions, env setupEnv) error {
	clients, err := resolveSetupClients(opts.clientsRaw, env)
	if err != nil {
		return err
	}
	if len(clients) == 0 {
		fmt.Fprintln(env.stdout, "No supported AI clients detected. Pass --clients (e.g. --clients claude-code,cursor).")
		if opts.skills {
			return installSkills(env, opts.dryRun)
		}
		return nil
	}

	serverURL := buildSetupURL(opts)
	fmt.Fprintf(env.stdout, "Target MCP URL: %s\n", serverURL)

	var errs []error
	for _, client := range clients {
		if err := configureSetupClient(client, serverURL, opts.dryRun, env); err != nil {
			errs = append(errs, fmt.Errorf("configure %s: %w", client, err))
		}
	}

	if opts.skills {
		if err := installSkills(env, opts.dryRun); err != nil {
			errs = append(errs, err)
		}
	}
	if opts.dryRun {
		return errors.Join(errs...)
	}

	if !opts.skills {
		fmt.Fprintln(env.stdout, "\nOptional: install Last9 Agent Skills with:")
		fmt.Fprintln(env.stdout, "  npx skills add last9/last9-mcp-server")
	}
	fmt.Fprintln(env.stdout, "\nNext: complete OAuth sign-in in your client (for Claude Code, run /mcp and select last9).")
	return errors.Join(errs...)
}

func installSkills(env setupEnv, dryRun bool) error {
	if err := runCommandOrDryRun(env, dryRun, "npx", "-y", "skills", "add", "last9/last9-mcp-server"); err != nil {
		return fmt.Errorf("install agent skills: %w", err)
	}
	return nil
}

func buildSetupURL(opts setupOptions) string {
	base := defaultUniversalMCPURL
	if slug := strings.TrimSpace(opts.orgSlug); slug != "" {
		base = fmt.Sprintf("https://app.last9.io/api/v4/organizations/%s/mcp", url.PathEscape(slug))
	}
	parsed, _ := url.Parse(base)
	query := parsed.Query()
	query.Set("ref", last9SetupRef)
	if ts := strings.TrimSpace(opts.toolsets); ts != "" && !strings.EqualFold(ts, "all") {
		query.Set("toolsets", ts)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func resolveSetupClients(raw string, env setupEnv) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return detectClients(env), nil
	}
	if strings.EqualFold(raw, "all") {
		return slices.Clone(validSetupClients), nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" {
			continue
		}
		if !slices.Contains(validSetupClients, name) {
			return nil, fmt.Errorf("unknown client %q (valid: %s, all)", name, strings.Join(validSetupClients, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func detectClients(env setupEnv) []string {
	var detected []string
	if _, err := env.lookPath("claude"); err == nil {
		detected = append(detected, "claude-code")
	}
	if dirExists(env.stat, filepath.Join(env.homeDir, ".cursor")) {
		detected = append(detected, "cursor")
	}
	if _, err := env.lookPath("code"); err == nil {
		detected = append(detected, "vscode")
	}
	if _, err := env.lookPath("codex"); err == nil {
		detected = append(detected, "codex")
	}
	if dirExists(env.stat, filepath.Join(env.homeDir, ".codeium", "windsurf")) {
		detected = append(detected, "windsurf")
	}
	if _, err := env.lookPath("gemini"); err == nil {
		detected = append(detected, "gemini")
	}
	return detected
}

func dirExists(stat func(string) (os.FileInfo, error), path string) bool {
	info, err := stat(path)
	return err == nil && info.IsDir()
}

func configureSetupClient(client, serverURL string, dryRun bool, env setupEnv) error {
	switch client {
	case "claude-code":
		return runCommandOrDryRun(env, dryRun, "claude", "mcp", "add", "--scope", "user", "--transport", "http", "last9", serverURL)
	case "codex":
		return runCommandOrDryRun(env, dryRun, "codex", "mcp", "add", "last9", "--url", serverURL)
	case "gemini":
		return runCommandOrDryRun(env, dryRun, "gemini", "mcp", "add", "--scope", "user", "--transport", "http", "last9", serverURL)
	case "vscode":
		// VS Code's user mcp.json lives under a per-OS profile dir; its CLI resolves that for us.
		var server strings.Builder
		enc := json.NewEncoder(&server)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(struct {
			Name string `json:"name"`
			Type string `json:"type"`
			URL  string `json:"url"`
		}{"last9", "http", serverURL}); err != nil {
			return err
		}
		return runCommandOrDryRun(env, dryRun, "code", "--add-mcp", strings.TrimSpace(server.String()))
	case "cursor":
		path := filepath.Join(env.homeDir, ".cursor", "mcp.json")
		entry := map[string]any{"type": "http", "url": serverURL}
		return writeClientJSONConfig(path, entry, dryRun, env.stdout)
	case "windsurf":
		path := filepath.Join(env.homeDir, ".codeium", "windsurf", "mcp_config.json")
		entry := map[string]any{"serverUrl": serverURL}
		return writeClientJSONConfig(path, entry, dryRun, env.stdout)
	default:
		return fmt.Errorf("unsupported client %q", client)
	}
}

func runCommandOrDryRun(env setupEnv, dryRun bool, name string, args ...string) error {
	if dryRun {
		fmt.Fprintf(env.stdout, "[dry-run] %s\n", shellCommand(name, args))
		return nil
	}
	fmt.Fprintf(env.stdout, "Running: %s\n", shellCommand(name, args))
	return env.runCmd(name, args...)
}

var shellSafeWord = regexp.MustCompile(`^[A-Za-z0-9_./:@,=+%-]+$`)

// shellCommand renders argv so it can be pasted into a POSIX shell: the server
// URL carries `&` and VS Code's argument is JSON.
func shellCommand(name string, args []string) string {
	words := make([]string, 0, len(args)+1)
	for _, arg := range append([]string{name}, args...) {
		if shellSafeWord.MatchString(arg) {
			words = append(words, arg)
			continue
		}
		words = append(words, "'"+strings.ReplaceAll(arg, "'", `'\''`)+"'")
	}
	return strings.Join(words, " ")
}

func writeClientJSONConfig(path string, entry map[string]any, dryRun bool, stdout io.Writer) error {
	if dryRun {
		fmt.Fprintf(stdout, "[dry-run] update %s (mcpServers.last9)\n", path)
		return nil
	}
	if err := upsertJSONMCPServer(path, entry); err != nil {
		return fmt.Errorf("update %s: %w", path, err)
	}
	fmt.Fprintf(stdout, "Updated %s\n", path)
	return nil
}

func upsertJSONMCPServer(path string, entry map[string]any) error {
	root := map[string]any{}
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &root); err != nil {
			return fmt.Errorf("parse existing JSON: %w", err)
		}
		// A file holding only `null` decodes to a nil map; treat it like an empty file.
		if root == nil {
			root = map[string]any{}
		}
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}

	servers, ok := root["mcpServers"].(map[string]any)
	if !ok || servers == nil {
		servers = map[string]any{}
	}
	servers["last9"] = entry
	root["mcpServers"] = servers

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o600)
}
