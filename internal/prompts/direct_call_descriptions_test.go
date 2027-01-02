package prompts

import (
	"strings"
	"testing"
)

// Without this lead, agents called get_workspace_overview before these tools
// (evals dbi-005, dash-001).
func TestDirectCallDescriptionsSkipWorkspaceOverview(t *testing.T) {
	const lead = "Call directly (skip `get_workspace_overview`)"
	for name, description := range map[string]string{
		"get_database_server_metrics": GetDatabaseServerMetricsDescription,
		"list_dashboards":             ListDashboardsDescription,
	} {
		if !strings.HasPrefix(description, lead) {
			t.Errorf("%s description must start with %q", name, lead)
		}
	}
}
