package main

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// initializeOver connects a client to a server built like main's for the
// --toolsets spec and returns the instructions from initialize plus the served
// tool names.
func initializeOver(t *testing.T, spec string) (string, map[string]bool) {
	t.Helper()
	return initializeWith(t, toolFilter(t, spec, false, ""))
}

func toolFilter(t *testing.T, spec string, readOnly bool, allowWrite string) toolsets.Filter {
	t.Helper()
	filter, err := toolsets.NewFilter(spec, readOnly, allowWrite)
	if err != nil {
		t.Fatal(err)
	}
	return filter
}

func initializeWith(t *testing.T, filter toolsets.Filter) (string, map[string]bool) {
	return initializeWithMode(t, filter, false)
}

func initializeWithMode(t *testing.T, filter toolsets.Filter, codeMode bool) (string, map[string]bool) {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("last9-mcp", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: filter, CodeMode: codeMode}
	if _, _, err := registerToolsAndInstructions(server, cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "instructions-test", Version: Version}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	served := map[string]bool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		served[tool.Name] = true
	}
	return session.InitializeResult().Instructions, served
}

// namedTools returns the registry tools that text wraps in backticks. Matching
// against the registry, not a name-shaped pattern, keeps backticked parameters
// such as `service_name` from counting as tools.
func namedTools(text string, registry map[string]bool) map[string]bool {
	named := map[string]bool{}
	for name := range registry {
		if strings.Contains(text, "`"+name+"`") || strings.Contains(text, "`last9."+name+"(") {
			named[name] = true
		}
	}
	return named
}

func TestNamedToolsMatchesOnlyRegisteredNames(t *testing.T) {
	registry := map[string]bool{"get_logs": true, "logs": true}
	text := "Use `get_logs` or `logs`; reuse `service_name` values, not `get_logs_x`."
	got := namedTools(text, registry)
	want := map[string]bool{"get_logs": true, "logs": true}
	if len(got) != len(want) {
		t.Fatalf("namedTools = %v, want %v", got, want)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("namedTools = %v, want %v", got, want)
		}
	}
}

func TestExceptionInvestigationRoutesToAggregateLogs(t *testing.T) {
	instructions, _ := initializeOver(t, "logs")
	for _, cue := range []string{"client-side exception symptoms", "JSON Body", "SeverityText is empty", "aggregate"} {
		if !strings.Contains(instructions, cue) {
			t.Errorf("initialize guidance does not route the %q cue to an aggregate", cue)
		}
	}
	// eq-009 regressed when "Log-heavy" and "even known service" were cut
	// from this routing line.
	if desc := prompts.GetLogsDescription; !strings.Contains(desc, "Log-heavy or severity-less exception investigations: `get_logs` aggregate (even known service)") {
		t.Error("get_logs guidance does not route log-heavy, severity-less exception investigations to an aggregate")
	}
	if desc := prompts.GetServiceLogsDescription; !strings.Contains(desc, "Do not use this tool") || !strings.Contains(desc, "SeverityText is empty") || !strings.Contains(desc, "`get_logs`") {
		t.Error("get_service_logs guidance does not exclude severity-less exception investigations")
	}
}

// A tool registered without a line in server_instructions.md fails here, so
// the policy cannot silently drift from tools.go. Read-only variants keep the
// policy from recommending write tools that tools/list hides.
func TestServerInstructionsNameExactlyServedTools(t *testing.T) {
	_, registry := initializeOver(t, "")
	_, codeRegistry := initializeWithMode(t, toolFilter(t, "", false, ""), true)
	for name := range codeRegistry {
		registry[name] = true
	}
	type variant struct {
		name   string
		filter toolsets.Filter
	}
	var variants []variant
	for _, spec := range []string{"", "logs", "traces", "replay", "metrics", "alerts", "dashboards", "profiles", "rum", "grafana", "investigate", "logs,alerts"} {
		variants = append(variants, variant{"toolsets=" + spec, toolFilter(t, spec, false, "")})
	}
	variants = append(variants,
		variant{"read-only", toolFilter(t, "", true, "")},
		variant{"alerts read-only", toolFilter(t, "alerts", true, "")},
		variant{"alerts read-only allow mute_alert_group", toolFilter(t, "alerts", true, "mute_alert_group")},
		variant{"read-only allow create_alert", toolFilter(t, "", true, "create_alert")},
		variant{"dashboards read-only allow update_dashboard", toolFilter(t, "dashboards", true, "update_dashboard")},
	)
	standardVariants := slices.Clone(variants)
	for _, v := range standardVariants {
		v.name += " code-mode"
		variants = append(variants, v)
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			codeMode := strings.HasSuffix(v.name, " code-mode")
			instructions, served := initializeWithMode(t, v.filter, codeMode)
			if len(served) == 0 {
				t.Fatalf("%s serves no tools", v.name)
			}
			available := served
			if codeMode {
				available = maps.Clone(served)
				_, indirect := initializeWith(t, v.filter)
				maps.Copy(available, indirect)
			}
			named := namedTools(instructions, registry)
			for tool := range named {
				if !available[tool] {
					t.Errorf("instructions name %q, which %s does not make available", tool, v.name)
				}
			}
			for tool := range available {
				if !named[tool] {
					t.Errorf("instructions never name %q, which %s makes available", tool, v.name)
				}
			}
			for tool := range registry {
				if !available[tool] && regexp.MustCompile(`\b`+regexp.QuoteMeta(tool)+`\b`).MatchString(instructions) {
					t.Errorf("instructions mention %q, which %s does not make available", tool, v.name)
				}
			}
			if strings.Contains(instructions, "\n\n\n") {
				t.Errorf("instructions contain a run of blank lines:\n%s", instructions)
			}
			lines := strings.Split(strings.TrimSpace(instructions), "\n")
			for i, line := range lines {
				if !strings.HasPrefix(line, "## ") {
					continue
				}
				next := ""
				for _, l := range lines[i+1:] {
					if strings.TrimSpace(l) != "" {
						next = l
						break
					}
				}
				if next == "" || strings.HasPrefix(next, "## ") {
					t.Errorf("heading %q has no content under %s", line, v.name)
				}
			}
		})
	}
}

func TestInstructionsMiddleware(t *testing.T) {
	failure := errors.New("handshake failed")
	tests := []struct {
		name   string
		result mcp.Result
		err    error
		want   string
	}{
		{name: "initialize", result: &mcp.InitializeResult{}, want: "policy"},
		{name: "discover", result: &mcp.DiscoverResult{}, want: "policy"},
		{name: "initialize error", result: &mcp.InitializeResult{}, err: failure},
		{name: "discover error", result: &mcp.DiscoverResult{}, err: failure},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return tt.result, tt.err
			}
			res, err := instructionsMiddleware("policy")(next)(context.Background(), "", nil)
			if err != tt.err {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
			var got string
			switch r := res.(type) {
			case *mcp.InitializeResult:
				got = r.Instructions
			case *mcp.DiscoverResult:
				got = r.Instructions
			}
			if got != tt.want {
				t.Errorf("instructions = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServerInstructionsAdaptToToolsets(t *testing.T) {
	tests := []struct {
		spec      string
		mentions  []string
		omissions []string
	}{
		{
			spec:     "",
			mentions: []string{"`get_service_summary`", "`prometheus_range_query`", "`get_logs`", "`create_dashboard`", "`delete_dashboard`", "`add_drop_rule`", "last9://reference/logjson", "last9://reference/investigation"},
		},
		{
			spec:      "logs",
			mentions:  []string{"`get_service_profile`", "`get_log_attributes`", "`get_service_logs`", "`get_logs`", "last9://reference/logjson", "last9://reference/service_logs"},
			omissions: []string{"## Write tools", "last9://reference/metrics", "last9://reference/tracejson"},
		},
		{
			spec:      "metrics",
			mentions:  []string{"`prometheus_labels`", "`get_service_summary`", "`get_apm_service_deviations`", "`get_change_events`", "`prometheus_range_query`", "last9://reference/metrics"},
			omissions: []string{"## Write tools", "last9://reference/logjson"},
		},
		{
			spec:      "dashboards",
			mentions:  []string{"## Write tools", "`create_dashboard`", "`update_dashboard`", "`delete_dashboard`"},
			omissions: []string{"## Prefer dedicated tools", "last9://reference/"},
		},
		{
			spec:     "alerts",
			mentions: []string{"`get_alert_groups`", "`get_alerts`", "`get_notification_channels`", "`get_drop_rules`", "`add_drop_rule`", "- Open a dashboard by id with `get_dashboard`.", "last9://reference/metrics"},
		},
		{
			spec:      "grafana",
			mentions:  []string{"## Discover before you query", "`grafana_search_dashboards`", "`grafana_get_dashboard`", "`grafana_list_datasources`"},
			omissions: []string{"## Write tools", "last9://reference/"},
		},
		{
			spec:      "rum",
			mentions:  []string{"## Prefer dedicated tools", "`list_rum_applications`", "`get_rum_summary`", "`get_trace_waterfall`"},
			omissions: []string{"## Write tools"},
		},
	}
	for _, tt := range tests {
		t.Run("toolsets="+tt.spec, func(t *testing.T) {
			instructions, _ := initializeOver(t, tt.spec)
			for _, want := range tt.mentions {
				if !strings.Contains(instructions, want) {
					t.Errorf("instructions missing %q:\n%s", want, instructions)
				}
			}
			for _, unwanted := range tt.omissions {
				if strings.Contains(instructions, unwanted) {
					t.Errorf("instructions contain %q:\n%s", unwanted, instructions)
				}
			}
		})
	}
}

func TestServerInstructionsStartWithWorkspaceOverview(t *testing.T) {
	for _, spec := range append(toolsets.ValidNames(), "") {
		t.Run("toolsets="+spec, func(t *testing.T) {
			instructions, _ := initializeOver(t, spec)
			_, rest, ok := strings.Cut(instructions, "\n## ")
			if !ok || !strings.HasPrefix(rest, "Start here\nWhen a request names no service or tool, call `get_workspace_overview` first") {
				t.Fatalf("first section must recommend get_workspace_overview:\n%s", instructions)
			}
		})
	}
}

func TestPercentileRouteWithSandboxProfile(t *testing.T) {
	const profile, performance = "get_service_profile", "get_service_performance_details"
	both := toolsets.Set{profile: {}, performance: {}}
	for _, tc := range []struct {
		name              string
		available, direct toolsets.Set
		want              string
	}{
		{"sandbox", both, toolsets.Set{}, "`last9.get_service_performance_details(args)`"},
		{"hybrid", both, toolsets.Set{performance: {}}, "`get_service_performance_details`"},
		{"direct", both, both, ""},
		{"no performance", toolsets.Set{profile: {}}, toolsets.Set{}, ""},
		{"no profile", toolsets.Set{performance: {}}, toolsets.Set{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := transportInstructions(tc.available, tc.direct)
			if err != nil {
				t.Fatal(err)
			}
			_, rest, found := strings.Cut(text, "For p99 or halves of one window")
			line, _, _ := strings.Cut(rest, "\n")
			_, afterProfile, ordered := strings.Cut(line, "`last9.get_service_profile(args)`")
			if found != (tc.want != "") || found && (!ordered || !strings.Contains(afterProfile, tc.want)) {
				t.Errorf("unexpected percentile route: %s", text)
			}
		})
	}
}

func TestInvestigationScriptsRequireAllReadsToBeHidden(t *testing.T) {
	for _, route := range []struct {
		cue   string
		tools []string
	}{
		{"For a latency spike", []string{"get_service_profile", "get_service_performance_details"}},
		{"For recovery or equal windows", []string{"get_apm_service_deviations"}},
		{"For deployment impact by time", []string{"get_change_events", "analyze_change_impact"}},
	} {
		t.Run(route.cue, func(t *testing.T) {
			available := toolsets.Set{}
			for _, name := range route.tools {
				available[name] = struct{}{}
			}
			render := func(available, direct toolsets.Set) string {
				t.Helper()
				text, err := transportInstructions(available, direct)
				if err != nil {
					t.Fatal(err)
				}
				return text
			}
			text := render(available, toolsets.Set{})
			_, after, found := strings.Cut(text, route.cue)
			line, _, _ := strings.Cut(after, "\n")
			if !found || !strings.Contains(line, "`execute_code`") {
				t.Fatal("missing sandbox route")
			}
			const mixed = "For a deployment time without a service"
			if strings.Contains(text, mixed) {
				t.Fatal("fully sandboxed route suggests a direct call")
			}
			const window = "Set `lookback_minutes` to the length of one window"
			if strings.Contains(text, window) != available.Allows("get_apm_service_deviations") {
				t.Fatal("relative comparison guidance must accompany the deviations route")
			}
			const eventArgs = "`{change_event: row}`"
			if strings.Contains(text, eventArgs) != available.Allows("analyze_change_impact") {
				t.Fatal("event argument example must accompany the deployment route")
			}
			for _, name := range route.tools {
				if !strings.Contains(line, "`last9."+name+"(args)`") {
					t.Errorf("script omits %s", name)
				}
				narrow := maps.Clone(available)
				delete(narrow, name)
				filtered := render(narrow, toolsets.Set{})
				hybrid := render(available, toolsets.Set{name: {}})
				if strings.Contains(filtered, mixed) || strings.Contains(hybrid, mixed) != (name == "analyze_change_impact") {
					t.Errorf("unexpected mixed deployment route for %s", name)
				}
				for _, instructions := range []string{filtered, hybrid} {
					if strings.Contains(instructions, route.cue) || strings.Contains(instructions, eventArgs) || strings.Contains(instructions, window) {
						t.Errorf("script still suggested with %s filtered or direct", name)
					}
				}
			}
		})
	}
}

func TestCodeModeInstructionsRouteHiddenToolsThroughExecuteCode(t *testing.T) {
	tests := []struct {
		name   string
		filter toolsets.Filter
	}{
		{name: "full", filter: toolFilter(t, "", false, "")},
		{name: "narrowed", filter: toolFilter(t, "logs", false, "")},
		{name: "read-only", filter: toolFilter(t, "", true, "")},
		{name: "allow write", filter: toolFilter(t, "dashboards", true, "create_dashboard")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			standard, direct := initializeWithMode(t, tt.filter, false)
			if !direct["get_workspace_overview"] || !strings.Contains(standard, "call `get_workspace_overview` first") {
				t.Fatalf("standard-mode control does not directly route get_workspace_overview:\n%s", standard)
			}

			code, direct := initializeWithMode(t, tt.filter, true)
			if direct["get_workspace_overview"] || strings.Contains(code, "call `get_workspace_overview` first") {
				t.Fatalf("code-mode instructions route hidden get_workspace_overview directly:\n%s", code)
			}
			if !strings.Contains(code, "call `execute_code` (`last9.get_workspace_overview(args)`) first") {
				t.Fatalf("code-mode instructions do not route get_workspace_overview through execute_code:\n%s", code)
			}
			if direct["create_dashboard"] && !strings.Contains(code, "Create once with `create_dashboard`") {
				t.Fatalf("code-mode instructions do not route directly served write tool directly:\n%s", code)
			}
		})
	}
}

// An unconditional first call cost agentic evals a hop when the request already
// named its service or tool, and pulled agents off that tool.
func TestServerInstructionsSkipOverviewWhenRequestNamesTarget(t *testing.T) {
	instructions, _ := initializeOver(t, "")
	start, _, _ := strings.Cut(instructions, "\n## Discover")
	if !strings.Contains(start, "Otherwise go straight to the most specific tool.") {
		t.Errorf("Start here must send requests that name their target straight to its tool:\n%s", start)
	}
}

// The overview probes only the last hour in the default scope, so an empty
// probe must not steer agents away from a signal's tools for older windows.
func TestOverviewAbsenceKeepsSignalToolsQueryable(t *testing.T) {
	instructions, _ := initializeOver(t, "")
	start, _, _ := strings.Cut(instructions, "\n## Discover")
	_, telemetry, _ := strings.Cut(prompts.GetWorkspaceOverviewDescription, "- `telemetry`")
	telemetry, _, _ = strings.Cut(telemetry, "\n")
	for name, text := range map[string]string{"initialize instructions": start, "overview telemetry field": telemetry} {
		if strings.Contains(strings.ToLower(text), "skip") {
			t.Errorf("%s tells agents to skip a signal after an empty probe:\n%s", name, text)
		}
		if !strings.Contains(text, "requested time range, index or datasource") {
			t.Errorf("%s must keep the signal queryable for the user's requested scope:\n%s", name, text)
		}
	}
}

// Discover before you query is about names the model must look up and reuse
// exactly; a date line there repeated "never guess" beside the attribute rule.
func TestDiscoverSectionListsOnlyNameLookups(t *testing.T) {
	instructions, _ := initializeOver(t, "investigate")
	start, discover, _ := strings.Cut(instructions, "\n## Discover before you query\n")
	discover, _, _ = strings.Cut(discover, "\n## ")
	if strings.Contains(discover, "`get_current_time`") {
		t.Errorf("Discover before you query must list name lookups only, not get_current_time:\n%s", discover)
	}
	if !strings.Contains(start, "`get_current_time`") {
		t.Errorf("Start here must point to get_current_time for dates and dated bounds:\n%s", start)
	}
	if strings.Contains(start, "or a relative window") {
		t.Errorf("Start here must not require get_current_time for relative windows accepted as lookback_minutes:\n%s", start)
	}
}

func TestSearchDocsInstructionStaysRoutingOnly(t *testing.T) {
	instructions, _ := initializeOver(t, "investigate")
	if !strings.Contains(instructions, "- Last9 documentation: `search_docs`.") {
		t.Fatalf("instructions must route documentation requests to search_docs:\n%s", instructions)
	}
	if strings.Contains(instructions, "cite only URLs it returns") {
		t.Fatalf("instructions duplicate search_docs policy from its tool description:\n%s", instructions)
	}
}

// maxInvestigateInstructionsBytes caps the policy automation sessions receive,
// near its size: it precedes every tool description and growing it moved
// log_query evals, so each increase is a reviewed decision.
const maxInvestigateInstructionsBytes = 3566

func TestInvestigateInstructionsBounded(t *testing.T) {
	instructions, _ := initializeOver(t, "investigate")
	if len(instructions) > maxInvestigateInstructionsBytes {
		t.Errorf("investigate instructions are %d bytes, budget %d", len(instructions), maxInvestigateInstructionsBytes)
	}
}

func TestServerInstructionsWriteSectionNamesOnlyWriteTools(t *testing.T) {
	instructions, registry := initializeOver(t, "")
	reads, writes, ok := strings.Cut(instructions, "## Write tools")
	if !ok {
		t.Fatalf("instructions have no write section:\n%s", instructions)
	}
	for tool := range namedTools(writes, registry) {
		if _, ok := writeTools[tool]; !ok {
			t.Errorf("read tool %q listed under write tools:\n%s", tool, instructions)
		}
	}
	for tool := range namedTools(reads, registry) {
		if _, ok := writeTools[tool]; ok {
			t.Errorf("write tool %q listed outside write tools:\n%s", tool, instructions)
		}
	}
}

func renderInstructions(t *testing.T, tools ...string) string {
	t.Helper()
	allowed := toolsets.Set{}
	for _, tool := range tools {
		allowed[tool] = struct{}{}
	}
	instructions, err := serverInstructions(allowed)
	if err != nil {
		t.Fatal(err)
	}
	return instructions
}

func TestServerInstructionsDestructiveLinesMatchEachToolsEffect(t *testing.T) {
	const dropRuleLine = "- `add_drop_rule` drops matching future logs: confirm with the user first."
	tests := []struct {
		name  string
		tools []string
		want  []string
	}{
		{
			name:  "add_drop_rule alone",
			tools: []string{"add_drop_rule"},
			want:  []string{dropRuleLine},
		},
		{
			name:  "one overwriting tool",
			tools: []string{"delete_dashboard"},
			want:  []string{"- Confirm with the user before overwriting or removing data with `delete_dashboard`."},
		},
		{
			name:  "several overwriting tools and add_drop_rule",
			tools: []string{"add_drop_rule", "update_dashboard", "delete_alert"},
			want: []string{
				"- Confirm with the user before overwriting or removing data with `update_dashboard`, `delete_alert`.",
				dropRuleLine,
			},
		},
		{
			// delete_loop stays on its own line: growing the shared confirmation
			// line moved log_query evals (#845).
			name:  "delete_loop with an overwriting tool",
			tools: []string{"delete_loop", "delete_dashboard"},
			want: []string{
				"- Confirm with the user before overwriting or removing data with `delete_dashboard`.",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			_, writes, _ := strings.Cut(instructions, "## Write tools")
			var got []string
			for _, line := range strings.Split(writes, "\n") {
				if strings.Contains(line, "confirm") || strings.Contains(line, "Confirm") {
					got = append(got, line)
				}
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("confirmation lines = %q, want %q:\n%s", got, tt.want, instructions)
			}
		})
	}
}

func TestServerInstructionsLoopLineNamesOnlyServedTools(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "create only", tools: []string{"create_loop"}, want: "- Loops: create with `create_loop`."},
		{name: "create and update", tools: []string{"create_loop", "update_loop"}, want: "- Loops: create with `create_loop`; change with `update_loop`."},
		{name: "run only", tools: []string{"run_loop"}, want: "- Dry-run a loop with `run_loop`."},
		{name: "preview only", tools: []string{"preview_loop"}, want: "- Preview a starter template or unsaved loop graph with `preview_loop` before creating it; nothing is saved."},
		{name: "preview and run", tools: []string{"preview_loop", "run_loop"}, want: "- Dry-run a loop with `run_loop`."},
		{name: "delete only", tools: []string{"delete_loop"}, want: "- Before `delete_loop` removes a loop, ask the user and wait for a yes; the request itself is not a yes."},
		{name: "lifecycle only", tools: []string{"set_loop_lifecycle"}, want: "- Before `set_loop_lifecycle` makes a loop live, ask the user and wait for a yes; the request itself is not a yes."},
		{name: "run, lifecycle and delete", tools: []string{"run_loop", "set_loop_lifecycle", "delete_loop"}, want: "- Dry-run a loop with `run_loop`. Before `set_loop_lifecycle` makes it live or `delete_loop` removes it, ask the user and wait for a yes; the request itself is not a yes."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			if !slices.Contains(strings.Split(instructions, "\n"), tt.want) {
				t.Errorf("instructions lack %q:\n%s", tt.want, instructions)
			}
		})
	}
}

// The instructions only name these tools, so each description must carry its own rules.
func TestLoopAndRUMDescriptionsCarryTheirOwnRules(t *testing.T) {
	for _, tt := range []struct{ name, description, want string }{
		{"create_loop", prompts.CreateLoopDescription, "Create once and keep the returned `loop_id`"},
		{"create_loop", prompts.CreateLoopDescription, "disabled, simulated draft"},
		{"create_alert_investigation_loop", prompts.CreateAlertInvestigationLoopDescription, "disabled, simulated draft"},
		{"create_alert_investigation_loop", prompts.CreateAlertInvestigationLoopDescription, "Create once, keep `loop_id`, and change it with `update_loop`"},
		{"create_alert_investigation_loop", prompts.CreateAlertInvestigationLoopDescription, "do not enable or go live here"},
		{"create_dashboard_report_loop", prompts.CreateDashboardReportLoopDescription, "disabled, simulated draft"},
		{"create_dashboard_report_loop", prompts.CreateDashboardReportLoopDescription, "Create once, keep `loop_id`, and change it with `update_loop`"},
		{"create_dashboard_report_loop", prompts.CreateDashboardReportLoopDescription, "do not enable or go live here"},
		{"create_alert_health_loop", prompts.CreateAlertHealthLoopDescription, "disabled, simulated draft"},
		{"create_alert_health_loop", prompts.CreateAlertHealthLoopDescription, "Create once, keep `loop_id`, and change it with `update_loop`"},
		{"create_alert_health_loop", prompts.CreateAlertHealthLoopDescription, "do not enable or go live here"},
		{"update_loop", prompts.UpdateLoopDescription, "never delete and recreate a loop"},
		{"set_loop_lifecycle", prompts.SetLoopLifecycleDescription, "Ask the user first"},
		{"set_loop_lifecycle", prompts.SetLoopLifecycleDescription, "`run_loop` (dry run)"},
		{"run_loop", prompts.RunLoopDescription, "`dry_run: false` only when the user wants a real run"},
		{"delete_loop", prompts.DeleteLoopDescription, "ask the user first"},
		{"list_rum_applications", prompts.ListRUMApplicationsDescription, "not APM services"},
		{"list_rum_applications", prompts.ListRUMApplicationsDescription, "Call this first"},
	} {
		if !strings.Contains(tt.description, tt.want) {
			t.Errorf("%s description lacks %q", tt.name, tt.want)
		}
	}
}

// update_dashboard re-sends every panel, so a one-panel edit through it costs
// the whole dashboard in model output and risks drifting the other panels.
func TestServerInstructionsRoutePanelEditsToPatchDashboard(t *testing.T) {
	tests := []struct {
		name       string
		tools      []string
		wantRefine string
		wantPanels string
	}{
		{
			name:       "both dashboard writes",
			tools:      []string{"update_dashboard", "patch_dashboard"},
			wantRefine: "- Refine an existing object with `patch_dashboard`, `update_dashboard`.",
			wantPanels: "- Add, edit, remove or move individual dashboard panels with `patch_dashboard`; use `update_dashboard` only to restructure most of a dashboard.",
		},
		{
			name:       "patch only",
			tools:      []string{"patch_dashboard"},
			wantRefine: "- Refine an existing object with `patch_dashboard`.",
			wantPanels: "- Add, edit, remove or move individual dashboard panels with `patch_dashboard`.",
		},
		{
			name:       "update only",
			tools:      []string{"update_dashboard"},
			wantRefine: "- Refine an existing object with `update_dashboard`.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			lines := strings.Split(instructions, "\n")
			if !slices.Contains(lines, tt.wantRefine) {
				t.Errorf("missing refine line %q:\n%s", tt.wantRefine, instructions)
			}
			got := ""
			for _, line := range lines {
				if strings.Contains(line, "dashboard panels") {
					got = line
				}
			}
			if got != tt.wantPanels {
				t.Errorf("panel-edit line = %q, want %q", got, tt.wantPanels)
			}
		})
	}
}

// The logs toolset serves prometheus_instant_query for the log index inventory
// metric only; it serves no tool that discovers other metric names.
func TestServerInstructionsOfferPrometheusQueriesOnlyWithMetricDiscovery(t *testing.T) {
	const inventoryLine = "- Log-sending services and their indexes: `prometheus_instant_query` over `physical_index_service_count`; no other metric names can be discovered here."
	tests := []struct {
		spec          string
		rawNames      []string
		rawOmits      []string
		wantInventory bool
	}{
		{spec: "logs", rawNames: []string{"get_logs"}, rawOmits: []string{"prometheus_instant_query", "prometheus_range_query"}, wantInventory: true},
		{spec: "logs,traces", rawNames: []string{"get_logs", "get_traces"}, rawOmits: []string{"prometheus_instant_query", "prometheus_range_query"}, wantInventory: true},
		{spec: "metrics", rawNames: []string{"prometheus_range_query", "prometheus_instant_query"}},
		{spec: "logs,metrics", rawNames: []string{"prometheus_range_query", "prometheus_instant_query", "get_logs"}},
		{spec: "investigate", rawNames: []string{"prometheus_range_query", "prometheus_instant_query", "get_logs", "get_traces"}},
	}
	for _, tt := range tests {
		t.Run("toolsets="+tt.spec, func(t *testing.T) {
			instructions, _ := initializeOver(t, tt.spec)
			raw := lineNaming(instructions, tt.rawNames[0])
			if !strings.HasPrefix(raw, "Use ") {
				t.Fatalf("first line naming %q is %q, want the raw-query line:\n%s", tt.rawNames[0], raw, instructions)
			}
			for _, tool := range tt.rawNames {
				if !strings.Contains(raw, "`"+tool+"`") {
					t.Errorf("raw-query line %q does not name %q", raw, tool)
				}
			}
			for _, tool := range tt.rawOmits {
				if strings.Contains(raw, "`"+tool+"`") {
					t.Errorf("raw-query line %q names %q without a metric-name discovery tool", raw, tool)
				}
			}
			if got := strings.Contains(instructions, inventoryLine); got != tt.wantInventory {
				t.Errorf("inventory line present = %v, want %v:\n%s", got, tt.wantInventory, instructions)
			}
		})
	}
}

func TestServerInstructionsRawQueryLineReadsForOneOrManyTools(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "one tool", tools: []string{"get_logs"}, want: "Use `get_logs` only when no dedicated tool answers the question, and build each query from discovered names."},
		{name: "several tools", tools: []string{"get_logs", "get_traces"}, want: "Use `get_logs`, `get_traces` only when no dedicated tool answers the question, and build each query from discovered names."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			if got := lineNaming(instructions, tt.tools[0]); got != tt.want {
				t.Errorf("raw-query line = %q, want %q", got, tt.want)
			}
		})
	}
}

// Without an explicit rule, trace_query eval tq-017 passed or failed on
// incidental wording elsewhere in the policy: the model put the window into
// the pipeline as $gte/$lte on Timestamp.
func TestServerInstructionsPutPipelineTimeWindowInArguments(t *testing.T) {
	const timeWindowLine = "Put the time window in `start_time_iso`/`end_time_iso` (or `lookback_minutes`), never as `Timestamp` filters in the pipeline."
	tests := []struct {
		name  string
		tools []string
		want  bool
	}{
		{name: "get_traces", tools: []string{"get_traces"}, want: true},
		{name: "get_logs", tools: []string{"get_logs"}, want: true},
		{name: "prometheus queries only", tools: []string{"prometheus_labels", "prometheus_range_query"}, want: false},
		{name: "service-scoped tools only", tools: []string{"get_service_traces", "get_service_logs"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			_, raw, _ := strings.Cut(instructions, "## Raw queries are the last resort")
			raw, _, _ = strings.Cut(raw, "\n## ")
			if got := strings.Contains(raw, "\n"+timeWindowLine); got != tt.want {
				t.Errorf("raw-query section has the time-window line = %v, want %v:\n%s", got, tt.want, instructions)
			}
		})
	}
}

func TestServerInstructionsSayDiscoverChartAlertsUseCatalog(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{
			name:  "chart plus kpi path",
			tools: []string{"create_alert_from_chart", "create_alert", "create_kpi"},
			want:  "- An alert on a Discover chart uses `create_alert_from_chart` with a catalog signal_key; never `create_alert`, `create_kpi` even if the user pastes PromQL.",
		},
		{
			name:  "chart only",
			tools: []string{"create_alert_from_chart"},
			want:  "- An alert on a Discover chart uses `create_alert_from_chart` with a catalog signal_key.",
		},
		{name: "no chart tool", tools: []string{"create_alert", "create_kpi"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			var got string
			for _, line := range strings.Split(instructions, "\n") {
				if strings.Contains(line, "Discover chart") {
					got = line
				}
			}
			if got != tt.want {
				t.Errorf("Discover-chart line = %q, want %q:\n%s", got, tt.want, instructions)
			}
		})
	}
}

func TestServerInstructionsSayCreateAlertRulesStartDisabled(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "with patch_alert", tools: []string{"create_alert", "patch_alert"}, want: "- Alert rules from `create_alert` are created disabled; enable them with `patch_alert` after validating."},
		{name: "without patch_alert", tools: []string{"create_alert"}, want: "- Alert rules from `create_alert` are created disabled."},
		{name: "chart only", tools: []string{"patch_alert", "create_alert_from_chart"}, want: "- Alert rules from `create_alert_from_chart` are created disabled; enable them with `patch_alert` after validating."},
		{name: "both creates", tools: []string{"create_alert", "create_alert_from_chart", "patch_alert"}, want: "- Alert rules from `create_alert`, `create_alert_from_chart` are created disabled; enable them with `patch_alert` after validating."},
		{name: "without alert creates", tools: []string{"patch_alert"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			var got string
			for _, line := range strings.Split(instructions, "\n") {
				if strings.Contains(line, "created disabled") {
					got = line
				}
			}
			if got != tt.want {
				t.Errorf("created-disabled line = %q, want %q:\n%s", got, tt.want, instructions)
			}
		})
	}
}

// get_alert_coverage gets its own bullet at the end of the section, so every
// pinned line keeps its wording and place: rewording or inserting mid-section
// regressed unrelated log-query evals.
func TestServerInstructionsNameAlertCoverageWithoutShiftingLines(t *testing.T) {
	tests := []struct {
		spec string
		want string
	}{
		{spec: "", want: "- Alert coverage gaps: `get_alert_coverage`."},
		{spec: "alerts", want: "- Alert coverage gaps: `get_alert_coverage`."},
		{spec: "investigate", want: "- Alert coverage gaps: `get_alert_coverage`."},
	}
	for _, tt := range tests {
		t.Run("toolsets="+tt.spec, func(t *testing.T) {
			instructions, _ := initializeOver(t, tt.spec)
			if got := lineNaming(instructions, "get_alert_coverage"); got != tt.want {
				t.Errorf("get_alert_coverage line = %q, want %q", got, tt.want)
			}
			_, dedicated, _ := strings.Cut(instructions, "## Prefer dedicated tools\n")
			dedicated, _, _ = strings.Cut(dedicated, "\n\n")
			if last := dedicated[strings.LastIndex(dedicated, "\n")+1:]; last != tt.want {
				t.Errorf("last dedicated-tools bullet = %q, want %q:\n%s", last, tt.want, instructions)
			}
		})
	}
}

// With the Start here block, log_query evals referenced parsed fields by bare
// name (rejected by the validator) until this line named the attributes form;
// it is about get_logs pipelines, so other query tools don't carry it.
func TestReferenceManualsNameParsedLogFieldsAsAttributes(t *testing.T) {
	const parsedFields = "Read these resources before writing a non-trivial query. After a parse stage, reference extracted fields as attributes['name'], never as a bare name:"
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "with get_logs", tools: []string{"get_logs", "get_traces"}, want: parsedFields},
		{name: "without get_logs", tools: []string{"get_traces", "get_service_logs"}, want: "Read these resources before writing a non-trivial query:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			_, manuals, _ := strings.Cut(instructions, "## Reference manuals\n")
			if got, _, _ := strings.Cut(manuals, "\n"); got != tt.want {
				t.Errorf("reference manuals intro = %q, want %q:\n%s", got, tt.want, instructions)
			}
		})
	}
}

// Rewording this line ("..., and their impact") dropped trace_query eval tq-017
// from 17/20 to 4/20 on absolute time bounds, so analyze_change_impact only
// joins main's wording.
func TestServerInstructionsChangesLineKeepsItsWording(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "change events only", tools: []string{"get_change_events"}, want: "- Deploys and other changes: `get_change_events`."},
		{name: "with analyze_change_impact", tools: []string{"get_change_events", "analyze_change_impact"}, want: "- Deploys and other changes: `get_change_events`, `analyze_change_impact`."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			if got := lineNaming(instructions, "get_change_events"); got != tt.want {
				t.Errorf("changes line = %q, want %q", got, tt.want)
			}
		})
	}
}

// Rewording this line ("..., rule state and noisy, flapping, stale or unrouted
// rules") dropped trace_query eval tq-017 from 30/30 to 10/30 on absolute time
// bounds.
func TestServerInstructionsAlertsLineKeepsItsWording(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "firing alerts and rule state", tools: []string{"get_alerts", "get_alert_rule_state"}, want: "- Firing alerts and rule state: `get_alerts`, `get_alert_rule_state`."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			if got := lineNaming(instructions, "get_alerts"); got != tt.want {
				t.Errorf("alerts line = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestServerInstructionsRouteAlertEvidenceByPurpose(t *testing.T) {
	t.Run("alert listing and rule state", func(t *testing.T) {
		instructions := renderInstructions(t, "get_alerts", "get_alert_rule_state", "get_alert_evidence")
		const alertsRoute = "- Firing alerts and rule state: `get_alerts`, `get_alert_rule_state`."
		const evidenceRoute = "- Alert evidence attribution: `get_alert_evidence`."
		if !strings.Contains(instructions, alertsRoute+"\n"+evidenceRoute) {
			t.Errorf("alert routes are not adjacent by purpose:\n%s", instructions)
		}
	})

	t.Run("investigate evidence attribution", func(t *testing.T) {
		instructions, _ := initializeOver(t, "investigate")
		const want = "- Alert evidence attribution: `get_alert_evidence`."
		if got := lineNaming(instructions, "get_alert_evidence"); got != want {
			t.Errorf("alert evidence line = %q, want %q", got, want)
		}
		if strings.Contains(instructions, "Firing alerts and rule state: `get_alert_evidence`") {
			t.Errorf("alert evidence is routed as alert enumeration:\n%s", instructions)
		}
	})
}

// "; alerts are created as drafts" on this line repeated the created-disabled
// write rule and was most of the instruction text #336 added when log_query
// eval lq-mf-005 fell from 30/30 to 21/30 in snapshot mode, so the line keeps
// main's wording.
func TestServerInstructionsAlertDesignLineKeepsItsWording(t *testing.T) {
	instructions := renderInstructions(t, "recommend_alert_config", "describe_alert_chart", "create_alert")
	const want = "- Design an alert rule with `recommend_alert_config`, `describe_alert_chart` before creating it."
	if got := lineNaming(instructions, "recommend_alert_config"); got != want {
		t.Errorf("alert design line = %q, want %q", got, want)
	}
}

// Rewording this line ("Metric and label names, metric liveness: ...") dropped
// trace_query eval tq-017 from 30/30 to 21/30 and 14/30, so get_metric_status
// only joins main's wording.
func TestServerInstructionsMetricNamesLineKeepsItsWording(t *testing.T) {
	tests := []struct {
		name  string
		tools []string
		want  string
	}{
		{name: "label lookups only", tools: []string{"prometheus_labels", "prometheus_label_values"}, want: "- Metric and label names: `prometheus_labels`, `prometheus_label_values`."},
		{name: "with get_metric_status", tools: []string{"prometheus_labels", "prometheus_label_values", "get_metric_status"}, want: "- Metric and label names: `prometheus_labels`, `prometheus_label_values`, `get_metric_status`."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			instructions := renderInstructions(t, tt.tools...)
			if got := lineNaming(instructions, "prometheus_labels"); got != tt.want {
				t.Errorf("metric-names line = %q, want %q", got, tt.want)
			}
			if got := lineNaming(instructions, "get_metric_status"); slices.Contains(tt.tools, "get_metric_status") && got != tt.want {
				t.Errorf("get_metric_status line = %q, want it only on the metric-names line %q", got, tt.want)
			}
		})
	}
}

// get_metric_status reads metrics but discovers no names, so serving it alone
// must not offer raw Prometheus queries in place of the log-index inventory.
func TestServerInstructionsMetricStatusAloneKeepsLogInventory(t *testing.T) {
	instructions := renderInstructions(t, "get_metric_status", "prometheus_instant_query", "get_logs")
	if got := lineNaming(instructions, "prometheus_instant_query"); !strings.Contains(got, "physical_index_service_count") {
		t.Errorf("prometheus_instant_query line = %q, want the log-index inventory line", got)
	}
}

// lineNaming returns the first instructions line that names tool in backticks.
func lineNaming(instructions, tool string) string {
	for _, line := range strings.Split(instructions, "\n") {
		if strings.Contains(line, "`"+tool+"`") {
			return line
		}
	}
	return ""
}

func TestServerInstructionsStartInvestigationWithServiceProfile(t *testing.T) {
	tests := []struct {
		spec string
		want string
	}{
		{spec: "", want: "- Start a service investigation with `get_service_profile`."},
		{spec: "logs", want: "- Start a service investigation with `get_service_profile`."},
		{spec: "traces", want: "- Start a service investigation with `get_service_profile`."},
		{spec: "alerts"},
	}
	for _, tt := range tests {
		t.Run("toolsets="+tt.spec, func(t *testing.T) {
			instructions, _ := initializeOver(t, tt.spec)
			if got := lineNaming(instructions, "get_service_profile"); got != tt.want {
				t.Errorf("get_service_profile line = %q, want %q", got, tt.want)
			}
			if discovery, _, _ := strings.Cut(instructions, "## Prefer dedicated tools"); strings.Contains(discovery, "`get_service_profile`") {
				t.Errorf("get_service_profile listed with discovery tools:\n%s", instructions)
			}
		})
	}
}
