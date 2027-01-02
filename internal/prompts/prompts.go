package prompts

import (
	_ "embed"

	agentskills "last9-mcp/skills"
)

//go:embed descriptions/get_exceptions.md
var GetExceptionsInstructions string

// ServerInstructions is a text/template rendered against the active toolsets
// and sent as the server's initialize instructions.
//
//go:embed server_instructions.md
var ServerInstructions string

//go:embed descriptions/get_current_time.md
var GetCurrentTimeDescription string

//go:embed descriptions/send_feedback.md
var SendFeedbackDescription string

//go:embed descriptions/get_workspace_overview.md
var GetWorkspaceOverviewDescription string

//go:embed descriptions/get_resource_link.md
var GetResourceLinkDescription string

//go:embed descriptions/search_tools.md
var SearchToolsDescription string

//go:embed descriptions/execute_code.md
var ExecuteCodeDescription string

var LogjsonReference = agentskills.MustBody("last9-query-languages/references/logjson.md")
var TracejsonReference = agentskills.MustBody("last9-query-languages/references/tracejson.md")
var ServiceLogsReference = agentskills.MustBody("last9-query-languages/references/service_logs.md")
var MetricsReference = agentskills.MustBody("last9-query-languages/references/metrics.md")
var InvestigationReference = agentskills.MustBody("investigate-latency-spike/references/investigation.md")
var AlertingReference = agentskills.MustBody("author-alert/references/alerting.md")
var ToolRecipesReference = agentskills.MustBody("on-call-runbook/references/tool_recipes.md")
var EventsReference = agentskills.MustBody("on-call-runbook/references/events.md")

//go:embed descriptions/get_service_summary.md
var GetServiceSummaryDescription string

//go:embed descriptions/get_apm_service_deviations.md
var GetAPMServiceDeviationsDescription string

//go:embed descriptions/get_service_environments.md
var GetServiceEnvironmentsDescription string

//go:embed descriptions/get_service_performance_details.md
var GetServicePerformanceDetails string

//go:embed descriptions/get_service_operations_summary.md
var GetServiceOperationsSummaryDescription string

//go:embed descriptions/get_service_dependency_graph.md
var GetServiceDependencyGraphDetails string

//go:embed descriptions/list_datasources.md
var ListDatasourcesDescription string

//go:embed descriptions/get_metric_status.md
var GetMetricStatusDescription string

//go:embed descriptions/describe_metric.md
var DescribeMetricDescription string

//go:embed descriptions/prometheus_instant_query.md
var PromqlInstantQueryDetails string

//go:embed descriptions/prometheus_label_values.md
var PromqlLabelValuesQueryDetails string

//go:embed descriptions/prometheus_labels.md
var PromqlLabelsQueryDetails string

//go:embed descriptions/get_drop_rules.md
var GetDropRulesDescription string

//go:embed descriptions/add_drop_rule.md
var AddDropRuleDescription string

//go:embed descriptions/get_remapping_rules.md
var GetRemappingRulesDescription string

//go:embed descriptions/add_remapping_rule.md
var AddRemappingRuleDescription string

//go:embed descriptions/get_notification_channels.md
var GetNotificationChannelsDescription string

//go:embed descriptions/get_alert_config.md
var GetAlertConfigDescription string

//go:embed descriptions/create_alert.md
var CreateAlertDescription string

//go:embed descriptions/update_alert.md
var UpdateAlertDescription string

//go:embed descriptions/patch_alert.md
var PatchAlertDescription string

//go:embed descriptions/delete_alert.md
var DeleteAlertDescription string

//go:embed descriptions/mute_alert_group.md
var MuteAlertGroupDescription string

//go:embed descriptions/acknowledge_alert.md
var AcknowledgeAlertDescription string

//go:embed descriptions/reassign_alert.md
var ReassignAlertDescription string

//go:embed descriptions/create_notification_channel.md
var CreateNotificationChannelDescription string

//go:embed descriptions/attach_notification_channel.md
var AttachNotificationChannelDescription string

//go:embed descriptions/detach_notification_channel.md
var DetachNotificationChannelDescription string

//go:embed descriptions/delete_notification_channel.md
var DeleteNotificationChannelDescription string

//go:embed descriptions/validate_alert_expression.md
var ValidateAlertExpressionDescription string

//go:embed descriptions/recommend_alert_config.md
var RecommendAlertConfigDescription string

//go:embed descriptions/get_alert_groups.md
var GetAlertGroupsDescription string

//go:embed descriptions/get_alert_operations_summary.md
var GetAlertOperationsSummaryDescription string

//go:embed descriptions/get_alert_coverage.md
var GetAlertCoverageDescription string

//go:embed descriptions/get_entity_alert_rules.md
var GetEntityAlertRulesDescription string

//go:embed descriptions/get_entity_kpis.md
var GetEntityKPIsDescription string

//go:embed descriptions/create_kpi.md
var CreateKPIDescription string

//go:embed descriptions/create_alert_group.md
var CreateAlertGroupDescription string

//go:embed descriptions/get_alerts.md
var GetAlertsDescription string

//go:embed descriptions/get_alert_rule_state.md
var GetAlertRuleStateDescription string

//go:embed descriptions/get_alert_hygiene.md
var GetAlertHygieneDescription string

//go:embed descriptions/describe_alert_chart.md
var DescribeAlertChartDescription string

//go:embed descriptions/get_alert_evidence.md
var GetAlertEvidenceDescription string

//go:embed descriptions/create_alert_from_chart.md
var CreateAlertFromChartDescription string

//go:embed descriptions/get_log_attributes.md
var GetLogAttributesDescription string

//go:embed descriptions/get_log_services.md
var GetLogServicesDescription string

//go:embed descriptions/get_log_attributes_for_pipeline.md
var GetLogAttributesForPipelineDescription string

//go:embed descriptions/get_trace_attributes.md
var GetTraceAttributesDescription string

//go:embed descriptions/get_trace_attribute_values.md
var GetTraceAttributeValuesDescription string

//go:embed descriptions/get_trace_attributes_for_pipeline.md
var GetTraceAttributesForPipelineDescription string

//go:embed descriptions/get_trace_attribute_deviations.md
var GetTraceAttributeDeviationsDescription string

//go:embed descriptions/get_trace_waterfall.md
var GetTraceWaterfallDescription string

//go:embed descriptions/get_change_events.md
var GetChangeEventsDescription string

//go:embed descriptions/analyze_change_impact.md
var AnalyzeChangeImpactDescription string

//go:embed descriptions/get_databases.md
var GetDatabasesDescription string

//go:embed descriptions/get_database_slow_queries.md
var GetDatabaseSlowQueriesDescription string

//go:embed descriptions/get_database_queries.md
var GetDatabaseQueriesDescription string

//go:embed descriptions/get_database_server_metrics.md
var GetDatabaseServerMetricsDescription string

//go:embed descriptions/did_you_mean.md
var DidYouMeanDescription string

//go:embed descriptions/search_docs.md
var SearchDocsDescription string

//go:embed descriptions/search_ai_knowledge.md
var SearchAIKnowledgeDescription string

//go:embed descriptions/get_service_profile.md
var GetServiceProfileDescription string

//go:embed descriptions/list_dashboards.md
var ListDashboardsDescription string

//go:embed descriptions/get_loops_status.md
var GetLoopsStatusDescription string

//go:embed descriptions/list_loop_templates.md
var ListLoopTemplatesDescription string

//go:embed descriptions/list_loops.md
var ListLoopsDescription string

//go:embed descriptions/list_loop_runbooks.md
var ListLoopRunbooksDescription string

//go:embed descriptions/run_loop_runbook.md
var RunLoopRunbookDescription string

//go:embed descriptions/get_loop.md
var GetLoopDescription string

//go:embed descriptions/get_loop_run.md
var GetLoopRunDescription string

//go:embed descriptions/create_loop.md
var CreateLoopDescription string

//go:embed descriptions/create_alert_investigation_loop.md
var CreateAlertInvestigationLoopDescription string

//go:embed descriptions/create_dashboard_report_loop.md
var CreateDashboardReportLoopDescription string

//go:embed descriptions/create_alert_health_loop.md
var CreateAlertHealthLoopDescription string

//go:embed descriptions/set_loop_lifecycle.md
var SetLoopLifecycleDescription string

//go:embed descriptions/update_loop.md
var UpdateLoopDescription string

//go:embed descriptions/run_loop.md
var RunLoopDescription string

//go:embed descriptions/preview_loop.md
var PreviewLoopDescription string

//go:embed descriptions/delete_loop.md
var DeleteLoopDescription string

//go:embed descriptions/get_dashboard.md
var GetDashboardDescription string

//go:embed descriptions/preview_dashboard.md
var PreviewDashboardDescription string

//go:embed descriptions/validate_dashboard.md
var ValidateDashboardDescription string

//go:embed descriptions/create_dashboard.md
var CreateDashboardDescription string

//go:embed descriptions/update_dashboard.md
var UpdateDashboardDescription string

//go:embed descriptions/patch_dashboard.md
var PatchDashboardDescription string

//go:embed descriptions/delete_dashboard.md
var DeleteDashboardDescription string

//go:embed descriptions/set_dashboard_lock.md
var SetDashboardLockDescription string

//go:embed descriptions/list_dashboard_snapshots.md
var ListDashboardSnapshotsDescription string

//go:embed descriptions/get_dashboard_snapshot.md
var GetDashboardSnapshotDescription string

//go:embed descriptions/delete_dashboard_snapshot.md
var DeleteDashboardSnapshotDescription string

//go:embed descriptions/grafana_search_dashboards.md
var GrafanaSearchDashboardsDescription string

//go:embed descriptions/grafana_get_dashboard.md
var GrafanaGetDashboardDescription string

//go:embed descriptions/grafana_list_folders.md
var GrafanaListFoldersDescription string

//go:embed descriptions/grafana_list_folder_dashboards.md
var GrafanaListFolderDashboardsDescription string

//go:embed descriptions/grafana_list_datasources.md
var GrafanaListDatasourcesDescription string

//go:embed descriptions/get_logs_base.md
var GetLogsDescription string

//go:embed descriptions/get_service_logs_base.md
var GetServiceLogsDescription string

//go:embed descriptions/get_related_logs.md
var GetRelatedLogsDescription string

//go:embed descriptions/get_log_patterns.md
var GetLogPatternsDescription string

//go:embed descriptions/get_emerging_log_patterns.md
var GetEmergingLogPatternsDescription string

//go:embed descriptions/get_traces_base.md
var GetTracesDescription string

//go:embed descriptions/get_service_traces.md
var GetServiceTracesDescription string

//go:embed descriptions/prometheus_range_query_base.md
var PromqlRangeQueryDetails string

//go:embed descriptions/get_profile_services.md
var GetProfileServicesDescription string

//go:embed descriptions/get_flamegraph.md
var GetFlamegraphDescription string

//go:embed descriptions/get_top_functions.md
var GetTopFunctionsDescription string

//go:embed descriptions/get_profile_summary.md
var GetProfileSummaryDescription string

//go:embed descriptions/list_rum_applications.md
var ListRUMApplicationsDescription string

//go:embed descriptions/get_rum_summary.md
var GetRUMSummaryDescription string

//go:embed descriptions/get_rum_errors.md
var GetRUMErrorsDescription string

//go:embed descriptions/get_rum_setup.md
var GetRUMSetupDescription string

//go:embed descriptions/get_rum_vitals_breakdown.md
var GetRUMVitalsBreakdownDescription string

//go:embed descriptions/search_rum_sessions.md
var SearchRUMSessionsDescription string

//go:embed descriptions/get_rum_session.md
var GetRUMSessionDescription string

//go:embed descriptions/get_rum_network.md
var GetRUMNetworkDescription string

//go:embed descriptions/list_exception_fix_candidates.md
var ListExceptionFixCandidatesDescription string

//go:embed descriptions/investigate_exception_case.md
var InvestigateExceptionCaseDescription string

//go:embed descriptions/preview_exception_fix.md
var PreviewExceptionFixDescription string

//go:embed descriptions/request_exception_fix_pr.md
var RequestExceptionFixPRDescription string

//go:embed descriptions/get_exception_fix_status.md
var GetExceptionFixStatusDescription string

//go:embed descriptions/cancel_exception_fix.md
var CancelExceptionFixDescription string

//go:embed descriptions/create_dynamic_probe.md
var CreateDynamicProbeDescription string

//go:embed descriptions/list_dynamic_probes.md
var ListDynamicProbesDescription string

//go:embed descriptions/get_dynamic_probe.md
var GetDynamicProbeDescription string

//go:embed descriptions/delete_dynamic_probe.md
var DeleteDynamicProbeDescription string

var ScopedLogAttributeDiscoveryWorkflow = agentskills.MustBody("scoped-log-attribute-discovery/SKILL.md")
var ExceptionRootCauseInvestigationWorkflow = agentskills.MustBody("exception-root-cause-investigation/SKILL.md")
var InvestigateLatencySpikeWorkflow = agentskills.MustBody("investigate-latency-spike/SKILL.md")
var DiagnoseErrorRateWorkflow = agentskills.MustBody("diagnose-error-rate/SKILL.md")
var AnalyzeSlowQueriesWorkflow = agentskills.MustBody("analyze-slow-queries/SKILL.md")
var OnCallRunbookWorkflow = agentskills.MustBody("on-call-runbook/SKILL.md")
var AuthorAlertWorkflow = agentskills.MustBody("author-alert/SKILL.md")
var RUMSetupWorkflow = agentskills.MustBody("rum-setup/SKILL.md")
var FrontendPerformanceInvestigationWorkflow = agentskills.MustBody("frontend-performance-investigation/SKILL.md")
var OTelInstrumentationAuditWorkflow = agentskills.MustBody("otel-instrumentation-audit/SKILL.md")

// WorkflowPartials holds the {{define}} blocks workflow templates share.
var WorkflowPartials = agentskills.MustBody("scoped-log-attribute-discovery/references/partials.md")

var CreateDashboardGuideWorkflow = agentskills.MustBody("last9-dashboards/SKILL.md")
var DashboardExamplesWorkflow = agentskills.MustBody("last9-dashboards/references/dashboard_examples.md")
var QueryGuideWorkflow = agentskills.MustBody("last9-query-languages/SKILL.md")
