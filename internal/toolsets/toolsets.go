// Package toolsets implements named MCP tool packs that hard-filter tools/list.
package toolsets

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Named toolset → tool membership. "all" and "investigate" are composites
// handled in Parse, not listed here as flat membership.
var named = map[string][]string{
	"logs": {
		"did_you_mean",
		"get_service_profile",
		"get_logs",
		"get_service_logs",
		"get_related_logs",
		"get_log_patterns",
		"get_emerging_log_patterns",
		"get_log_attributes",
		"get_log_attributes_for_pipeline",
		"get_log_services",
		"get_exceptions",
		"prometheus_instant_query",
	},
	"traces": {
		"did_you_mean",
		"get_service_profile",
		"get_traces",
		"get_service_traces",
		"get_trace_attributes",
		"get_trace_attributes_for_pipeline",
		"get_trace_attribute_values",
		"get_trace_attribute_deviations",
		"get_trace_waterfall",
		"get_exceptions",
		"create_dynamic_probe",
		"list_dynamic_probes",
		"get_dynamic_probe",
		"delete_dynamic_probe",
	},
	"metrics": {
		"did_you_mean",
		"get_service_profile",
		"get_metric_status",
		"describe_metric",
		"prometheus_range_query",
		"prometheus_instant_query",
		"prometheus_label_values",
		"prometheus_labels",
		"get_service_summary",
		"get_apm_service_deviations",
		"get_service_environments",
		"get_service_performance_details",
		"get_service_operations_summary",
		"get_service_dependency_graph",
		"get_change_events",
		"analyze_change_impact",
		"get_databases",
		"get_database_slow_queries",
		"get_database_queries",
		"get_database_server_metrics",
	},
	"alerts": {
		"get_alerts",
		"get_alert_config",
		"create_alert",
		"update_alert",
		"patch_alert",
		"delete_alert",
		"validate_alert_expression",
		"mute_alert_group",
		"acknowledge_alert",
		"reassign_alert",
		"create_notification_channel",
		"attach_notification_channel",
		"detach_notification_channel",
		"delete_notification_channel",
		"recommend_alert_config",
		"get_alert_groups",
		"create_alert_group",
		"get_alert_coverage",
		"get_entity_alert_rules",
		"get_entity_kpis",
		"create_kpi",
		"prometheus_range_query",
		"get_dashboard",
		"describe_alert_chart",
		"create_alert_from_chart",
		"get_alert_rule_state",
		"get_alert_evidence",
		"get_change_events",
		"analyze_change_impact",
		"get_notification_channels",
		"get_drop_rules",
		"add_drop_rule",
		"get_remapping_rules",
		"add_remapping_rule",
	},
	"dashboards": {
		"list_dashboards",
		"get_dashboard",
		"validate_dashboard",
		"preview_dashboard",
		"create_dashboard",
		"update_dashboard",
		"patch_dashboard",
		"delete_dashboard",
		"set_dashboard_lock",
		"list_dashboard_snapshots",
		"get_dashboard_snapshot",
		"delete_dashboard_snapshot",
	},
	"loops": {
		"get_loops_status",
		"list_loop_templates",
		"list_loops",
		"list_loop_runbooks",
		"get_loop",
		"get_loop_run",
		"create_loop",
		"create_alert_investigation_loop",
		"create_dashboard_report_loop",
		"create_alert_health_loop",
		"update_loop",
		"set_loop_lifecycle",
		"preview_loop",
		"run_loop",
		"run_loop_runbook",
		"delete_loop",
	},
	"profiles": {
		"get_profile_services",
		"get_flamegraph",
		"get_top_functions",
		"get_profile_summary",
	},
	"rum": {
		"list_rum_applications",
		"get_rum_summary",
		"get_rum_errors",
		"get_rum_setup",
		"get_rum_vitals_breakdown",
		"search_rum_sessions",
		"get_rum_session",
		"get_rum_network",
		"get_trace_waterfall",
	},
	"grafana": {
		"grafana_search_dashboards",
		"grafana_get_dashboard",
		"grafana_list_folders",
		"grafana_list_folder_dashboards",
		"grafana_list_datasources",
	},
}

// core tools are served under every toolset: other tools' arguments depend on
// them, or the server instructions name them as the first call.
var core = []string{
	"get_current_time",
	"get_workspace_overview",
	"search_docs",
	"get_resource_link",
}

// feedback tools join every named toolset so any agent can report a problem. The
// investigate composite leaves them out: its surface and instructions are eval-budgeted.
var feedback = []string{
	"send_feedback",
}

// AI knowledge search joins named toolsets but not the eval-budgeted investigate composite.
var knowledge = []string{
	"search_ai_knowledge",
}

// discovery tools included in the investigate composite (R9a).
// get_alert_coverage joins them so an investigation can ask what is not alerted on
// without pulling in the rest of the alerts toolset.
var investigateExtras = []string{
	"did_you_mean",
	"get_service_profile",
	"list_datasources",
	"get_entity_kpis",
	"get_alert_coverage",
	"get_alert_evidence",
}

// investigateExcluded lists opt-in tools that need extra configuration. The investigate
// composite leaves them out, and they do not decide whether their domain is included.
var investigateExcluded = map[string]struct{}{
	"create_dynamic_probe": {},
	"list_dynamic_probes":  {},
	"get_dynamic_probe":    {},
	"delete_dynamic_probe": {},
}

// ValidNames returns sorted valid toolset tokens for error messages.
func ValidNames() []string {
	names := make([]string, 0, len(named)+2)
	for n := range named {
		names = append(names, n)
	}
	names = append(names, "all", "investigate")
	sort.Strings(names)
	return names
}

// Set is the expanded set of allowed tool names. nil means all tools (no filter).
type Set map[string]struct{}

// Allows reports whether toolName may be registered. A nil Set allows everything.
func (s Set) Allows(toolName string) bool {
	if s == nil {
		return true
	}
	_, ok := s[toolName]
	return ok
}

func (s Set) Includes(name string) bool {
	if s == nil {
		return true
	}
	if name == "all" {
		return false
	}
	if tools, ok := named[name]; ok {
		for _, tool := range tools {
			if _, optional := investigateExcluded[tool]; optional {
				continue
			}
			if !s.Allows(tool) {
				return false
			}
		}
		return true
	}
	required, err := Parse(name)
	if err != nil || required == nil {
		return false
	}
	for tool := range required {
		if !s.Allows(tool) {
			return false
		}
	}
	return true
}

// Parse expands a comma-separated toolset spec into allowed tool names.
// Empty / whitespace-only → nil (all tools). "all" supersedes other tokens.
// Every non-nil result includes the core tools.
// Unknown names return an error listing ValidNames.
func Parse(spec string) (Set, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, nil
	}

	parts := strings.Split(spec, ",")
	tokens := make([]string, 0, len(parts))
	for _, p := range parts {
		t := strings.TrimSpace(p)
		if t == "" {
			continue
		}
		tokens = append(tokens, strings.ToLower(t))
	}
	if len(tokens) == 0 {
		return nil, nil
	}

	for _, t := range tokens {
		if t == "all" {
			continue
		}
		if t == "investigate" {
			continue
		}
		if _, ok := named[t]; !ok {
			return nil, fmt.Errorf("unknown toolset %q; valid names: %s", t, strings.Join(ValidNames(), ", "))
		}
	}

	for _, t := range tokens {
		if t == "all" {
			return nil, nil
		}
	}

	out := make(Set)
	for _, tool := range core {
		out[tool] = struct{}{}
	}
	for _, t := range tokens {
		switch t {
		case "investigate":
			for _, domain := range []string{"logs", "traces", "metrics", "profiles"} {
				for _, tool := range named[domain] {
					if _, excluded := investigateExcluded[tool]; excluded {
						continue
					}
					out[tool] = struct{}{}
				}
			}
			for _, tool := range investigateExtras {
				out[tool] = struct{}{}
			}
		default:
			tools, ok := named[t]
			if !ok {
				return nil, fmt.Errorf("unknown toolset %q; valid names: %s", t, strings.Join(ValidNames(), ", "))
			}
			for _, tool := range tools {
				out[tool] = struct{}{}
			}
			for _, tool := range feedback {
				out[tool] = struct{}{}
			}
			for _, tool := range knowledge {
				out[tool] = struct{}{}
			}
		}
	}
	return out, nil
}

// SpecFromEnv returns the toolsets spec from environment variables.
// Prefer LAST9_TOOLSETS (ff convention); fall back to LAST9_MCP_TOOLSETS.
func SpecFromEnv() string {
	if v := os.Getenv("LAST9_TOOLSETS"); v != "" {
		return v
	}
	return os.Getenv("LAST9_MCP_TOOLSETS")
}
