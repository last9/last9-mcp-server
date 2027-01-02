package prompts_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"last9-mcp/internal/prompts"
)

func TestGetLogsDescriptionEvalGatedCopy(t *testing.T) {
	const want = "9e150335a5d06ce47cb06077b931b3d63102f446067920dc6c32d57f2291b634"
	got := fmt.Sprintf("%x", sha256.Sum256([]byte(prompts.GetLogsDescription)))
	if got != want {
		t.Fatalf("get_logs description changed without an lq-101 gate run: got sha256 %s, want %s", got, want)
	}
}

func TestListLoopTemplatesDescriptionEvalGatedCopy(t *testing.T) {
	const want = "06e8847f5817a69e82080bd36772f2f1d78f03c1adaded9f30ddf26420e2bf49"
	got := fmt.Sprintf("%x", sha256.Sum256([]byte(prompts.ListLoopTemplatesDescription)))
	if got != want {
		t.Fatalf("list_loop_templates description changed without a slad-003 gate run: got sha256 %s, want %s", got, want)
	}
}

func TestGetLogsDescriptionKeepsArgumentRoutingConcise(t *testing.T) {
	const want = "Pass JSON stages in `logjson_query`, never `pipeline`.\n\n"
	if !strings.HasPrefix(prompts.GetLogsDescription, want) {
		t.Fatalf("get_logs description must lead with only the argument routing fact: %q", strings.SplitN(prompts.GetLogsDescription, "\n", 2)[0])
	}
}

func TestLogAttributeDescriptionPreservesExplicitIndexScope(t *testing.T) {
	description := prompts.GetLogAttributesForPipelineDescription
	if strings.Contains(description, "retry without index") {
		t.Fatal("get_log_attributes_for_pipeline must not silently drop an explicitly requested index")
	}
	if !strings.Contains(description, "Only query a different index when the user authorizes that scope") {
		t.Fatal("get_log_attributes_for_pipeline must require user authorization before changing index scope")
	}
}

func TestGetChangeEventsDescriptionStatesStorageContract(t *testing.T) {
	for _, want := range []string{
		"`service_name` first; legacy `service` only when `service_name` is absent",
		"Fractional Unix timestamps are preserved",
		"Narrow broad reads",
	} {
		if !strings.Contains(prompts.GetChangeEventsDescription, want) {
			t.Errorf("get_change_events description missing %q", want)
		}
	}
}

// Each sample is an instant, so short firings need the smallest step the
// 100-sample cap allows; alert_state_since evals fail without this advice.
func TestGetAlertRuleStateDescriptionSteersDidItFireToSmallestStep(t *testing.T) {
	if want := "For “did it fire” use step = ceil((end_time - start_time) / 99)"; !strings.Contains(prompts.GetAlertRuleStateDescription, want) {
		t.Errorf("get_alert_rule_state description missing %q", want)
	}
}

// The handler defaults an omitted step, coarsens past 100 samples and returns
// partial results on timeout; callers must learn each from the description.
func TestGetAlertRuleStateDescriptionStatesStepDefaultAndPartialResults(t *testing.T) {
	for _, want := range []string{
		"set `step` (seconds) too",
		"Default step: ~25 samples, more for long ranges",
		"finer steps are coarsened",
		"Samples can miss firings between steps",
		"After 60s: partial samples with a Note, or an error if none",
	} {
		if !strings.Contains(prompts.GetAlertRuleStateDescription, want) {
			t.Errorf("get_alert_rule_state description missing %q", want)
		}
	}
}

func TestCreateAlertGroupDescriptionDoesNotRouteDatasourceIDDiscovery(t *testing.T) {
	if strings.Contains(prompts.CreateAlertGroupDescription, "`list_datasources`") {
		t.Fatal("create_alert_group must not route data_source_id discovery to list_datasources, which does not return IDs")
	}
}

var promptDescriptionFiles = map[string]string{
	"add_drop_rule.md":                     prompts.AddDropRuleDescription,
	"add_remapping_rule.md":                prompts.AddRemappingRuleDescription,
	"analyze_change_impact.md":             prompts.AnalyzeChangeImpactDescription,
	"create_alert.md":                      prompts.CreateAlertDescription,
	"create_alert_from_chart.md":           prompts.CreateAlertFromChartDescription,
	"create_alert_group.md":                prompts.CreateAlertGroupDescription,
	"create_alert_health_loop.md":          prompts.CreateAlertHealthLoopDescription,
	"create_alert_investigation_loop.md":   prompts.CreateAlertInvestigationLoopDescription,
	"create_dashboard.md":                  prompts.CreateDashboardDescription,
	"create_dashboard_report_loop.md":      prompts.CreateDashboardReportLoopDescription,
	"create_kpi.md":                        prompts.CreateKPIDescription,
	"create_loop.md":                       prompts.CreateLoopDescription,
	"delete_alert.md":                      prompts.DeleteAlertDescription,
	"delete_dashboard.md":                  prompts.DeleteDashboardDescription,
	"delete_dashboard_snapshot.md":         prompts.DeleteDashboardSnapshotDescription,
	"delete_loop.md":                       prompts.DeleteLoopDescription,
	"describe_alert_chart.md":              prompts.DescribeAlertChartDescription,
	"did_you_mean.md":                      prompts.DidYouMeanDescription,
	"execute_code.md":                      prompts.ExecuteCodeDescription,
	"search_tools.md":                      prompts.SearchToolsDescription,
	"search_docs.md":                       prompts.SearchDocsDescription,
	"search_ai_knowledge.md":               prompts.SearchAIKnowledgeDescription,
	"get_alert_config.md":                  prompts.GetAlertConfigDescription,
	"get_alert_coverage.md":                prompts.GetAlertCoverageDescription,
	"get_alert_evidence.md":                prompts.GetAlertEvidenceDescription,
	"get_alert_groups.md":                  prompts.GetAlertGroupsDescription,
	"get_alert_hygiene.md":                 prompts.GetAlertHygieneDescription,
	"get_alert_operations_summary.md":      prompts.GetAlertOperationsSummaryDescription,
	"get_alert_rule_state.md":              prompts.GetAlertRuleStateDescription,
	"get_alerts.md":                        prompts.GetAlertsDescription,
	"get_apm_service_deviations.md":        prompts.GetAPMServiceDeviationsDescription,
	"get_change_events.md":                 prompts.GetChangeEventsDescription,
	"get_current_time.md":                  prompts.GetCurrentTimeDescription,
	"get_dashboard.md":                     prompts.GetDashboardDescription,
	"get_dashboard_snapshot.md":            prompts.GetDashboardSnapshotDescription,
	"get_database_queries.md":              prompts.GetDatabaseQueriesDescription,
	"get_database_server_metrics.md":       prompts.GetDatabaseServerMetricsDescription,
	"get_database_slow_queries.md":         prompts.GetDatabaseSlowQueriesDescription,
	"get_databases.md":                     prompts.GetDatabasesDescription,
	"get_drop_rules.md":                    prompts.GetDropRulesDescription,
	"get_remapping_rules.md":               prompts.GetRemappingRulesDescription,
	"get_entity_alert_rules.md":            prompts.GetEntityAlertRulesDescription,
	"get_entity_kpis.md":                   prompts.GetEntityKPIsDescription,
	"get_emerging_log_patterns.md":         prompts.GetEmergingLogPatternsDescription,
	"get_exceptions.md":                    prompts.GetExceptionsInstructions,
	"get_flamegraph.md":                    prompts.GetFlamegraphDescription,
	"get_log_attributes.md":                prompts.GetLogAttributesDescription,
	"get_log_services.md":                  prompts.GetLogServicesDescription,
	"get_log_attributes_for_pipeline.md":   prompts.GetLogAttributesForPipelineDescription,
	"get_log_patterns.md":                  prompts.GetLogPatternsDescription,
	"get_logs_base.md":                     prompts.GetLogsDescription,
	"get_related_logs.md":                  prompts.GetRelatedLogsDescription,
	"get_metric_status.md":                 prompts.GetMetricStatusDescription,
	"describe_metric.md":                   prompts.DescribeMetricDescription,
	"get_notification_channels.md":         prompts.GetNotificationChannelsDescription,
	"get_profile_services.md":              prompts.GetProfileServicesDescription,
	"get_profile_summary.md":               prompts.GetProfileSummaryDescription,
	"get_service_dependency_graph.md":      prompts.GetServiceDependencyGraphDetails,
	"get_service_environments.md":          prompts.GetServiceEnvironmentsDescription,
	"get_service_logs_base.md":             prompts.GetServiceLogsDescription,
	"get_service_operations_summary.md":    prompts.GetServiceOperationsSummaryDescription,
	"get_service_performance_details.md":   prompts.GetServicePerformanceDetails,
	"get_service_profile.md":               prompts.GetServiceProfileDescription,
	"get_service_summary.md":               prompts.GetServiceSummaryDescription,
	"get_service_traces.md":                prompts.GetServiceTracesDescription,
	"get_top_functions.md":                 prompts.GetTopFunctionsDescription,
	"get_trace_attribute_deviations.md":    prompts.GetTraceAttributeDeviationsDescription,
	"get_trace_attribute_values.md":        prompts.GetTraceAttributeValuesDescription,
	"get_trace_attributes.md":              prompts.GetTraceAttributesDescription,
	"get_trace_attributes_for_pipeline.md": prompts.GetTraceAttributesForPipelineDescription,
	"get_trace_waterfall.md":               prompts.GetTraceWaterfallDescription,
	"get_workspace_overview.md":            prompts.GetWorkspaceOverviewDescription,
	"get_resource_link.md":                 prompts.GetResourceLinkDescription,
	"get_traces_base.md":                   prompts.GetTracesDescription,
	"grafana_get_dashboard.md":             prompts.GrafanaGetDashboardDescription,
	"grafana_list_datasources.md":          prompts.GrafanaListDatasourcesDescription,
	"grafana_list_folder_dashboards.md":    prompts.GrafanaListFolderDashboardsDescription,
	"grafana_list_folders.md":              prompts.GrafanaListFoldersDescription,
	"grafana_search_dashboards.md":         prompts.GrafanaSearchDashboardsDescription,
	"list_dashboard_snapshots.md":          prompts.ListDashboardSnapshotsDescription,
	"get_loop.md":                          prompts.GetLoopDescription,
	"get_loop_run.md":                      prompts.GetLoopRunDescription,
	"get_loops_status.md":                  prompts.GetLoopsStatusDescription,
	"list_loop_templates.md":               prompts.ListLoopTemplatesDescription,
	"list_loops.md":                        prompts.ListLoopsDescription,
	"list_loop_runbooks.md":                prompts.ListLoopRunbooksDescription,
	"preview_loop.md":                      prompts.PreviewLoopDescription,
	"run_loop_runbook.md":                  prompts.RunLoopRunbookDescription,
	"run_loop.md":                          prompts.RunLoopDescription,
	"set_loop_lifecycle.md":                prompts.SetLoopLifecycleDescription,
	"update_loop.md":                       prompts.UpdateLoopDescription,
	"list_dashboards.md":                   prompts.ListDashboardsDescription,
	"list_datasources.md":                  prompts.ListDatasourcesDescription,
	"mute_alert_group.md":                  prompts.MuteAlertGroupDescription,
	"acknowledge_alert.md":                 prompts.AcknowledgeAlertDescription,
	"reassign_alert.md":                    prompts.ReassignAlertDescription,
	"create_notification_channel.md":       prompts.CreateNotificationChannelDescription,
	"attach_notification_channel.md":       prompts.AttachNotificationChannelDescription,
	"detach_notification_channel.md":       prompts.DetachNotificationChannelDescription,
	"delete_notification_channel.md":       prompts.DeleteNotificationChannelDescription,
	"patch_alert.md":                       prompts.PatchAlertDescription,
	"patch_dashboard.md":                   prompts.PatchDashboardDescription,
	"preview_dashboard.md":                 prompts.PreviewDashboardDescription,
	"prometheus_instant_query.md":          prompts.PromqlInstantQueryDetails,
	"prometheus_label_values.md":           prompts.PromqlLabelValuesQueryDetails,
	"prometheus_labels.md":                 prompts.PromqlLabelsQueryDetails,
	"prometheus_range_query_base.md":       prompts.PromqlRangeQueryDetails,
	"recommend_alert_config.md":            prompts.RecommendAlertConfigDescription,
	"send_feedback.md":                     prompts.SendFeedbackDescription,
	"set_dashboard_lock.md":                prompts.SetDashboardLockDescription,
	"update_alert.md":                      prompts.UpdateAlertDescription,
	"update_dashboard.md":                  prompts.UpdateDashboardDescription,
	"validate_alert_expression.md":         prompts.ValidateAlertExpressionDescription,
	"validate_dashboard.md":                prompts.ValidateDashboardDescription,
	"list_rum_applications.md":             prompts.ListRUMApplicationsDescription,
	"get_rum_summary.md":                   prompts.GetRUMSummaryDescription,
	"get_rum_errors.md":                    prompts.GetRUMErrorsDescription,
	"get_rum_setup.md":                     prompts.GetRUMSetupDescription,
	"get_rum_vitals_breakdown.md":          prompts.GetRUMVitalsBreakdownDescription,
	"search_rum_sessions.md":               prompts.SearchRUMSessionsDescription,
	"get_rum_session.md":                   prompts.GetRUMSessionDescription,
	"get_rum_network.md":                   prompts.GetRUMNetworkDescription,
	"list_exception_fix_candidates.md":     prompts.ListExceptionFixCandidatesDescription,
	"investigate_exception_case.md":        prompts.InvestigateExceptionCaseDescription,
	"preview_exception_fix.md":             prompts.PreviewExceptionFixDescription,
	"request_exception_fix_pr.md":          prompts.RequestExceptionFixPRDescription,
	"get_exception_fix_status.md":          prompts.GetExceptionFixStatusDescription,
	"cancel_exception_fix.md":              prompts.CancelExceptionFixDescription,
}

var simplePromptDescriptionFiles = map[string]bool{
	"create_alert.md":                 true,
	"delete_alert.md":                 true,
	"patch_alert.md":                  true,
	"patch_dashboard.md":              true,
	"recommend_alert_config.md":       true,
	"update_alert.md":                 true,
	"add_drop_rule.md":                true,
	"create_dashboard.md":             true,
	"delete_dashboard.md":             true,
	"delete_dashboard_snapshot.md":    true,
	"get_alert_evidence.md":           true,
	"get_dashboard.md":                true,
	"get_dashboard_snapshot.md":       true,
	"get_drop_rules.md":               true,
	"get_exception_fix_status.md":     true,
	"get_notification_channels.md":    true,
	"investigate_exception_case.md":   true,
	"list_dashboard_snapshots.md":     true,
	"list_dashboards.md":              true,
	"list_datasources.md":             true,
	"list_exception_fix_candidates.md": true,
	"preview_exception_fix.md":        true,
	"request_exception_fix_pr.md":     true,
	"update_dashboard.md":             true,
	"validate_dashboard.md":           true,
}

func TestPromptDescriptionFilesLoadCleanMarkdown(t *testing.T) {
	for name, body := range promptDescriptionFiles {
		t.Run(name, func(t *testing.T) {
			description := strings.TrimSpace(body)
			if description == "" {
				t.Fatal("embedded description is empty")
			}
			if strings.Contains(description, "{{") {
				t.Fatalf("embedded description contains unresolved template syntax: %q", snippet(description))
			}
			if strings.Contains(description, "<no value>") {
				t.Fatal("embedded description contains a rendered empty template value")
			}
			if !hasDescriptionStructure(name, description) {
				t.Fatalf("embedded description lacks markdown structure and is not an allowlisted simple description: %q", snippet(description))
			}
			base := genericBaseDescriptionForFile(name)
			if len(description) <= len(base) {
				t.Fatalf("embedded description length %d must be greater than generic base length %d", len(description), len(base))
			}
		})
	}
}

func TestPatchAlertDescriptionPreservesEOF(t *testing.T) {
	if strings.HasSuffix(prompts.PatchAlertDescription, "\n") {
		t.Fatal("patch_alert description gained a trailing newline")
	}
}

func TestRegionDescriptionFilesPreserveEOF(t *testing.T) {
	tests := map[string]bool{
		"get_log_patterns.md":               true,
		"get_service_traces.md":             true,
		"get_trace_attribute_deviations.md": true,
		"get_trace_waterfall.md":            true,
		"get_workspace_overview.md":         false,
		"validate_dashboard.md":             true,
	}
	for name, wantNewline := range tests {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile("descriptions/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.HasSuffix(string(raw), "\n"); got != wantNewline {
				t.Fatalf("trailing newline = %t, want %t", got, wantNewline)
			}
		})
	}
}

func TestGetLogPatternsDescriptionDoesNotCompeteWithGetLogs(t *testing.T) {
	if strings.Contains(prompts.GetLogPatternsDescription, "call this first") {
		t.Fatal("get_log_patterns description routes general log investigations away from get_logs")
	}
	if !strings.Contains(prompts.GetLogPatternsDescription, "Set `region` to match log discovery") {
		t.Fatal("get_log_patterns description must preserve cross-region discovery guidance")
	}
}

func TestServiceLogsRoutesOnlyUntargetedRequestsToPatternTools(t *testing.T) {
	for _, want := range []string{"Only when there is nothing to search for", "`get_log_patterns` (overview)", "`get_emerging_log_patterns` (new or changed)"} {
		if !strings.Contains(prompts.GetServiceLogsDescription, want) {
			t.Errorf("get_service_logs description missing %q", want)
		}
	}
}

// The direct-call wording was eval-measured (atd-001); agents otherwise detour
// through get_workspace_overview before index-wide attribute discovery.
func TestLogAttributesRoutesIndexWideDiscoveryDirectly(t *testing.T) {
	for _, want := range []string{
		"Call directly to list available log attributes",
		"skip `get_workspace_overview`",
		"`get_log_attributes_for_pipeline` scoped to ServiceName",
		"physical_index:<name> or rehydration_index:<name>",
		"get_service_profile.log_index_envs",
		"Never infer index environments from deployment.envs.",
	} {
		if !strings.Contains(prompts.GetLogAttributesDescription, want) {
			t.Errorf("get_log_attributes description missing %q", want)
		}
	}
}

func TestPromptDescriptionEmbedsMatchMarkdownFiles(t *testing.T) {
	for name, body := range promptDescriptionFiles {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile("descriptions/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if body != string(raw) {
				t.Fatal("embedded description does not match markdown file bytes")
			}
		})
	}
}

func TestPromptDescriptionRegistryMatchesDirectory(t *testing.T) {
	files, err := os.ReadDir("descriptions")
	if err != nil {
		t.Fatal(err)
	}

	want := make(map[string]bool)
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".md") {
			continue
		}
		want[file.Name()] = true
	}

	var missing []string
	for name := range want {
		if _, ok := promptDescriptionFiles[name]; !ok {
			missing = append(missing, name)
		}
	}
	var extra []string
	for name := range promptDescriptionFiles {
		if !want[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) != 0 {
		t.Errorf("description files missing from promptDescriptionFiles: %v", missing)
	}
	if len(extra) != 0 {
		t.Errorf("promptDescriptionFiles entries without matching markdown files: %v", extra)
	}
}

func hasDescriptionStructure(name, description string) bool {
	structuralMarkers := []string{
		"\n- ",
		"\n* ",
		"\n1. ",
		"## ",
		"`",
		"Parameters:",
		"Required parameters:",
		"Optional filters",
		"Examples:",
		"Response:",
		"Returns:",
	}
	for _, marker := range structuralMarkers {
		if strings.Contains(description, marker) {
			return true
		}
	}
	return simplePromptDescriptionFiles[name] &&
		strings.Count(description, ".") > 0 &&
		len(description) >= 40 &&
		len(strings.Fields(description)) >= 6
}

func genericBaseDescriptionForFile(name string) string {
	stem := strings.TrimSuffix(name, ".md")
	stem = strings.TrimSuffix(stem, "_base")
	words := strings.Split(stem, "_")
	if len(words) == 0 {
		return "."
	}
	words[0] = strings.ToUpper(words[0][:1]) + words[0][1:]
	return strings.Join(words, " ") + "."
}

func snippet(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= 120 {
		return s
	}
	return s[:120] + "..."
}

func TestGetLogsDescriptionCriticalRules(t *testing.T) {
	desc := prompts.GetLogsDescription
	if desc == "" {
		t.Fatal("GetLogsDescription is empty — embed directive missing")
	}
	checks := []struct {
		phrase string
		reason string
	}{
		{"window_aggregate", "must document time-bucketed counts"},
		{"window", "must document window key for window_aggregate"},
		{"function", "must document function key for window_aggregate"},
		{"\"function\":{\"$count\":[]},\"as\":\"count\",\"window\":[\"5\",\"minutes\"]", "must show a generic windowed count"},
		{"\"type\":\"window_aggregate\",\"function\":{\"$count\":[]}", "must include the required stage type in the windowed count example"},
		{"Ops: `$and`/`$or`/`$not`", "must retain a useful filter operator list"},
		{"`$containsWords` args `[field,word]` (e.g. `[\"Body\",\"timeout\"]`)", "must show the required field argument for body-word filters"},
		{"Pass JSON stages in `logjson_query`, never `pipeline`", "must name the get_logs argument rather than a generic pipeline key"},
		{"$neq", "must document existence idiom"},
		{"`$neq` (is not X; never `$not`+`$eq`)", "must route negated equality to $neq"},
		{"start_time_iso", "must document absolute time on tool args"},
		{"resources['last9.tenant']", "must document tenant scoping"},
		{"resources['deployment.environment']", "must document env scoping"},
		{"no `service_name` arg; filter ServiceName in query", "must place service scope in the get_logs pipeline"},
		{"last9://reference/logjson", "must point at the logjson resource"},
		{"Predicates: one standalone, many in `$and`", "must allow valid standalone predicates"},
		{"high→add filter, recount", "must repeat counts after narrowing broad filters"},
		{"community_member_id", "must document bare single-token field mistake"},
		{"attributes['key']", "must require attributes/resources wrapping"},
		{"Parse Body-derived fields before filtering, grouping, or aggregation, then reference labels as `attributes['key']`", "must parse Body fields first and say how to reference parsed labels"},
		{"`$quantile` is the general/default percentile operator", "must default to approximate percentile aggregation"},
		{"\"function\":{\"$quantile\":[0.99,\"attributes['latency_ms']\"]},\"as\":\"p99\",\"window\":[\"24\",\"hours\"]", "must show a complete day-wise percentile window"},
		{"\"type\":\"window_aggregate\",\"function\":{\"$quantile\":[0.99,\"attributes['latency_ms']\"]}", "must include the required stage type in the windowed percentile example"},
		{"Day-wise: ONE get_logs call over the full half-open range with one window_aggregate, NEVER one call per day; honor requested timezone.", "must require one timezone-aware full-range day-wise call"},
		{"Bucketed JSON Body ALWAYS: filter→parse→filter→window_aggregate", "must limit the window_aggregate rule to bucketed percentiles"},
		{"→parse→filter→aggregate.", "must keep aggregate as the path for unbucketed percentiles"},
		{"Never template/merge/recombine aggregated percentile rows", "must forbid client-side percentile reconstruction"},
		{"use the canonical anchored numeric `$regex` shown", "must require the deliberate canonical numeric allowlist"},
		{"excludes non-matching values; disclose that", "must disclose the numeric filter's effect"},
		{"Use a discovered normalized route", "must discover normalized route semantics before aggregation"},
		{"ANY→`$or`: `{\"$or\":[{\"$containsWords\":[\"Body\",\"a\"]},{\"$containsWords\":[\"Body\",\"b\"]}]}`", "must show the any-word shape: models copied the $and example"},
		{"response_time→`attributes['response_time']`", "must show how to reference a custom field"},
		{"Function args are arrays: `{\"$max\":[\"attributes['ms']\"]}`", "must show the function argument shape"},
		{"If `l9_result.partial=true`, preserve rows and disclose partial coverage", "must tie partial disclosure to result metadata"},
		{"Units: report source; never convert", "must prevent inferred latency units"},
		{"Only report returned P99 values; empty result→say unavailable and stop", "must prevent fallback counts from replacing an empty percentile result"},
		{"ALL→`$and`; ANY→`$or`", "must document all/any-word Body searches"},
		{"never `$icontainsWords`", "must avoid the slower case-insensitive word operator"},
		{"word/ID (even service-like)→`Body` `$containsWords`", "must search standalone identifiers, even service-like ones, as Body words"},
		{"`$contains` only for substrings", "must reserve the substring operator for true substrings"},
		{"Service known/findable→scope `ServiceName` + narrow window first", "must scope free-text searches by service and window first"},
		{"`$regex` (RE2: no lookaround)", "must state the accepted regexp flavor"},
		{"`community_member_id`→`attributes['key']`, `resource_attributes['key']`→`resources['key']`", "must show wrong→right field references"},
	}
	for _, c := range checks {
		if !strings.Contains(desc, c.phrase) {
			t.Errorf("GetLogsDescription missing %q: %s", c.phrase, c.reason)
		}
	}
	if strings.Contains(desc, "with `$contains`") {
		t.Error("GetLogsDescription must NOT recommend `$contains` for Body text; `$containsWords` is the Body word operator")
	}
	if strings.Contains(desc, "window_minutes") {
		t.Error("GetLogsDescription must NOT contain deprecated 'window_minutes' key")
	}
	if !strings.Contains(desc, `[{"type":"filter","query":{"$and":[{"$eq":["SeverityText","ERROR"]}]}}]`) {
		t.Error("GetLogsDescription must include its canonical JSON stage-array example")
	}
	// Models copy example filters literally: a ServiceName placeholder in the
	// canonical example pulled bare-ID lookups out of Body (lq-005).
	if strings.Contains(desc, `{"$eq":["ServiceName","svc"]}`) {
		t.Error("GetLogsDescription canonical example must not carry a ServiceName placeholder")
	}
}

// Each step of the pipeline order must be a real stage type: a bare "scope"
// step led models to invent {"type":"scope"} stages (lq-mf-005).
func TestGetLogsDescriptionOrderNamesOnlyStageTypes(t *testing.T) {
	stageTypes := map[string]bool{"filter": true, "parse": true, "aggregate": true, "window_aggregate": true}
	var order string
	for _, line := range strings.Split(prompts.GetLogsDescription, "\n") {
		if rest, ok := strings.CutPrefix(line, "**Order:**"); ok {
			// Cut at the sentence end, not any dot: a step may hold a dotted key like resources['k8s.ns'].
			order, _, _ = strings.Cut(rest, ". ")
		}
	}
	if order == "" {
		t.Fatal("GetLogsDescription has no **Order:** line")
	}
	for _, step := range strings.Split(order, "→") {
		// The stage is the leading word, so a trailing note or a sentence glued on without a space doesn't count.
		stage := strings.TrimSpace(step)
		if end := strings.IndexFunc(stage, func(r rune) bool { return r != '_' && (r < 'a' || r > 'z') }); end >= 0 {
			stage = stage[:end]
		}
		if !stageTypes[stage] {
			t.Errorf("**Order:** step %q is not a stage type (filter, parse, aggregate, window_aggregate)", strings.TrimSpace(step))
		}
	}
	// The post-parse filter→aggregate steps must say how parsed labels are referenced; without it models grouped by bare labels (lq-101).
	if want := `Stage types: only filter/parse/aggregate/window_aggregate; parsed labels: attributes['key'].`; !strings.Contains(prompts.GetLogsDescription, want) {
		t.Errorf("GetLogsDescription missing %q", want)
	}
}

func TestGetTracesDescriptionCriticalRules(t *testing.T) {
	desc := prompts.GetTracesDescription
	if desc == "" {
		t.Fatal("GetTracesDescription is empty — embed directive missing")
	}
	checks := []struct {
		phrase string
		reason string
	}{
		{"$regex", "must document pattern match operator"},
		{"NOT SQL", "must clarify tracejson_query is not SQL"},
		{"$neq", "must document existence idiom"},
		{"**Existence:** scalar/attrs: `$neq` `\"\"`; events: `$notnull`. No `$exists`.", "must steer scalar and attribute existence to $neq and events to $notnull"},
		{"aggregates", "must document aggregate key name"},
		{"groupby", "must document groupby key name"},
		{"resources['last9.tenant']", "must document tenant scoping"},
		{"`service.name`→`ServiceName`", "must map service.name to the canonical service field"},
		{"last9://reference/tracejson", "must point at the tracejson resource"},
		{"default **60**", "must document default lookback of 60 minutes"},
		{"Average/mean→`{\"function\":{\"$avg\":[\"Duration\"]}", "must use average aggregation for mean duration requests"},
		{"`$quantile` is the general/default percentile operator", "must default to approximate percentile aggregation"},
		{"Compute from raw spans; never average percentile samples", "must document non-composable percentile semantics"},
		{"`Duration` is numeric already; for `attributes[...]` percentiles, `$regex`-gate numeric values first", "must gate attribute values without gating Duration"},
		{"For calendar buckets, use explicit ISO bounds and time zone", "must make calendar boundaries explicit"},
		{"P99 `Duration` output remains nanoseconds", "must preserve Duration units"},
		{"`filter`|`parse`|`transform`|`aggregate`|`window_aggregate`", "must list valid stage types up front"},
		{"\"as\":[\"endpoint\"]", "must show transform as an array"},
		{`[{"type":"filter","query":{"$and":[{"$eq":["ServiceName","cart"]}]}},{"type":"transform",`, "must start a service-scoped transform pipeline with the service filter"},
		{"`\"groupby\":{\"attributes['endpoint']\":\"endpoint\"}`", "must group by the qualified transform output; a bare key is HTTP 400"},
		{"`$regex` (RE2: no lookaround)", "must state the accepted regexp flavor"},
		{"Percentile over the whole lookback (p95 latency, last hour) → ONE `aggregate` stage", "must steer lookback percentiles to a single aggregate"},
		{`{"type":"aggregate","aggregates":[{"function":{"$quantile":[0.95,"Duration"]},"as":"p95"}]}`, "must show a complete lookback percentile stage"},
		{"`window_aggregate` only when asked per time bucket / over time", "must reserve window_aggregate for bucketed series"},
	}
	for _, c := range checks {
		if !strings.Contains(desc, c.phrase) {
			t.Errorf("GetTracesDescription missing %q: %s", c.phrase, c.reason)
		}
	}
	if strings.Contains(desc, "analysis → aggregate/window_aggregate") {
		t.Error("GetTracesDescription must not offer aggregate and window_aggregate as interchangeable for analysis")
	}
	if !strings.Contains(desc, `[{"type":"filter","query":{"$and":[{"$eq":["StatusCode","STATUS_CODE_ERROR"]}]}}]`) {
		t.Error("GetTracesDescription must include its canonical JSON stage-array example")
	}
}

// Services record either http.status_code or http.response.status_code, so a
// hard-coded key silently returns zero rows for the other; agents must discover it.
func TestGetTracesDescriptionDiscoversHTTPStatusField(t *testing.T) {
	desc := prompts.GetTracesDescription
	if !strings.Contains(desc, "HTTP status key varies: `get_trace_attributes_for_pipeline`") {
		t.Error("GetTracesDescription must route HTTP status filters through scoped field discovery")
	}
	if strings.Contains(desc, "attributes['http.status_code']") {
		t.Error("GetTracesDescription must not hard-code one HTTP status key")
	}
}

// A transform output is a span attribute: grouping by its bare name is rejected with HTTP 400.
func TestTracejsonReferenceGroupsByQualifiedTransformOutput(t *testing.T) {
	want := "`\"groupby\":{\"attributes['endpoint']\":\"endpoint\"}`; a bare `endpoint` key fails"
	if !strings.Contains(prompts.TracejsonReference, want) {
		t.Errorf("TracejsonReference missing %q", want)
	}
}

func TestTraceQueryGuidanceDistinguishesSpansFromTraces(t *testing.T) {
	checks := map[string]string{
		"description": prompts.GetTracesDescription,
		"reference":   prompts.TracejsonReference,
	}
	for name, body := range checks {
		for _, phrase := range []string{
			"filter-only results contain one row per span",
			"deduplicate by `TraceId`",
			"fetch the complete trace with `get_service_traces`",
		} {
			if !strings.Contains(body, phrase) {
				t.Errorf("%s missing %q", name, phrase)
			}
		}
	}
}

func TestPrometheusQueryDescriptionsUseValidPercentileSources(t *testing.T) {
	for name, desc := range map[string]string{
		"instant": prompts.PromqlInstantQueryDetails,
		"range":   prompts.PromqlRangeQueryDetails,
	} {
		for _, phrase := range []string{
			"Percentiles are not composable: never average precomputed percentile series",
			"suitable Prometheus histogram buckets",
			"histogram_quantile(..., rate(...)) or histogram_quantile(..., increase(...))",
			"Otherwise use get_logs/get_traces to aggregate raw values",
			"recorded window exactly matches the requested window",
		} {
			if !strings.Contains(desc, phrase) {
				t.Errorf("%s Prometheus description missing %q", name, phrase)
			}
		}
	}
}

func TestPercentileReferenceManualsMatchToolDescriptions(t *testing.T) {
	checks := map[string]struct {
		body    string
		phrases []string
	}{
		"logjson": {
			body: prompts.LogjsonReference,
			phrases: []string{
				"`$quantile` is the general/default percentile operator",
				"Day-wise: exactly ONE get_logs call over the full half-open start_time_iso/end_time_iso range with one window_aggregate; NEVER one call per day; honor requested timezone.",
				"Never template, merge, or recombine already-aggregated percentile rows",
				"For `attributes[...]` or `resources[...]`",
				"use the canonical anchored numeric `$regex` shown below",
				"Equivalent exotic regex forms are deliberately rejected",
				"excludes non-matching values from percentile calculations; disclose that exclusion in the answer",
				`{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]`,
				"Discover and use a normalized route field before aggregation",
				"group or aggregate exact raw URI values individually",
				"never normalize or merge URI variants afterward",
				"When `l9_result.partial=true`, preserve returned rows and explicitly disclose partial coverage",
				"never infer or convert units",
				`"function": {"$quantile": [0.99, "attributes['latency_ms']"]}`,
				`"window": ["24", "hours"]`,
			},
		},
		"tracejson": {
			body: prompts.TracejsonReference,
			phrases: []string{
				"`$quantile` is the general/default percentile operator",
				"Top-level `Duration` is already numeric and is measured in nanoseconds",
				"canonical numeric `$regex` `^[0-9]+(?:\\\\.[0-9]+)?$`; it excludes non-matching values from percentile calculations, so disclose that exclusion in the answer",
				"do not add this numeric gate for `Duration`",
				`{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["5","minutes"]`,
				`"function": {"$quantile": [0.99, "Duration"]}`,
				`"window": ["24", "hours"]`,
			},
		},
		"metrics": {
			body: prompts.MetricsReference,
			phrases: []string{
				"Percentiles are not composable: never average precomputed percentile series",
				"`histogram_quantile(..., rate(...))` or `histogram_quantile(..., increase(...))`",
				"Otherwise use `get_logs` or `get_traces` to aggregate the raw distribution",
			},
		},
	}
	for name, check := range checks {
		for _, phrase := range check.phrases {
			if !strings.Contains(check.body, phrase) {
				t.Errorf("%s reference missing %q", name, phrase)
			}
		}
	}
}

func TestFilterOperatorGuidancePreserved(t *testing.T) {
	for name, body := range map[string]string{
		"get_logs":  prompts.GetLogsDescription,
		"logjson":   prompts.LogjsonReference,
		"tracejson": prompts.TracejsonReference,
	} {
		for _, operator := range []string{"$and", "$or", "$not", "$eq", "$neq", "$regex"} {
			if !strings.Contains(body, operator) {
				t.Errorf("%s filter guidance missing %s", name, operator)
			}
		}
	}
	for name, body := range map[string]string{"get_logs": prompts.GetLogsDescription, "logjson": prompts.LogjsonReference} {
		if !strings.Contains(body, "$containsWords") {
			t.Errorf("%s Body-search guidance missing $containsWords", name)
		}
	}
}

func TestGetServiceLogsDescriptionCriticalRules(t *testing.T) {
	desc := prompts.GetServiceLogsDescription
	if desc == "" {
		t.Fatal("GetServiceLogsDescription is empty — embed directive missing")
	}
	checks := []struct {
		phrase string
		reason string
	}{
		{"get_logs", "must tell model to prefer get_logs for structured attribute queries"},
		{"get_log_attributes", "must tell model to check attributes before body_filters"},
		{"body_filters", "must explicitly label body_filters as last resort"},
		{"last9://reference/service_logs", "must point at the service_logs resource"},
		{"multiple HTTP statuses in one `$or`", "must direct multiple status alternatives to get_logs"},
		{"Pass one `http_status_code` (`500`; one call per code)", "must stop agents passing several codes in one argument"},
		{"Keep every filter given: \"method POST, status 500\" needs `http_status_code` and `attribute_filters`", "must stop agents dropping the method filter next to a status code"},
	}
	for _, c := range checks {
		if !strings.Contains(desc, c.phrase) {
			t.Errorf("GetServiceLogsDescription missing %q: %s", c.phrase, c.reason)
		}
	}
}

func TestGetServiceLogsExceptionRoutingIsConcise(t *testing.T) {
	desc := prompts.GetServiceLogsDescription
	for _, phrase := range []string{
		"client-side exception symptoms",
		"JSON Body",
		"SeverityText is empty",
		"filter ERROR/FATAL/CRITICAL",
		"aggregate",
	} {
		if !strings.Contains(desc, phrase) {
			t.Errorf("get_service_logs exception route missing %q", phrase)
		}
	}
	if got := strings.Count(desc, "`get_exceptions`"); got != 1 {
		t.Errorf("get_service_logs mentions get_exceptions %d times, want one complete route", got)
	}
}

func TestDescriptionEvalRegressionGuidance(t *testing.T) {
	checks := []struct {
		name        string
		description string
		phrases     []string
	}{
		{
			name:        "deployment identity",
			description: prompts.AnalyzeChangeImpactDescription,
			phrases:     []string{"call `get_change_events` first", "match the deployment by time", "Never combine forms"},
		},
		{
			name:        "latency spike evidence",
			description: prompts.GetServicePerformanceDetails,
			phrases:     []string{"For a latency spike", "requested percentile in `response_times`", "full requested window", "p99", "halves", "Call `get_service_profile` first"},
		},
		{
			name:        "recovery versus a spike within one window",
			description: prompts.GetAPMServiceDeviationsDescription,
			phrases:     []string{"Latency spike within one window: `get_service_performance_details`", "returned windows and limitations, then stop", "p99 or halves of one window: `get_service_performance_details`"},
		},
		{
			name:        "get_service_logs last-N raw mode",
			description: prompts.GetServiceLogsDescription,
			phrases:     []string{"last/first N lines", "`response_mode: \"raw\"` with `limit: N`"},
		},
		{
			name:        "patch_alert weekday names",
			description: prompts.PatchAlertDescription,
			phrases:     []string{`"weekdays":["mon","tue","wed","thu","fri"]`, "Numeric weekdays are rejected"},
		},
		{
			name:        "get_logs percentile service scope",
			description: prompts.GetLogsDescription,
			phrases:     []string{"filter (`ServiceName` if a service is named, env/tenant)→parse", "Filter `ServiceName`, parse, then use the canonical anchored numeric"},
		},
		{
			name:        "get_exceptions first for a named service",
			description: prompts.GetExceptionsInstructions,
			phrases:     []string{"Call first, even for a named service/type."},
		},
		{
			name:        "get_service_operations_summary latency ranking omits limit",
			description: prompts.GetServiceOperationsSummaryDescription,
			phrases:     []string{"Slowest by latency (p95/p99): ALWAYS omit `limit`", "descending locally, then take the requested count", "Busiest by throughput: pass `limit: N`"},
		},
	}

	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			for _, phrase := range check.phrases {
				if !strings.Contains(check.description, phrase) {
					t.Errorf("description missing %q", phrase)
				}
			}
		})
	}
}

func TestRawLogDescriptionsReserveRawForExactText(t *testing.T) {
	if !strings.Contains(prompts.GetLogsDescription, "`raw` only for exact text") {
		t.Error("get_logs description must reserve raw mode for exact text")
	}
	if strings.Contains(prompts.GetServiceLogsDescription, "only for exact text") {
		t.Error("get_service_logs description must not contradict first/last-N raw-mode guidance")
	}
}

func TestLogPatternDescriptionsCriticalRules(t *testing.T) {
	descriptions := map[string]string{
		"get_log_patterns":          prompts.GetLogPatternsDescription,
		"get_emerging_log_patterns": prompts.ServiceLogsReference,
	}
	checks := []struct {
		phrase string
		reason string
	}{
		{"empty", "must say an empty result is a valid answer"},
		{"Do not invent", "must forbid manufacturing findings"},
		{"sample_size", "must say counts are within a bounded sample"},
		{"logs_truncated", "must say a truncated search's total is not complete"},
		{"Failed search chunks return a tool error", "must say an incomplete search fails rather than reading as fewer patterns"},
		{"A truncated or capped search still returns", "must say truncation is a success flagged by sample_limit_reached, not a failure"},
		{"cut at 500 char", "must say templates and samples are cut, so a cut template is not read as the whole message"},
	}
	for name, desc := range descriptions {
		for _, c := range checks {
			if !strings.Contains(desc, c.phrase) {
				t.Errorf("%s description missing %q: %s", name, c.phrase, c.reason)
			}
		}
		if strings.Contains(desc, "Parameters:") {
			t.Errorf("%s description carries a parameter catalog; per-argument docs belong on the input schema", name)
		}
		if strings.Contains(desc, "not a partial") {
			t.Errorf("%s description says incomplete searches never return partial results, but truncated ones do", name)
		}
	}
	if !strings.Contains(prompts.GetLogPatternsDescription, "An empty `patterns` list with `sample_limit_reached` true is not proof of an empty window") {
		t.Error("get_log_patterns must say an empty but capped sample may have missed matching lines")
	}
	if !strings.Contains(prompts.GetLogPatternsDescription, "the sample holds only the window's newest lines") {
		t.Error("get_log_patterns must say a capped sample (and its first_seen) covers only the newest lines")
	}
	if !strings.Contains(prompts.ServiceLogsReference, "`below_min_count_patterns`: templates that changed") {
		t.Error("get_emerging_log_patterns must keep changes below min_count apart from unchanged templates")
	}
	if !strings.Contains(prompts.ServiceLogsReference, "not that the windows are unchanged") ||
		strings.Contains(prompts.ServiceLogsReference, "Report that there is no log novelty") {
		t.Error("get_emerging_log_patterns must say an empty result rules out only changes above both thresholds")
	}
	if !strings.Contains(prompts.ServiceLogsReference, "new means absent from the baseline sample") ||
		!strings.Contains(prompts.ServiceLogsReference, "disappeared means absent from the current sample") {
		t.Error("get_emerging_log_patterns must tie sampled absence to the window used by each classification")
	}
	if !strings.Contains(prompts.ServiceLogsReference, "increased/decreased describe sample share, not event rate") {
		t.Error("get_emerging_log_patterns must say share_of_sample changes are composition, not rate")
	}
	for _, phrase := range []string{
		"`current` and `baseline` windows",
		"`ratio`",
		"ordered new, increased, decreased, disappeared",
		"`note` when the baseline sample is empty",
	} {
		if !strings.Contains(prompts.ServiceLogsReference, phrase) {
			t.Errorf("get_emerging_log_patterns reference missing output contract %q", phrase)
		}
	}
	if !strings.Contains(prompts.ServiceLogsReference, "```\n\n## Emerging log patterns") {
		t.Error("Emerging log patterns heading must be separated from the preceding code fence")
	}
}

// Routing between log tools stays inline: agents that must open a reference
// to learn when to call a tool skip it and guess filters instead.
func TestEmergingLogPatternsDescriptionKeepsInlineRouting(t *testing.T) {
	for _, phrase := range []string{
		"Use it first in triage instead of paging raw lines with `get_service_logs` or `get_logs`",
		"read raw lines only to drill into a template",
		"For one window, use `get_log_patterns`",
		"Do not invent patterns, counts or causes",
		"last9://reference/service_logs",
	} {
		if !strings.Contains(prompts.GetEmergingLogPatternsDescription, phrase) {
			t.Errorf("get_emerging_log_patterns description missing %q", phrase)
		}
	}
}

// The API rejects expression_args keys other than the bound KPI's own name.
func TestAlertRuleDescriptionsRequireKPINames(t *testing.T) {
	for name, desc := range map[string]string{
		"create_alert":              prompts.CreateAlertDescription,
		"update_alert":              prompts.UpdateAlertDescription,
		"validate_alert_expression": prompts.ValidateAlertExpressionDescription,
	} {
		if !strings.Contains(desc, "exact name") {
			t.Errorf("%s does not require each indicator to use its KPI's exact name", name)
		}
	}
	if strings.Contains(prompts.ValidateAlertExpressionDescription, "x, y, z") {
		t.Error("validate_alert_expression still suggests placeholder indicator names")
	}
	if !strings.Contains(prompts.ValidateAlertExpressionDescription, "Write names with spaces, dots or dashes as-is") {
		t.Error("validate_alert_expression does not say spaced KPI names are written as-is")
	}
}

// The API accepts any work-domain address, not only the org's own domain.
func TestCreateNotificationChannelDescriptionStatesEmailDomains(t *testing.T) {
	desc := prompts.CreateNotificationChannelDescription
	if strings.Contains(desc, "org-domain") || !strings.Contains(desc, "rejects personal-provider addresses") {
		t.Errorf("create_notification_channel misstates which email addresses are accepted: %s", desc)
	}
}

// Delivery joins each attachment to its channel's send_resolved; the attachment row's own
// column is a default nothing reads.
func TestGetNotificationChannelsDescriptionPointsSendResolvedAtChannel(t *testing.T) {
	if !strings.Contains(prompts.GetNotificationChannelsDescription, "resolve notifications follow the channel's own send_resolved") {
		t.Error("get_notification_channels does not say attachment rows' send_resolved is not what delivery uses")
	}
}

// create_alert_from_chart rejects a negative threshold before calling the API.
func TestCreateAlertFromChartDescriptionStatesThresholdFloor(t *testing.T) {
	if !strings.Contains(prompts.CreateAlertFromChartDescription, "must be 0 or more") {
		t.Error("create_alert_from_chart does not say threshold must be 0 or more")
	}
}

func TestCreateAlertFromChartDescriptionWarnsWhenDisablingFails(t *testing.T) {
	desc := prompts.CreateAlertFromChartDescription
	for _, phrase := range []string{"If disabling fails", "rule id", "may be live"} {
		if !strings.Contains(desc, phrase) {
			t.Errorf("create_alert_from_chart does not preserve the failed-disable warning %q", phrase)
		}
	}
}

// create_alert_from_chart creates disabled drafts, so describe_alert_chart must not promise live rules.
func TestDescribeAlertChartDescriptionSaysChartRulesAreDrafts(t *testing.T) {
	desc := prompts.DescribeAlertChartDescription
	if strings.Contains(desc, "fire immediately") {
		t.Error("describe_alert_chart still says chart-derived rules fire immediately")
	}
	if !strings.Contains(desc, "are created disabled as drafts, like a rule bound to an alert-group KPI") {
		t.Error("describe_alert_chart does not say chart-derived rules are created disabled")
	}
}

// The feedback scrubber matches labeled secrets, JWTs and emails only, so the description must
// not promise that every credential is redacted.
func TestSendFeedbackDescriptionStatesRedactionLimits(t *testing.T) {
	desc := prompts.SendFeedbackDescription
	if strings.Contains(desc, "Credentials and email addresses are also redacted") {
		t.Error("send_feedback promises that every credential is redacted")
	}
	if !strings.Contains(desc, "Labeled secrets, JWTs and emails are redacted; bare keys are not.") {
		t.Error("send_feedback does not say which values are redacted and that bare keys are not")
	}
}

// Write tools return their UI link in _meta, which many clients do not show the model.
func TestDescriptionsSayWhereTheLinkIs(t *testing.T) {
	for file, desc := range promptDescriptionFiles {
		for _, promise := range []string{"a link to Alerting", "a link to notification channels"} {
			if strings.Contains(desc, promise) && !strings.Contains(desc, promise+" in the result's _meta.reference_url") {
				t.Errorf("%s promises %q without saying it is in _meta.reference_url", file, promise)
			}
		}
	}
}

// Redaction is server-side and per org; an agent that works around it leaks what the
// org chose to hide.
func TestGetTraceWaterfallDescriptionSendsRedactionToAnAdmin(t *testing.T) {
	for _, phrase := range []string{
		"redacted on the server under a per-org policy",
		"ask an org admin to adjust the policy rather than working around it",
		"span list truncated to satisfy trace-evidence-sanitizer/v1 serialized-byte limit",
	} {
		if !strings.Contains(prompts.GetTraceWaterfallDescription, phrase) {
			t.Errorf("get_trace_waterfall description lacks %q", phrase)
		}
	}
}

func TestCreateAlertDescriptionStatesDuplicateNameRefusal(t *testing.T) {
	if !strings.Contains(prompts.CreateAlertDescription, "already uses (case-insensitive) is refused") {
		t.Error("create_alert does not say a duplicate rule_name is refused")
	}
}

// A Discover-chart request that pastes PromQL must stay on create_alert_from_chart
// (no query parameter) instead of rebuilding the chart via create_alert/create_kpi.
func TestDiscoverChartAlertsStayOnCatalogPath(t *testing.T) {
	if i := strings.Index(prompts.CreateAlertDescription, "Not for Discover charts"); i < 0 || i > 200 {
		t.Error("create_alert must refuse Discover charts near the start, not only at the end")
	}
	if !strings.Contains(prompts.CreateAlertFromChartDescription, "There is no query, PromQL or expression parameter") {
		t.Error("create_alert_from_chart must say it has no custom-query parameter")
	}
	if !strings.Contains(prompts.CreateAlertFromChartDescription, "never call create_alert, create_kpi, get_entity_kpis") {
		t.Error("create_alert_from_chart must say not to fall through to create_alert/create_kpi")
	}
	if !strings.Contains(prompts.CreateKPIDescription, "Never use a Discover chart's eval_query") {
		t.Error("create_kpi must refuse Discover-chart queries")
	}
	if !strings.Contains(prompts.GetEntityKPIsDescription, "If the user asked to alert on a Discover chart") {
		t.Error("get_entity_kpis must not send Discover-chart alerts down the KPI path")
	}
	if !strings.Contains(prompts.DescribeAlertChartDescription, "eval_query is informational") {
		t.Error("describe_alert_chart must not treat eval_query as create input")
	}
	if !strings.Contains(prompts.DescribeAlertChartDescription, "pasted PromQL is not a reason to leave this path") {
		t.Error("describe_alert_chart must keep pasted PromQL on create_alert_from_chart")
	}
	if !strings.Contains(prompts.ValidateAlertExpressionDescription, "Not for Discover charts") {
		t.Error("validate_alert_expression must refuse Discover-chart PromQL")
	}
	if !strings.Contains(prompts.RecommendAlertConfigDescription, "For a Discover chart, skip this tool") {
		t.Error("recommend_alert_config must skip Discover-chart authoring")
	}
}

func TestDeleteAlertStopsForConfirmation(t *testing.T) {
	const stop = "Without explicit deletion confirmation, call get_alert_config only, explain the impact and STOP."
	if !strings.Contains(prompts.DeleteAlertDescription, stop) {
		t.Error("delete_alert must stop after inspection until the user confirms deletion")
	}
}

// Cleanup and bulk removals must stay on resources an MCP agent created unless the user
// names one; each tool must also say where the marker is listed.
func TestRemovalDescriptionsScopeCleanupToMarkedResources(t *testing.T) {
	for name, tc := range map[string]struct{ desc, listing string }{
		"delete_alert":                {prompts.DeleteAlertDescription, "get_entity_alert_rules"},
		"delete_notification_channel": {prompts.DeleteNotificationChannelDescription, "get_notification_channels scope=channels"},
		"detach_notification_channel": {prompts.DetachNotificationChannelDescription, "get_notification_channels scope=attached"},
	} {
		for _, phrase := range []string{
			"clean up",
			"whose created_via is last9-mcp",
			"shown by " + tc.listing,
			"only when the user names that specific",
			"explicitly says to include ones created elsewhere",
		} {
			if !strings.Contains(tc.desc, phrase) {
				t.Errorf("%s missing cleanup-scope wording %q", name, phrase)
			}
		}
	}
}

// Models sent channel_id as "42", which the schema rejects, once get_entity_alert_rules listed
// created_via; eval alc-022 recovered with exactly this wording, so pin it, not a paraphrase.
func TestRemovalDescriptionsStateIntegerIDBeforeCleanupScope(t *testing.T) {
	for name, tc := range map[string]struct{ desc, param string }{
		"delete_notification_channel": {prompts.DeleteNotificationChannelDescription, "channel_id (required, an integer such as 42)"},
		"detach_notification_channel": {prompts.DetachNotificationChannelDescription, "attachment_id (required, an integer such as 42)"},
	} {
		param, cleanup := strings.Index(tc.desc, tc.param), strings.Index(tc.desc, "To clean up")
		if param < 0 {
			t.Errorf("%s does not state %q", name, tc.param)
			continue
		}
		if cleanup >= 0 && cleanup < param {
			t.Errorf("%s puts cleanup scope before its id parameter", name)
		}
	}
}

// delete_alert points at this listing for the marker, so name the label it prints.
func TestEntityAlertRulesDescriptionNamesCreatedViaLabel(t *testing.T) {
	if !strings.Contains(prompts.GetEntityAlertRulesDescription, `"Created Via:"`) {
		t.Error(`get_entity_alert_rules does not name its "Created Via:" output line`)
	}
}

func TestReferenceManualsEmbedded(t *testing.T) {
	for name, body := range map[string]string{
		"logjson":      prompts.LogjsonReference,
		"tracejson":    prompts.TracejsonReference,
		"service_logs": prompts.ServiceLogsReference,
		"metrics":      prompts.MetricsReference,
		"alerting":     prompts.AlertingReference,
		"tool_recipes": prompts.ToolRecipesReference,
	} {
		if len(body) < 1000 {
			t.Errorf("%s reference too short (%d chars) — embed may be wrong", name, len(body))
		}
	}
}

func TestAPMServiceDeviationsDescription(t *testing.T) {
	description := strings.ToLower(prompts.GetAPMServiceDeviationsDescription)
	checks := []struct {
		phrase string
		reason string
	}{
		{"equal-duration baseline", "must describe comparative rather than snapshot behavior"},
		{"get_service_summary", "must disambiguate one-window snapshots"},
		{"call this tool first and by itself", "must prevent speculative parallel investigation"},
		{"do not call `get_service_profile` first", "must route known-service comparisons directly"},
		{"do not batch speculative corroboration", "must require inspecting the comparison before follow-ups"},
		{"service_name", "must explain fleet and service scope"},
		{"environments remain separate", "must prevent merged environment conclusions"},
		{"server-request workloads", "must state the V1 workload boundary"},
		{"unsupported_workload_shape", "must name the unsupported workload outcome"},
		{"datasource", "must document datasource selection"},
		{"baseline_start_time_iso", "must document explicit baseline windows"},
		{"max_services", "must document fleet result bounds"},
		{"max_operations", "must document operation result bounds"},
		{"regressions", "must describe regression results"},
		{"improvements", "must describe improvement results"},
		{"stable", "must describe stable results"},
		{"evidence quality", "must describe categorical evidence quality"},
		{"operation_apdex_reconciliations", "must explain request-weighted operation evidence"},
		{"unexplained_delta", "must preserve incomplete operation coverage as an explicit residual"},
		{"reported coverage", "must prevent treating partial operation evidence as complete"},
		{"does not establish contribution, attribution, cause, or root cause", "must prevent causal overclaiming"},
	}
	for _, check := range checks {
		if !strings.Contains(description, check.phrase) {
			t.Errorf("description missing %q: %s", check.phrase, check.reason)
		}
	}
	if strings.Contains(description, "`get_service_profile` (first)") {
		t.Error("Pairs well with must not send comparisons to get_service_profile first; routing says to skip it")
	}
}

func TestServiceProfileDescriptionSkipsSpecializedTools(t *testing.T) {
	description := strings.ToLower(prompts.GetServiceProfileDescription)
	for _, phrase := range []string{
		"skip it when a specialized tool directly answers",
		"get_apm_service_deviations` for equal-window comparisons",
		"dashboard tools for dashboard changes",
	} {
		if !strings.Contains(description, phrase) {
			t.Errorf("service profile description missing routing exception %q", phrase)
		}
	}
}

func TestAPMServiceDeviationsDescriptionDefaultsAndPartialResults(t *testing.T) {
	description := strings.ToLower(prompts.GetAPMServiceDeviationsDescription)
	for _, phrase := range []string{
		"max_services` and `max_operations` each default to 10 and cannot exceed 10",
		"partial_errors",
		"successful evidence remains usable",
		"explicitly qualify conclusions",
		"state the returned evidence quality or limitations",
		"stable`, `no_data`, and `unsupported_workload_shape` as terminal",
		"do not automatically call follow-up tools",
		"all metric queries fail, the tool returns an error",
	} {
		if !strings.Contains(description, phrase) {
			t.Errorf("description missing exact contract wording %q", phrase)
		}
	}
}

func TestWriteToolDescriptionSteerability(t *testing.T) {
	create := prompts.CreateDashboardDescription
	update := prompts.UpdateDashboardDescription
	if create == "" || update == "" {
		t.Fatal("dashboard write descriptions empty — embed missing")
	}
	for _, c := range []struct {
		phrase string
		reason string
	}{
		{"net-new", "must name net-new write intent"},
		{"If the user gives a panel count, `panels` has exactly that many.", "must not add panels beyond a requested count"},
		{"Create once", "must say create once"},
		{"update_dashboard", "must name the refine tool"},
		{"do not call create_dashboard again", "must forbid same-turn re-create"},
		{"dashboard.id", "must keep the returned id"},
		{"- Refine targeted panels: `patch_dashboard`", "must route targeted refinements explicitly"},
		{"last9://reference/tool_recipes", "must point at the lifecycle recipe"},
		{"`layout: {x, y, w, h}`", "must document the API panel layout shape"},
		{"`legend: {type, value}`", "must document the API query legend shape"},
		{"When the user provides only a name, use `panels: []`", "must avoid inventing metrics for a name-only dashboard"},
		{"Do not use `gridPos` or a panel-level `type`", "must rule out the rejected legacy panel shape"},
		{"grouping by service or environment does not replace the window", "must keep groupby from standing in for the timeslice"},
	} {
		if !strings.Contains(create, c.phrase) {
			t.Errorf("CreateDashboardDescription missing %q: %s", c.phrase, c.reason)
		}
	}
	// The description sits near its byte budget; state the log_json window rule once.
	if n := strings.Count(create, "For `log_json` line, timeseries, or bar panels"); n != 1 {
		t.Errorf("CreateDashboardDescription states the log_json window rule %d times, want 1", n)
	}
	for _, c := range []struct {
		phrase string
		reason string
	}{
		{"only to restructure most of a dashboard", "full replacement is for restructuring, not single-panel edits"},
		{"- Add, edit, remove or move individual panels: `patch_dashboard`", "must route individual panel edits to patch_dashboard"},
		{"existing dashboard id", "must pass the known id"},
		{"do not call create_dashboard", "must not create-for-refine"},
		{"full replacement", "must state PUT is a full replacement"},
		{"same panel/query shape as create_dashboard", "must retain create's required dashboard payload shape"},
	} {
		if !strings.Contains(update, c.phrase) {
			t.Errorf("UpdateDashboardDescription missing %q: %s", c.phrase, c.reason)
		}
	}
	// A model reading either description first must not be sent to full replacement for a
	// one-panel change.
	if strings.Contains(update, "Prefer this tool") {
		t.Error("UpdateDashboardDescription must not prefer full replacement for panel changes")
	}
	if strings.Contains(create, "call update_dashboard for any panel") {
		t.Error("CreateDashboardDescription must not send every panel change to update_dashboard")
	}
	for _, phrase := range []string{
		"- Refine targeted panels: `patch_dashboard`",
		"- `patch_dashboard` (edit panels by the returned id)",
	} {
		if !strings.Contains(create, phrase) {
			t.Errorf("CreateDashboardDescription missing route %q", phrase)
		}
	}
	// Any mention outside the timeout-recovery sentence, not three exact phrasings a reword
	// would slip past.
	if strings.Contains(strings.Replace(create, createRetrySentence("list_dashboards"), "", 1), "list_dashboards") {
		t.Error("CreateDashboardDescription must not require list_dashboards before create")
	}
}

var templateIndicatorKey = regexp.MustCompile(`"([^"]+)": \{"id":`)

func TestAlertingReferenceCoversAuthoringContract(t *testing.T) {
	for _, phrase := range []string{
		"adaptive_std_cmp(<primary_indicator>, <sensitivity>, <window>)",
		"One to three distinct indicator names",
		"There is **no `for:` clause**",
		`"count_true(result) >= <bad_minutes>"` + "` with `eval_window: <total_minutes>`",
		"**required**, minutes, 0-60",
		"default `expr > 0`",
		"default `count_true(result) >= 1`",
		"The KPI `unit` is a label",
		"**inner metric expression**",
		"`invalid indicator details for <name>`",
		"`missing indicator details for <name>`",
		"`expression yields 0 timeseries`",
		"If validation of an expression with two or more indicators returns `data source client not in context`",
		"It does **not** check `condition`, `alert_condition`, `eval_window`",
		"### Latency", "### Error rate", "### Saturation",
		"## Alert from a dashboard panel",
		"only after the user explicitly confirms",
		"must be the exact name of the KPI it binds",
		"2x `eval_window` minutes",
		"event-style metrics",
		"`or vector(0)`",
		"about 11 minutes",
		"`patch_alert` cannot change no-data behavior",
		"refuses the write when the rule is missing or belongs to another group",
		"Viewer-role users may change only `mute_until` on its own",
		"All other patches require editor access",
		"An entity-level snooze can prevent rule-level mute changes",
		"Start and end times must differ",
		"an end before the start means the next day",
		"Read the change back with `get_entity_alert_rules`",
		"The whole recurring schedule is replaced",
		"pauses the schedule but keeps its windows stored",
	} {
		if !strings.Contains(prompts.AlertingReference, phrase) {
			t.Errorf("alerting reference missing %q", phrase)
		}
	}
	if strings.Contains(prompts.AlertingReference, "currently fails with `data source client not in context`") {
		t.Error("alerting reference must not describe an unverified validator failure as current behavior")
	}
	if strings.Contains(prompts.AlertingReference, "need not equal the KPI's own name") {
		t.Error("alerting reference says indicator names need not match KPI names; create_alert rejects that")
	}
	// Each template section must show both a static and an adaptive rule.
	for _, section := range strings.Split(strings.SplitN(prompts.AlertingReference, "## Templates", 2)[1], "\n### ")[1:] {
		title := strings.SplitN(section, "\n", 2)[0]
		if title == "Saturation" {
			section = strings.SplitN(section, "\n## ", 2)[0]
		}
		if !strings.Contains(section, `"condition": "expr >`) || !strings.Contains(section, `"expression": "adaptive_std_cmp(`) {
			t.Errorf("template %q must show a static and an adaptive rule", title)
		}
		// create_alert rejects expression_args keys that are not the bound KPI's name.
		for _, key := range templateIndicatorKey.FindAllStringSubmatch(section, -1) {
			if !strings.Contains(section, "KPI `"+key[1]+"`") {
				t.Errorf("template %q binds indicator %q without declaring a KPI of that name", title, key[1])
			}
		}
	}
}

func TestCreateAlertDescriptionKeepsNoDataTimerContract(t *testing.T) {
	for _, phrase := range []string{
		"after 2x `eval_window` minutes",
		"never reported since the rule was enabled",
		"timer starts when it is enabled",
		"event-style metrics",
		"`or vector(0)`",
		"about 11 minutes",
	} {
		if !strings.Contains(prompts.CreateAlertDescription, phrase) {
			t.Errorf("create_alert description missing %q", phrase)
		}
	}
}

func TestUpdateDashboardDescriptionKeepsWriteGuards(t *testing.T) {
	for _, phrase := range []string{
		"Readonly system dashboards return an error",
		"dashboard is locked",
		"created_by",
		"set_dashboard_lock",
	} {
		if !strings.Contains(prompts.UpdateDashboardDescription, phrase) {
			t.Errorf("update_dashboard description missing %q", phrase)
		}
	}
}

func TestAlertToolDescriptionsPointAtAlertingReference(t *testing.T) {
	for name, body := range map[string]string{
		"create_alert":              prompts.CreateAlertDescription,
		"update_alert":              prompts.UpdateAlertDescription,
		"validate_alert_expression": prompts.ValidateAlertExpressionDescription,
		"recommend_alert_config":    prompts.RecommendAlertConfigDescription,
		"get_entity_kpis":           prompts.GetEntityKPIsDescription,
		"create_kpi":                prompts.CreateKPIDescription,
		"create_alert_group":        prompts.CreateAlertGroupDescription,
	} {
		if !strings.Contains(body, "last9://reference/alerting") {
			t.Errorf("%s description must point at last9://reference/alerting", name)
		}
	}
	if !strings.Contains(prompts.ValidateAlertExpressionDescription, "get_entity_kpis") {
		t.Error("validate_alert_expression must send agents to get_entity_kpis for KPI ids")
	}
}

// Dashboard descriptions only point at the alerting manual: the eval bisect on
// #336 showed any KPI -> alert chain in them makes the model skip
// update_dashboard (dash-010) or invent get_custom_dashboard (dash-005).
func TestDashboardDescriptionsOnlyPointAtAlertingReference(t *testing.T) {
	if !strings.HasSuffix(prompts.GetDashboardDescription, "\n\nTo alert on a panel, see last9://reference/alerting.") {
		t.Errorf("get_dashboard must end with its own pointer paragraph to last9://reference/alerting:\n%s", prompts.GetDashboardDescription)
	}
	for name, body := range map[string]string{
		"get_dashboard":    prompts.GetDashboardDescription,
		"create_dashboard": prompts.CreateDashboardDescription,
	} {
		for _, phrase := range []string{"create_kpi", "create_alert", "author-alert"} {
			if strings.Contains(body, phrase) {
				t.Errorf("%s description must not spell out the alert flow (%q)", name, phrase)
			}
		}
	}
	if strings.Contains(prompts.CreateDashboardDescription, "last9://reference/alerting") {
		t.Error("create_dashboard must not mention alerting")
	}
	if !strings.Contains(prompts.CreateAlertDescription, "create one from the panel's PromQL with create_kpi") {
		t.Error("create_alert must route custom dashboard panels through create_kpi")
	}
}

func assertPhrasesInOrder(t *testing.T, name, body string, phrases ...string) {
	t.Helper()
	last := -1
	for _, phrase := range phrases {
		i := strings.Index(body, phrase)
		if i < 0 {
			t.Errorf("%s description missing %q", name, phrase)
			return
		}
		if i < last {
			t.Errorf("%s description names %q out of order", name, phrase)
		}
		last = i
	}
}

func TestKPIToolDescriptionsSteerAuthoring(t *testing.T) {
	for name, c := range map[string]struct {
		body    string
		phrases []string
	}{
		"get_entity_kpis": {prompts.GetEntityKPIsDescription, []string{
			"never invent a KPI id", "prometheus_range_query", "`unit` is a display label only", "`create_kpi`",
		}},
		"create_kpi": {prompts.CreateKPIDescription, []string{
			"`get_entity_kpis`", "`prometheus_range_query`", "Units matter", "Create once and keep the returned id",
			"Never call create_kpi again for the same query", "`get_dashboard`",
			"rejects only a query that does not parse", "no MCP tool deletes or edits a KPI",
		}},
		"create_alert_group": {prompts.CreateAlertGroupDescription, []string{
			"`get_alert_groups`", "`create_alert_from_chart`", "known data source UUID", "defaults to the organization's default data source",
			"Create once and keep the returned id",
			"`create_kpi`", "`validate_alert_expression`", "`create_alert`", "`attach_notification_channel`",
			"Never call create_alert_group again for the same group",
		}},
	} {
		for _, phrase := range c.phrases {
			if !strings.Contains(c.body, phrase) {
				t.Errorf("%s description missing %q", name, phrase)
			}
		}
	}
	// The API saves a parseable query for a metric that does not exist.
	if strings.Contains(prompts.CreateKPIDescription, "fails on the alert group's data source") {
		t.Error("create_kpi claims the API rejects queries that fail on the data source; it only rejects unparseable ones")
	}
}

func createRetrySentence(readCall string) string {
	return "On a timeout or connection error the create may or may not have been applied; check by name with " + readCall + " before retrying."
}

// A create whose response was lost may still have landed; a blind retry duplicates it.
func TestCreateToolDescriptionsExplainUnknownOutcome(t *testing.T) {
	for name, c := range map[string]struct{ desc, readCall string }{
		"add_drop_rule":                   {prompts.AddDropRuleDescription, "get_drop_rules"},
		"add_remapping_rule":              {prompts.AddRemappingRuleDescription, "get_remapping_rules"},
		"create_alert":                    {prompts.CreateAlertDescription, "get_alert_config (rule_name)"},
		"create_alert_from_chart":         {prompts.CreateAlertFromChartDescription, "get_alert_config (rule_name)"},
		"create_dashboard":                {prompts.CreateDashboardDescription, "list_dashboards"},
		"create_kpi":                      {prompts.CreateKPIDescription, "get_entity_kpis"},
		"create_alert_group":              {prompts.CreateAlertGroupDescription, "get_alert_groups (alert_group_name)"},
		"create_notification_channel":     {prompts.CreateNotificationChannelDescription, "get_notification_channels (scope=channels)"},
		"create_loop":                     {prompts.CreateLoopDescription, "list_loops (query)"},
		"create_alert_investigation_loop": {prompts.CreateAlertInvestigationLoopDescription, "list_loops (query)"},
		"create_dashboard_report_loop":    {prompts.CreateDashboardReportLoopDescription, "list_loops (query)"},
		"create_alert_health_loop":        {prompts.CreateAlertHealthLoopDescription, "list_loops (query)"},
	} {
		if !strings.Contains(c.desc, createRetrySentence(c.readCall)) {
			t.Errorf("%s description does not say how to check a create after a timeout: want %q", name, createRetrySentence(c.readCall))
		}
	}
}

// TestAPMServiceDeviationsDescriptionLookbackFloor pins one sentinel phrase of
// the short-lookback guidance on the markdown contract surface so a future
// edit cannot silently strip the bullet. The behavior itself (integer lookback
// below 2 collapsing to zero completed buckets) is guarded by the resolver
// boundary test in internal/apm; this only checks the guidance is present.
func TestAPMServiceDeviationsDescriptionLookbackFloor(t *testing.T) {
	description := strings.ToLower(prompts.GetAPMServiceDeviationsDescription)
	if !strings.Contains(description, "short lookbacks are unreliable") {
		t.Error("description missing short-lookback floor guidance")
	}
}

func TestAlertCoverageDescription(t *testing.T) {
	for _, want := range []string{
		`"what am I not alerting on?"`,
		"Read-only",
		"uncovered_signal", "all_rules_disabled", "no_notification_channel", "muted_too_long",
		"Default: 7", "0 means the default",
		"no gaps, every count is 0, and an alert group matches the scope",
		"At most 10 gaps per kind",
		"if available in this session",
		"suggested_args holds only\ninputs that tool accepts", "Fill its other required inputs first",
		"entity_id, id, is_disabled=false or mute_until=0", "alert_group_id, breach or threat severity",
		"## Pairs well with", "`create_alert`", "`create_alert_from_chart`", "`attach_notification_channel`", "`patch_alert`",
	} {
		if !strings.Contains(prompts.GetAlertCoverageDescription, want) {
			t.Errorf("get_alert_coverage description missing %q", want)
		}
	}
}

// The routing section must quote the window parameter's default and cap, or
// agents pass a full hour when the user asks for current alerts.
func TestGetAlertsRoutingStatesDefaultWindow(t *testing.T) {
	_, routing, _ := strings.Cut(prompts.GetAlertsDescription, "## When to use")
	routing, _, _ = strings.Cut(routing, "##")
	for _, phrase := range []string{"default window 15 minutes", "up to 1 hour"} {
		if !strings.Contains(routing, phrase) {
			t.Errorf("get_alerts When to use section missing %q:\n%s", phrase, routing)
		}
	}
}

func TestPreviewDashboardDescriptionExplainsLockState(t *testing.T) {
	for _, phrase := range []string{"locked:false", "dashboard is locked"} {
		if !strings.Contains(prompts.PreviewDashboardDescription, phrase) {
			t.Errorf("preview_dashboard description missing %q", phrase)
		}
	}
}

func TestENG3564ToolDescriptionGuidance(t *testing.T) {
	for _, phrase := range []string{
		"Attached channels MUST be detached first",
		"NEVER call `delete_notification_channel` alone",
		"detach_notification_channel",
	} {
		if !strings.Contains(prompts.DeleteNotificationChannelDescription, phrase) {
			t.Errorf("delete_notification_channel description missing %q", phrase)
		}
	}
	if !strings.Contains(prompts.GetServiceProfileDescription, "do not call did_you_mean first") {
		t.Error("get_service_profile description must steer log field discovery away from did_you_mean first")
	}
	if !strings.Contains(prompts.DetachNotificationChannelDescription, "Also required before `delete_notification_channel`") {
		t.Error("detach_notification_channel description missing prerequisite guidance for delete_notification_channel")
	}
	for _, phrase := range []string{
		"required before deleting an attached channel",
		"refuses attached channels until detached via attachment id",
	} {
		if !strings.Contains(prompts.GetNotificationChannelsDescription, phrase) {
			t.Errorf("get_notification_channels description missing %q", phrase)
		}
	}
	for name, desc := range map[string]string{
		"patch_dashboard":  prompts.PatchDashboardDescription,
		"update_dashboard": prompts.UpdateDashboardDescription,
	} {
		if !strings.Contains(desc, "create_dashboard") || !strings.Contains(desc, "set_dashboard_lock") {
			t.Errorf("%s description missing unlock/copy lock guidance", name)
		}
		if !strings.Contains(desc, "same turn") {
			t.Errorf("%s description must forbid batching it with the first get_dashboard", name)
		}
	}
	for _, phrase := range []string{
		"STOP and refuse edits",
		"never attempt an edit in the same parallel turn",
	} {
		if !strings.Contains(prompts.GetDashboardDescription, phrase) {
			t.Errorf("get_dashboard description missing %q", phrase)
		}
	}
	if !strings.Contains(prompts.DidYouMeanDescription, "get_log_attributes_for_pipeline") {
		t.Error("did_you_mean description must direct log-field inventory lookups to get_log_attributes_for_pipeline")
	}
}

// scope=attached rows carry only the attachment id (see formatNotificationChannelsResponse),
// so the channel id for the delete step must come from scope=channels.
func TestNotificationChannelDescriptionsMatchAttachedColumns(t *testing.T) {
	for name, desc := range map[string]string{
		"delete_notification_channel": prompts.DeleteNotificationChannelDescription,
		"get_notification_channels":   prompts.GetNotificationChannelsDescription,
	} {
		for _, stale := range []string{"both attachment `id` and `channel_id`", "`channel_id` is the channel id"} {
			if strings.Contains(desc, stale) {
				t.Errorf("%s description claims scope=attached rows have a channel_id column: %q", name, stale)
			}
		}
		if !strings.Contains(desc, "scope=channels") {
			t.Errorf("%s description must say channel ids come from scope=channels", name)
		}
	}
	for name, desc := range map[string]string{
		"delete_notification_channel": prompts.DeleteNotificationChannelDescription,
		"detach_notification_channel": prompts.DetachNotificationChannelDescription,
		"get_notification_channels":   prompts.GetNotificationChannelsDescription,
	} {
		// The TSV renders an empty service_fqid as "-", so "non-empty" would match global rows.
		if !strings.Contains(desc, "service_fqid` other than `-`") {
			t.Errorf("%s description must define attachment rows as service_fqid other than `-`", name)
		}
		for _, ambiguous := range []string{"non-empty", "empty `service_fqid`", "empty/no"} {
			if strings.Contains(desc, ambiguous) {
				t.Errorf("%s description says %q, but the TSV shows an empty service_fqid as `-`", name, ambiguous)
			}
		}
		if strings.Contains(desc, "ALWAYS fails while the channel has any `scope=attached` row") {
			t.Errorf("%s description must not claim global scope=attached rows require detaching", name)
		}
	}
}
