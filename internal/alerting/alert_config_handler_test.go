package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type alertConfigTestServerState struct {
	alertRules                 AlertConfigResponse
	entityGroups               []groupedAlertGroupEntitiesResponse
	notificationChannels       []NotificationChannel
	alertRulesStatus           int
	entityLookupStatus         int
	notificationChannelsStatus int
	entityLookupCalls          int
	lastEntityRequest          filterAlertGroupEntitiesRequest
	kpiResponses               map[string]kpiResponse // kpiID → response (empty = 404)
	emulateUpstreamFilters     bool
	monitorRules               []AlertRuleData
	monitorStatus              int
	monitorCalls               atomic.Int32
	kpiCalls                   atomic.Int32
}

func applyUpstreamFilters(
	groups []groupedAlertGroupEntitiesResponse,
	req filterAlertGroupEntitiesRequest,
) []groupedAlertGroupEntitiesResponse {
	if len(req.Filters) == 0 {
		return groups
	}

	orGroups := [][]alertGroupEntityFilter{}
	current := []alertGroupEntityFilter{}
	for _, filter := range req.Filters {
		if filter.Conjunction == "or" && len(current) > 0 {
			orGroups = append(orGroups, current)
			current = nil
		}
		current = append(current, filter)
	}
	if len(current) > 0 {
		orGroups = append(orGroups, current)
	}

	out := make([]groupedAlertGroupEntitiesResponse, 0, len(groups))
	for _, group := range groups {
		kept := make([]alertGroupEntity, 0, len(group.Entities))
		for _, entity := range group.Entities {
			for _, andGroup := range orGroups {
				matched := true
				for _, filter := range andGroup {
					if !matchesUpstreamFilter(entity, filter) {
						matched = false
						break
					}
				}
				if matched {
					kept = append(kept, entity)
					break
				}
			}
		}
		out = append(out, groupedAlertGroupEntitiesResponse{Entities: kept})
	}
	return out
}

// matchesUpstreamFilter mirrors Compass entity-filter semantics: non-label
// columns fold case on both `equal` and `contains`, label key and value do not.
func matchesUpstreamFilter(entity alertGroupEntity, filter alertGroupEntityFilter) bool {
	if filter.FilterType == "label" {
		value, ok := entity.Metadata.Labels[filter.FilterKey]
		if !ok {
			return false
		}
		switch filter.Operator {
		case "equal":
			return value == filter.FilterValue
		default:
			return strings.Contains(value, filter.FilterValue)
		}
	}

	var column string
	switch filter.FilterType {
	case "entity_class":
		column = entity.EntityClass
	case "entity_name":
		column = entity.Name
	case "entity_type":
		column = entity.Type
	case "data_source_name":
		column = entity.DataSourceName
	case "team":
		column = entity.Metadata.Team
	case "tier":
		column = entity.Tier
	case "tags":
		column = "[" + strings.Join(entity.Metadata.Tags, " ") + "]"
	default:
		return false
	}

	if filter.Operator == "equal" {
		if filter.FilterType == "tags" {
			for _, tag := range entity.Metadata.Tags {
				if strings.EqualFold(tag, filter.FilterValue) {
					return true
				}
			}
			return false
		}
		return strings.EqualFold(column, filter.FilterValue)
	}
	return strings.Contains(strings.ToLower(column), strings.ToLower(filter.FilterValue))
}

func TestGetAlertConfigHandler_RuleOnlyFilters(t *testing.T) {
	tests := []struct {
		name        string
		args        GetAlertConfigArgs
		expectedIDs []string
	}{
		{
			name:        "no filters",
			args:        GetAlertConfigArgs{},
			expectedIDs: []string{"rule-1", "rule-2", "rule-3"},
		},
		{
			name: "severity filter",
			args: GetAlertConfigArgs{
				Severity: "BREACH",
			},
			expectedIDs: []string{"rule-1", "rule-3"},
		},
		{
			name: "rule type filter",
			args: GetAlertConfigArgs{
				RuleType: "static",
			},
			expectedIDs: []string{"rule-1"},
		},
		{
			name: "rule name substring filter",
			args: GetAlertConfigArgs{
				RuleName: "latency",
			},
			expectedIDs: []string{"rule-1"},
		},
		{
			name:        "alert_group_id matches a whole ID",
			args:        GetAlertConfigArgs{AlertGroupID: " ENTITY-2 "},
			expectedIDs: []string{"rule-2"},
		},
		{
			name: "alert_group_id prefix matches nothing",
			args: GetAlertConfigArgs{AlertGroupID: "entity-"},
		},
		{
			name: "alert_group_id and rule_id must both match",
			args: GetAlertConfigArgs{AlertGroupID: "entity-1", RuleID: "rule-2"},
		},
		{
			name: "rule_id exact match",
			args: GetAlertConfigArgs{
				RuleID: "rule-2",
			},
			expectedIDs: []string{"rule-2"},
		},
		{
			name: "rule_id case-insensitive match",
			args: GetAlertConfigArgs{
				RuleID: "RULE-2",
			},
			expectedIDs: []string{"rule-2"},
		},
		{
			name: "rule_id no match returns empty",
			args: GetAlertConfigArgs{
				RuleID: "ff000725-eb50-4642-b448-5cde395905df",
			},
			expectedIDs: []string{},
		},
		{
			name: "rule_id combined with severity filter",
			args: GetAlertConfigArgs{
				RuleID:   "rule-1",
				Severity: "breach",
			},
			expectedIDs: []string{"rule-1"},
		},
		{
			name: "rule_id combined with mismatching severity returns empty",
			args: GetAlertConfigArgs{
				RuleID:   "rule-1",
				Severity: "threat",
			},
			expectedIDs: []string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entities := sampleAlertGroupEntities()
			entities[0].Entities[0].Name = entities[0].Entities[1].Name + " Canary"
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       entities,
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusOK,
			}

			text, _, err := executeGetAlertConfig(t, &state, tt.args)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			assertAlertConfigResultIDs(t, text, tt.expectedIDs)
			// Entity lookup now always runs to enrich the response (alert group
			// name/data source/tags), as long as there are rules left after
			// rule-field filtering — it's no longer gated on entity-based filters.
			wantEntityLookupCalls := 0
			if len(tt.expectedIDs) > 0 {
				wantEntityLookupCalls = 1
			}
			if state.entityLookupCalls != wantEntityLookupCalls {
				t.Fatalf("expected %d entity lookup call(s), got %d", wantEntityLookupCalls, state.entityLookupCalls)
			}
		})
	}
}

func TestGetAlertConfigHandler_EntityBackedFiltersAndSearch(t *testing.T) {
	tests := []struct {
		name                    string
		args                    GetAlertConfigArgs
		expectedIDs             []string
		assertEntityLookupCalls int
		assertEntityRequest     func(*testing.T, filterAlertGroupEntitiesRequest)
	}{
		{
			name: "alert group name filter",
			args: GetAlertConfigArgs{
				AlertGroupName: "payments",
			},
			expectedIDs:             []string{"rule-2"},
			assertEntityLookupCalls: 1,
		},
		{
			name: "alert group type filter",
			args: GetAlertConfigArgs{
				AlertGroupType: "scheduled",
			},
			expectedIDs:             []string{"rule-2"},
			assertEntityLookupCalls: 1,
		},
		{
			name: "data source name filter",
			args: GetAlertConfigArgs{
				DataSourceName: "grafana",
			},
			expectedIDs:             []string{"rule-1"},
			assertEntityLookupCalls: 1,
		},
		{
			name: "tags filter",
			args: GetAlertConfigArgs{
				Tags: []string{"prod", "check"},
			},
			expectedIDs:             []string{"rule-1"},
			assertEntityLookupCalls: 1,
			assertEntityRequest: func(t *testing.T, req filterAlertGroupEntitiesRequest) {
				expected := []alertGroupEntityFilter{
					newAlertGroupEntityFilter(entityFilterEntityClass, alertGroupEntityClassGrafanaAlerts, entityFilterEqual),
					newAlertGroupEntityFilter(entityFilterTags, "prod", entityFilterContains),
					newAlertGroupEntityFilter(entityFilterTags, "check", entityFilterContains),
					{
						FilterType:  entityFilterEntityClass,
						FilterKey:   alertGroupEntityClassAlertManager,
						FilterValue: alertGroupEntityClassAlertManager,
						Operator:    entityFilterEqual,
						Conjunction: "or",
					},
					newAlertGroupEntityFilter(entityFilterTags, "prod", entityFilterContains),
					newAlertGroupEntityFilter(entityFilterTags, "check", entityFilterContains),
				}

				if len(req.Filters) != len(expected) {
					t.Fatalf("unexpected entity filter count: got %d want %d", len(req.Filters), len(expected))
				}

				for i := range expected {
					if req.Filters[i] != expected[i] {
						t.Fatalf("unexpected entity filter at index %d: got %#v want %#v", i, req.Filters[i], expected[i])
					}
				}
			},
		},
		{
			name: "search term matches rule fields",
			args: GetAlertConfigArgs{
				SearchTerm: "latency",
			},
			expectedIDs:             []string{"rule-1"},
			assertEntityLookupCalls: 1,
		},
		{
			name: "search term matches entity fields",
			args: GetAlertConfigArgs{
				SearchTerm: "payments",
			},
			expectedIDs:             []string{"rule-2"},
			assertEntityLookupCalls: 1,
		},
		{
			name: "typed filters and search term combine with AND",
			args: GetAlertConfigArgs{
				Severity:   "breach",
				SearchTerm: "inventory",
			},
			expectedIDs:             []string{"rule-3"},
			assertEntityLookupCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       sampleAlertGroupEntities(),
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusOK,
			}

			text, _, err := executeGetAlertConfig(t, &state, tt.args)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			assertAlertConfigResultIDs(t, text, tt.expectedIDs)
			if state.entityLookupCalls != tt.assertEntityLookupCalls {
				t.Fatalf("unexpected entity lookup calls: got %d want %d", state.entityLookupCalls, tt.assertEntityLookupCalls)
			}
			if tt.assertEntityRequest != nil {
				tt.assertEntityRequest(t, state.lastEntityRequest)
			}
		})
	}
}

func TestGetAlertConfigHandler_EntityLookupFailure(t *testing.T) {
	tests := []struct {
		name string
		args GetAlertConfigArgs
	}{
		{
			name: "typed entity-backed filter",
			args: GetAlertConfigArgs{
				Tags: []string{"prod"},
			},
		},
		{
			name: "search term",
			args: GetAlertConfigArgs{
				SearchTerm: "latency",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       sampleAlertGroupEntities(),
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusInternalServerError,
			}

			_, _, err := executeGetAlertConfig(t, &state, tt.args)
			if err == nil {
				t.Fatal("expected handler to fail when entity lookup fails")
			}
			if !strings.Contains(err.Error(), "failed to fetch alert group entities") {
				t.Fatalf("unexpected error: %v", err)
			}
			if state.entityLookupCalls != 1 {
				t.Fatalf("expected one entity lookup call, got %d", state.entityLookupCalls)
			}
		})
	}
}

func TestGetAlertConfigHandler_EntityLookupFailure_NoFilter(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusInternalServerError,
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{})
	if err != nil {
		t.Fatalf("handler should succeed when entity lookup fails but no entity-based filter is requested: %v", err)
	}

	assertAlertConfigResultIDs(t, text, []string{"rule-1", "rule-2", "rule-3"})
	if strings.Contains(text, "Alert Group:") {
		t.Fatalf("expected no Alert Group enrichment when entity lookup failed, got:\n%s", text)
	}
	if state.entityLookupCalls != 1 {
		t.Fatalf("expected one entity lookup call, got %d", state.entityLookupCalls)
	}
}

func TestGetAlertConfigHandler_OnlyWithoutNotificationChannel(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
		notificationChannels: []NotificationChannel{
			{ID: 1, Name: "Org Slack", Type: "slack", Global: true},
			{ID: 2, Name: "Checkout Slack", Type: "slack", ServiceFQID: "entity-1"},
		},
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
		OnlyWithoutNotificationChannel: true,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if !strings.Contains(text, "Global notification channels: 1 org-wide channel(s) configured (Org Slack)") {
		t.Fatalf("expected global channel advisory, got:\n%s", text)
	}
	if !strings.Contains(text, "no per-entity notification channel configured") {
		t.Fatalf("expected unconfigured header, got:\n%s", text)
	}
	if !strings.Contains(text, "ID: rule-2") || !strings.Contains(text, "ID: rule-3") {
		t.Fatalf("expected rule-2 and rule-3, got:\n%s", text)
	}
	if strings.Contains(text, "ID: rule-1") {
		t.Fatalf("rule-1 should be excluded (entity-1 has channel binding), got:\n%s", text)
	}
	if !strings.Contains(text, "Notification Channels: Not configured") {
		t.Fatalf("expected Not configured on unconfigured rules, got:\n%s", text)
	}
}

func TestGetAlertConfigHandler_NotificationChannelEnrichmentOnRule(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
		notificationChannels: []NotificationChannel{
			{ID: 1, Name: "Checkout Slack", Type: "slack", Severity: "breach", ServiceFQID: "entity-1"},
			{ID: 2, Name: "Checkout Slack", Type: "slack", Severity: "threat", ServiceFQID: "entity-1"},
		},
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{RuleID: "rule-1"})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if !strings.Contains(text, "Notification Channels: slack") {
		t.Fatalf("expected slack in summary, got:\n%s", text)
	}
	if !strings.Contains(text, "slack / Checkout Slack (threat)") ||
		!strings.Contains(text, "slack / Checkout Slack (breach)") {
		t.Fatalf("expected binding detail lines, got:\n%s", text)
	}
}

// The org-wide rule list returns mute_until and recurring_mute_schedule (not description or
// runbook), so a patched mute can be read back here.
func TestGetAlertConfigHandler_ShowsMutes(t *testing.T) {
	rules := sampleAlertConfigRules()
	rules[0].MuteUntil = 1792260000
	rules[0].RecurringMuteSchedule = &RecurringMuteSchedule{Enabled: false, Timezone: "UTC"}
	state := alertConfigTestServerState{
		alertRules:         rules,
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{RuleID: rules[0].ID})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if !strings.Contains(text, "  Muted until: 2026-10-17T18:00:00Z\n") ||
		!strings.Contains(text, "  Recurring mute schedule: timezone UTC (enabled: false)\n") {
		t.Fatalf("expected mute lines, got:\n%s", text)
	}
}

func TestGetAlertConfigHandler_NotificationChannelTypeFilter(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
		notificationChannels: []NotificationChannel{
			{ID: 1, Name: "Checkout Slack", Type: "slack", Severity: "breach", ServiceFQID: "entity-1"},
			{ID: 2, Name: "Payments Email", Type: "email", Severity: "threat", ServiceFQID: "entity-2"},
		},
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
		NotificationChannelTypes: []string{"slack"},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if !strings.Contains(text, "ID: rule-1") {
		t.Fatalf("expected rule-1 (slack on entity-1), got:\n%s", text)
	}
	if strings.Contains(text, "ID: rule-2") || strings.Contains(text, "ID: rule-3") {
		t.Fatalf("expected only rule-1, got:\n%s", text)
	}
}

func TestGetAlertConfigHandler_NotificationChannelNameFilter(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
		notificationChannels: []NotificationChannel{
			{ID: 1, Name: "Checkout Slack", Type: "slack", Severity: "breach", ServiceFQID: "entity-1"},
			{ID: 2, Name: "Payments Email", Type: "email", Severity: "threat", ServiceFQID: "entity-2"},
		},
	}

	text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
		NotificationChannelNames: []string{"Payments Email"},
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if !strings.Contains(text, "ID: rule-2") {
		t.Fatalf("expected rule-2, got:\n%s", text)
	}
	if strings.Contains(text, "ID: rule-1") || strings.Contains(text, "ID: rule-3") {
		t.Fatalf("expected only rule-2, got:\n%s", text)
	}
}

func TestGetAlertConfigHandler_NotificationChannelSeverityFilter(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
		notificationChannels: []NotificationChannel{
			{ID: 1, Name: "Checkout Slack Breach", Type: "slack", Severity: "breach", ServiceFQID: "entity-1"},
			{ID: 2, Name: "Checkout Slack Threat", Type: "slack", Severity: "threat", ServiceFQID: "entity-1"},
			{ID: 3, Name: "Payments Email", Type: "email", Severity: "threat", ServiceFQID: "entity-2"},
		},
	}

	t.Run("severity only", func(t *testing.T) {
		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
			NotificationChannelSeverities: []string{"threat"},
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if !strings.Contains(text, "ID: rule-1") || !strings.Contains(text, "ID: rule-2") {
			t.Fatalf("expected rule-1 and rule-2, got:\n%s", text)
		}
		if strings.Contains(text, "ID: rule-3") {
			t.Fatalf("expected rule-3 excluded, got:\n%s", text)
		}
	})

	t.Run("type and severity on same binding", func(t *testing.T) {
		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
			NotificationChannelTypes:      []string{"slack"},
			NotificationChannelSeverities: []string{"breach"},
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if !strings.Contains(text, "ID: rule-1") {
			t.Fatalf("expected rule-1 only, got:\n%s", text)
		}
		if strings.Contains(text, "ID: rule-2") {
			t.Fatalf("slack+threat on entity-1 should not match slack+breach, got:\n%s", text)
		}
	})
}

func TestGetAlertConfigHandler_InvalidNotificationChannelSeverity(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}

	_, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{
		NotificationChannelSeverities: []string{"critical"},
	})
	if err == nil {
		t.Fatal("expected invalid notification_channel_severities to return an error")
	}
	if !strings.Contains(err.Error(), "notification_channel_severities") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetAlertConfigHandler_EnrichmentFormatting(t *testing.T) {
	t.Run("entity match includes alert group enrichment", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupEntities(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,
		}

		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{RuleID: "rule-1"})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}

		if !strings.Contains(text, "Alert Group: Checkout Alerts") {
			t.Fatalf("expected Alert Group enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Data Source: Grafana Prod") {
			t.Fatalf("expected Data Source enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Tags: prod, checkout") {
			t.Fatalf("expected Tags enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Team: checkout") {
			t.Fatalf("expected Team enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Tier: p1") {
			t.Fatalf("expected Tier enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Labels: domain=checkout, env=prod") {
			t.Fatalf("expected Labels enrichment, got:\n%s", text)
		}
		if !strings.Contains(text, "Notification Channels: Not configured") {
			t.Fatalf("expected Not configured notification channels, got:\n%s", text)
		}
	})

	t.Run("entity no match omits alert group enrichment", func(t *testing.T) {
		rules := AlertConfigResponse{
			{
				ID:               "rule-no-entity",
				OrganizationID:   "org-1",
				EntityID:         "entity-unknown",
				PrimaryIndicator: "latency_ms",
				CreatedAt:        1700000000,
				UpdatedAt:        1700000600,
				State:            "active",
				Severity:         "breach",
				Algorithm:        "static_threshold",
				RuleName:         "No entity rule",
			},
		}

		state := alertConfigTestServerState{
			alertRules:         rules,
			entityGroups:       sampleAlertGroupEntities(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,
		}

		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}

		if strings.Contains(text, "Alert Group:") {
			t.Fatalf("expected no Alert Group line for rule with unmatched entity, got:\n%s", text)
		}
	})
}

func TestGetAlertConfigHandler_InvalidRuleType(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}

	_, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{RuleType: "unknown"})
	if err == nil {
		t.Fatal("expected invalid rule type to return an error")
	}
	if !strings.Contains(err.Error(), "rule_type must be one of") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func executeGetAlertConfig(
	t *testing.T,
	state *alertConfigTestServerState,
	args GetAlertConfigArgs,
) (string, *mcp.CallToolResult, error) {
	t.Helper()

	server := newAlertConfigTestServer(t, state)
	defer server.Close()

	cfg := models.Config{
		APIBaseURL: server.URL,
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
	}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "test-access-token",
		ExpiresAt:   time.Now().Add(24 * time.Hour),
	}

	handler := NewGetAlertConfigHandler(server.Client(), cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		return "", result, err
	}

	return utils.GetTextContent(t, result), result, nil
}

func newAlertConfigTestServer(
	t *testing.T,
	state *alertConfigTestServerState,
) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointNotificationSettings:
			w.Header().Set("Content-Type", "application/json")
			status := state.notificationChannelsStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			if status == http.StatusOK {
				_ = json.NewEncoder(w).Encode(state.notificationChannels)
				return
			}
			_, _ = w.Write([]byte(`{"error":"notification channels failed"}`))
		case constants.EndpointAlertRules:
			w.Header().Set("Content-Type", "application/json")
			status := state.alertRulesStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			if status == http.StatusOK {
				_ = json.NewEncoder(w).Encode(state.alertRules)
				return
			}
			_, _ = w.Write([]byte(`{"error":"alert rules failed"}`))
		case constants.EndpointAlertsMonitor:
			state.monitorCalls.Add(1)
			if state.monitorStatus != 0 && state.monitorStatus != http.StatusOK {
				w.WriteHeader(state.monitorStatus)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(AlertsResponse{AlertRules: state.monitorRules})
		case constants.EndpointEntitiesList:
			state.entityLookupCalls++
			defer r.Body.Close()
			_ = json.NewDecoder(r.Body).Decode(&state.lastEntityRequest)

			w.Header().Set("Content-Type", "application/json")
			status := state.entityLookupStatus
			if status == 0 {
				status = http.StatusOK
			}
			w.WriteHeader(status)
			if status == http.StatusOK {
				groups := state.entityGroups
				if state.emulateUpstreamFilters {
					groups = applyUpstreamFilters(groups, state.lastEntityRequest)
				}
				_ = json.NewEncoder(w).Encode(groups)
				return
			}
			_, _ = w.Write([]byte(`{"error":"entity lookup failed"}`))
		default:
			// KPI list: /entities/{entity_id}/kpis
			// KPI lookup: /entities/{entity_id}/kpis/{kpi_id}
			if strings.HasPrefix(r.URL.Path, "/entities/") {
				parts := strings.Split(r.URL.Path, "/")
				if len(parts) == 4 && parts[3] == "kpis" {
					state.kpiCalls.Add(1)
					kpis := make([]kpiResponse, 0, len(state.kpiResponses))
					for _, kpi := range state.kpiResponses {
						kpis = append(kpis, kpi)
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(kpis)
					return
				}
				if len(parts) == 5 && parts[3] == "kpis" {
					state.kpiCalls.Add(1)
					kpiID := parts[4]
					if kpi, ok := state.kpiResponses[kpiID]; ok {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(kpi)
						return
					}
				}
			}
			http.NotFound(w, r)
		}
	}))
}

func TestGetAlertConfigHandler_KPIResolution(t *testing.T) {
	kpiID := "kpi-uuid-1"
	rules := AlertConfigResponse{
		{
			ID:               "rule-kpi",
			OrganizationID:   "org-1",
			EntityID:         "entity-1",
			PrimaryIndicator: "p99_latency",
			Expression:       "p99_latency",
			Condition:        "expr > 500",
			State:            "active",
			Severity:         "breach",
			Algorithm:        "static_threshold",
			RuleName:         "High P99",
			ExpressionArgs: map[string]AlertRuleExpressionArg{
				"p99_latency": {ID: kpiID},
			},
		},
	}

	t.Run("KPI resolved successfully", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:       rules,
			entityGroups:     sampleAlertGroupEntities(),
			alertRulesStatus: http.StatusOK,
			kpiResponses: map[string]kpiResponse{
				kpiID: {
					ID:   kpiID,
					Name: "p99_latency",
					Definition: kpiDefinition{
						Query: `histogram_quantile(0.99, rate(http_request_duration_seconds_bucket[5m]))`,
						Unit:  "seconds",
					},
				},
			},
		}

		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}

		if !strings.Contains(text, "histogram_quantile") {
			t.Fatalf("expected PromQL in response, got:\n%s", text)
		}
		if !strings.Contains(text, "Unit: seconds") {
			t.Fatalf("expected unit in response, got:\n%s", text)
		}
	})

	t.Run("KPI lookup failure shows note", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:       rules,
			entityGroups:     sampleAlertGroupEntities(),
			alertRulesStatus: http.StatusOK,
			kpiResponses:     map[string]kpiResponse{}, // kpiID not registered → 404
		}

		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{})
		if err != nil {
			t.Fatalf("handler should succeed even with KPI lookup failure, got: %v", err)
		}

		if !strings.Contains(text, "lookup failed") {
			t.Fatalf("expected lookup failure note in response, got:\n%s", text)
		}
		if !strings.Contains(text, "rule-kpi") {
			t.Fatalf("expected rule still present despite KPI failure, got:\n%s", text)
		}
	})

	t.Run("partial failure: one indicator resolves, one fails", func(t *testing.T) {
		kpiID2 := "kpi-uuid-2"
		multiRules := AlertConfigResponse{
			{
				ID:               "rule-multi",
				OrganizationID:   "org-1",
				EntityID:         "entity-1",
				PrimaryIndicator: "errors_total",
				Expression:       "errors_total / requests_total",
				Condition:        "expr > 0.05",
				State:            "active",
				Severity:         "breach",
				Algorithm:        "static_threshold",
				RuleName:         "High error rate",
				ExpressionArgs: map[string]AlertRuleExpressionArg{
					"errors_total":   {ID: kpiID},  // registered → resolves
					"requests_total": {ID: kpiID2}, // not registered → 404
				},
			},
		}

		state := alertConfigTestServerState{
			alertRules:       multiRules,
			entityGroups:     sampleAlertGroupEntities(),
			alertRulesStatus: http.StatusOK,
			kpiResponses: map[string]kpiResponse{
				kpiID: {
					ID:   kpiID,
					Name: "errors_total",
					Definition: kpiDefinition{
						Query: `sum(rate(http_errors_total[5m]))`,
						Unit:  "count",
					},
				},
				// kpiID2 intentionally absent → 404
			},
		}

		text, _, err := executeGetAlertConfig(t, &state, GetAlertConfigArgs{})
		if err != nil {
			t.Fatalf("handler should succeed with partial KPI failure, got: %v", err)
		}

		if !strings.Contains(text, "http_errors_total") {
			t.Fatalf("expected resolved PromQL for errors_total, got:\n%s", text)
		}
		if !strings.Contains(text, "lookup failed") {
			t.Fatalf("expected lookup failure note for requests_total, got:\n%s", text)
		}
		if !strings.Contains(text, "rule-multi") {
			t.Fatalf("expected rule present despite partial failure, got:\n%s", text)
		}
	})
}

func sampleAlertConfigRules() AlertConfigResponse {
	return AlertConfigResponse{
		{
			ID:                           "rule-1",
			OrganizationID:               "org-1",
			EntityID:                     "entity-1",
			PrimaryIndicator:             "latency_ms",
			CreatedAt:                    1700000000,
			UpdatedAt:                    1700000600,
			State:                        "active",
			ExternalRef:                  "checkout-latency",
			Severity:                     "breach",
			Algorithm:                    "static_threshold",
			RuleName:                     "High latency",
			MuteUntil:                    0,
			Properties:                   map[string]interface{}{"description": "High latency alert"},
			GroupTimeseriesNotifications: true,
		},
		{
			ID:                           "rule-2",
			OrganizationID:               "org-1",
			EntityID:                     "entity-2",
			PrimaryIndicator:             "error_rate",
			CreatedAt:                    1700001200,
			UpdatedAt:                    1700001800,
			State:                        "muted",
			ExternalRef:                  "payments-errors",
			Severity:                     "threat",
			Algorithm:                    "high_spike",
			RuleName:                     "Error spike",
			MuteUntil:                    1700003600,
			Properties:                   map[string]interface{}{"description": "Payments spike"},
			GroupTimeseriesNotifications: false,
		},
		{
			ID:                           "rule-3",
			OrganizationID:               "org-1",
			EntityID:                     "entity-3",
			PrimaryIndicator:             "cpu_usage",
			CreatedAt:                    1700002400,
			UpdatedAt:                    1700003000,
			State:                        "disabled",
			ExternalRef:                  "inventory-cpu",
			Severity:                     "breach",
			Algorithm:                    "inc_trend",
			RuleName:                     "CPU trend",
			MuteUntil:                    0,
			Properties:                   map[string]interface{}{"description": "Inventory CPU trend"},
			GroupTimeseriesNotifications: true,
		},
	}
}

func TestFormatAlertConfigRuleShowsEnabledOnNoDataOnly(t *testing.T) {
	enabled := formatAlertConfigRule(1, AlertRule{ID: "enabled", OnNoData: ptrString("alert")}, alertConfigRuleDetails{}, 0)
	off := formatAlertConfigRule(2, AlertRule{ID: "off"}, alertConfigRuleDetails{}, 0)
	if !strings.Contains(enabled, "On No Data: alert") || strings.Contains(off, "On No Data") {
		t.Fatalf("enabled = %q, off = %q", enabled, off)
	}
}

func sampleAlertGroupEntities() []groupedAlertGroupEntitiesResponse {
	return []groupedAlertGroupEntitiesResponse{
		{
			Entities: []alertGroupEntity{
				{
					ID:             "entity-1",
					Name:           "Checkout Alerts",
					Type:           "grafana-dashboard",
					EntityClass:    alertGroupEntityClassGrafanaAlerts,
					Tier:           "p1",
					DataSourceName: "Grafana Prod",
					Metadata: alertGroupEntityMetadata{
						Tags:   []string{"prod", "checkout"},
						Team:   "checkout",
						Labels: map[string]string{"env": "prod", "domain": "checkout"},
					},
				},
				{
					ID:             "entity-2",
					Name:           "Payments Monitor",
					Type:           "scheduled-search",
					EntityClass:    alertGroupEntityClassAlertManager,
					Tier:           "p2",
					DataSourceName: "Loki Payments",
					Metadata: alertGroupEntityMetadata{
						Tags:   []string{"payments", "staging"},
						Team:   "payments",
						Labels: map[string]string{"env": "staging"},
					},
				},
				{
					ID:             "entity-3",
					Name:           "Inventory Group",
					Type:           "alert-group",
					EntityClass:    alertGroupEntityClassAlertManager,
					DataSourceName: "Prometheus Inventory",
					Metadata: alertGroupEntityMetadata{
						Tags: []string{"inventory", "prod-east"},
					},
				},
			},
		},
	}
}

func assertAlertConfigResultIDs(t *testing.T, text string, expectedIDs []string) {
	t.Helper()

	expectedCountLine := fmt.Sprintf("Found %d alert rules:", len(expectedIDs))
	if !strings.Contains(text, expectedCountLine) {
		t.Fatalf("response did not contain count line %q:\n%s", expectedCountLine, text)
	}

	for _, id := range []string{"rule-1", "rule-2", "rule-3"} {
		expected := false
		for _, expectedID := range expectedIDs {
			if id == expectedID {
				expected = true
				break
			}
		}

		containsID := strings.Contains(text, fmt.Sprintf("ID: %s", id))
		if expected && !containsID {
			t.Fatalf("expected response to contain %s:\n%s", id, text)
		}
		if !expected && containsID {
			t.Fatalf("expected response to exclude %s:\n%s", id, text)
		}
	}
}

func TestAdaptiveAlertRuleType(t *testing.T) {
	if err := validateGetAlertConfigArgs(GetAlertConfigArgs{RuleType: "adaptive"}); err != nil {
		t.Fatal(err)
	}
	if got := alertConfigRuleType(AlertRule{Algorithm: "adaptive-threshold-v1"}); got != "adaptive" {
		t.Fatalf("rule type = %q", got)
	}
}
