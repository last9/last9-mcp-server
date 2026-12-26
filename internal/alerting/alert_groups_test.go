package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetAlertGroupsHandler_InventoryAndCounts(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}

	body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	resp := decodeAlertGroupsResponse(t, body)
	if resp.Count != 4 {
		t.Fatalf("expected 4 groups including zero-rule entity, got %d: %s", resp.Count, body)
	}
	if state.entityLookupCalls != 1 {
		t.Fatalf("expected 1 entity lookup, got %d", state.entityLookupCalls)
	}

	byID := alertGroupsByID(resp.Groups)
	assertAlertGroupCounts(t, byID["entity-1"], 1, 1, 0)
	assertAlertGroupCounts(t, byID["entity-2"], 1, 1, 0)
	assertAlertGroupCounts(t, byID["entity-3"], 1, 0, 1)
	assertAlertGroupCounts(t, byID["entity-4"], 0, 0, 0)

	checkout := byID["entity-1"]
	if checkout.Team != "checkout" || checkout.Tier != "p1" || checkout.EntityClass != alertGroupEntityClassGrafanaAlerts {
		t.Fatalf("unexpected checkout group: %+v", checkout)
	}
	if checkout.Metadata.Labels["domain"] != "checkout" || checkout.Metadata.Labels["env"] != "prod" {
		t.Fatalf("unexpected checkout labels: %+v", checkout.Metadata.Labels)
	}

	unlabeled := byID["entity-3"]
	if unlabeled.Team != "" || unlabeled.Tier != "" {
		t.Fatalf("unlabeled group should have empty team/tier, got %+v", unlabeled)
	}
	if unlabeled.Metadata.Labels == nil || len(unlabeled.Metadata.Labels) != 0 {
		t.Fatalf("unlabeled group should emit empty labels object, got %#v", unlabeled.Metadata.Labels)
	}

	if resp.Groups[0].Name != "Checkout Alerts" {
		t.Fatalf("groups should be sorted by name, first was %q", resp.Groups[0].Name)
	}
}

func TestGetAlertGroupsHandler_Filters(t *testing.T) {
	t.Run("team", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,

			emulateUpstreamFilters: true,
		}
		body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{Team: "PAYMENTS"})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		resp := decodeAlertGroupsResponse(t, body)
		assertAlertGroupIDs(t, resp, []string{"entity-2"})
		assertHasEntityFilter(t, state.lastEntityRequest, entityFilterTeam, "PAYMENTS", "PAYMENTS", entityFilterEqual)
	})

	t.Run("tier", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,

			emulateUpstreamFilters: true,
		}
		body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{Tier: "P1"})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		resp := decodeAlertGroupsResponse(t, body)
		assertAlertGroupIDs(t, resp, []string{"entity-1", "entity-4"})
		assertHasEntityFilter(t, state.lastEntityRequest, entityFilterTier, "P1", "P1", entityFilterEqual)
	})

	t.Run("label pair", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,
		}
		body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{
			LabelKey:   "domain",
			LabelValue: "checkout",
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		resp := decodeAlertGroupsResponse(t, body)
		assertAlertGroupIDs(t, resp, []string{"entity-1"})
		assertNoEntityFilterOfType(t, state.lastEntityRequest, "label")
	})

	t.Run("team is exact not substring", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,

			emulateUpstreamFilters: true,
		}
		body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{Team: "pay"})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		resp := decodeAlertGroupsResponse(t, body)
		if resp.Count != 0 {
			t.Fatalf("substring team=pay must not match team=payments, got %v", groupIDs(resp.Groups))
		}
	})

	t.Run("alert group name", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusOK,

			emulateUpstreamFilters: true,
		}
		body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{AlertGroupName: "payments"})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		assertAlertGroupIDs(t, decodeAlertGroupsResponse(t, body), []string{"entity-2"})
	})
}

func TestGetAlertGroupsHandler_UnpairedLabelArgs(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupEntities(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}

	t.Run("label_key only", func(t *testing.T) {
		_, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{LabelKey: "domain"})
		if err == nil {
			t.Fatal("expected unpaired label_key to error")
		}
		if err.Error() != "label_key and label_value must be set together" {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("label_value only", func(t *testing.T) {
		_, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{LabelValue: "checkout"})
		if err == nil {
			t.Fatal("expected unpaired label_value to error")
		}
		if err.Error() != "label_key and label_value must be set together" {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestGetAlertGroupsHandler_UpstreamErrors(t *testing.T) {
	t.Run("entity lookup failed", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupEntities(),
			alertRulesStatus:   http.StatusOK,
			entityLookupStatus: http.StatusInternalServerError,
		}
		_, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{})
		if err == nil {
			t.Fatal("expected entity lookup failure")
		}
	})

	t.Run("alert rules failed", func(t *testing.T) {
		state := alertConfigTestServerState{
			alertRules:         sampleAlertConfigRules(),
			entityGroups:       sampleAlertGroupEntities(),
			alertRulesStatus:   http.StatusInternalServerError,
			entityLookupStatus: http.StatusOK,
		}
		_, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{})
		if err == nil {
			t.Fatal("expected alert rules failure")
		}
	})
}

func TestGetAlertGroupsHandler_EmptyInventory(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         AlertConfigResponse{},
		entityGroups:       []groupedAlertGroupEntitiesResponse{{Entities: []alertGroupEntity{}}},
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}
	body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	resp := decodeAlertGroupsResponse(t, body)
	if resp.Count != 0 || resp.Groups == nil || len(resp.Groups) != 0 {
		t.Fatalf("expected empty groups array, got %s", body)
	}
}

// get_workspace_overview reports CountAlertGroups as the count get_alert_groups
// returns with no filters; the two must not drift.
func TestCountAlertGroupsMatchesUnfilteredGetAlertGroups(t *testing.T) {
	inventories := map[string][]groupedAlertGroupEntitiesResponse{
		"with zero-rule entity":   sampleAlertGroupsWithZeroRuleEntity(),
		"case-variant label keys": sampleAlertGroupsWithCaseVariantLabelKeys(),
		"empty":                   {{Entities: []alertGroupEntity{}}},
	}
	for name, groups := range inventories {
		t.Run(name, func(t *testing.T) {
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       groups,
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusOK,
			}
			body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{})
			if err != nil {
				t.Fatal(err)
			}
			server, cfg := newAlertGroupsTestServer(t, &state)
			n, err := CountAlertGroups(context.Background(), server.Client(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if want := decodeAlertGroupsResponse(t, body).Count; n != want {
				t.Fatalf("CountAlertGroups = %d, get_alert_groups count = %d", n, want)
			}
		})
	}
}

// The overview counts groups from the lookup alone: get_alert_groups' rule
// fetch only adds per-group rule counts, so an unreadable rules endpoint
// fails get_alert_groups but leaves the count known.
func TestCountAlertGroupsNeedsNoAlertRules(t *testing.T) {
	state := alertConfigTestServerState{
		entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
		alertRulesStatus:   http.StatusInternalServerError,
		entityLookupStatus: http.StatusOK,
	}
	if _, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{}); err == nil {
		t.Fatal("get_alert_groups succeeded with alert rules unreadable")
	}
	server, cfg := newAlertGroupsTestServer(t, &state)
	n, err := CountAlertGroups(context.Background(), server.Client(), cfg)
	if err != nil {
		t.Fatalf("CountAlertGroups failed on the rules endpoint it does not need: %v", err)
	}
	if n == 0 {
		t.Fatal("CountAlertGroups = 0, want the looked-up groups")
	}
}

func executeGetAlertGroups(
	t *testing.T,
	state *alertConfigTestServerState,
	args GetAlertGroupsArgs,
) (string, *mcp.CallToolResult, error) {
	t.Helper()

	server, cfg := newAlertGroupsTestServer(t, state)
	// Close waits for in-flight handlers, so a request the handler abandoned
	// cannot still be writing state when the caller reads it.
	defer server.Close()
	handler := NewGetAlertGroupsHandler(server.Client(), cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		return "", result, err
	}

	return utils.GetTextContent(t, result), result, nil
}

func newAlertGroupsTestServer(t *testing.T, state *alertConfigTestServerState) (*httptest.Server, models.Config) {
	t.Helper()
	server := newAlertConfigTestServer(t, state)
	t.Cleanup(server.Close)
	cfg := models.Config{
		APIBaseURL: server.URL,
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
	}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "test-access-token",
		ExpiresAt:   time.Now().Add(24 * time.Hour),
	}
	return server, cfg
}

func decodeAlertGroupsResponse(t *testing.T, body string) alertGroupsResponse {
	t.Helper()
	var resp alertGroupsResponse
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("response is not JSON: %v\n%s", err, body)
	}
	return resp
}

func alertGroupsByID(groups []alertGroupResult) map[string]alertGroupResult {
	out := make(map[string]alertGroupResult, len(groups))
	for _, group := range groups {
		out[group.ID] = group
	}
	return out
}

func assertAlertGroupCounts(t *testing.T, group alertGroupResult, total, enabled, disabled int) {
	t.Helper()
	if group.ID == "" {
		t.Fatal("missing group")
	}
	if group.RulesCount != total || group.EnabledRulesCount != enabled || group.DisabledRulesCount != disabled {
		t.Fatalf("%s counts: got %d/%d/%d want %d/%d/%d", group.ID, group.RulesCount, group.EnabledRulesCount, group.DisabledRulesCount, total, enabled, disabled)
	}
}

func assertAlertGroupIDs(t *testing.T, resp alertGroupsResponse, want []string) {
	t.Helper()
	if resp.Count != len(want) {
		t.Fatalf("count=%d want %d ids=%v", resp.Count, len(want), groupIDs(resp.Groups))
	}
	got := groupIDs(resp.Groups)
	if len(got) != len(want) {
		t.Fatalf("ids=%v want %v", got, want)
	}
	wantSet := make(map[string]struct{}, len(want))
	for _, id := range want {
		wantSet[id] = struct{}{}
	}
	for _, id := range got {
		if _, ok := wantSet[id]; !ok {
			t.Fatalf("ids=%v want %v", got, want)
		}
	}
}

func groupIDs(groups []alertGroupResult) []string {
	ids := make([]string, 0, len(groups))
	for _, group := range groups {
		ids = append(ids, group.ID)
	}
	return ids
}

func assertNoEntityFilterOfType(t *testing.T, req filterAlertGroupEntitiesRequest, filterType string) {
	t.Helper()
	for _, filter := range req.Filters {
		if filter.FilterType == filterType {
			t.Fatalf("filter type=%s must not be sent upstream, got %#v", filterType, filter)
		}
	}
}

func assertHasEntityFilter(t *testing.T, req filterAlertGroupEntitiesRequest, filterType, key, value, operator string) {
	t.Helper()
	for _, filter := range req.Filters {
		if filter.FilterType == filterType && filter.FilterKey == key && filter.FilterValue == value && filter.Operator == operator {
			return
		}
	}
	t.Fatalf("missing filter type=%s key=%s value=%s operator=%s in %#v", filterType, key, value, operator, req.Filters)
}

func sampleAlertGroupsWithZeroRuleEntity() []groupedAlertGroupEntitiesResponse {
	groups := sampleAlertGroupEntities()
	groups[0].Entities = append(groups[0].Entities, alertGroupEntity{
		ID:             "entity-4",
		Name:           "Infra Host Fleet",
		Type:           "alert-group",
		EntityClass:    alertGroupEntityClassAlertManager,
		Tier:           "p1",
		DataSourceName: "Prometheus",
		Metadata: alertGroupEntityMetadata{
			Team:   "infra",
			Labels: map[string]string{"env": "prod"},
		},
	})
	return groups
}

func TestGetAlertGroupsHandler_LabelMatchIsCaseInsensitive(t *testing.T) {
	for _, tc := range []struct {
		name       string
		labelKey   string
		labelValue string
	}{
		{"exact", "domain", "checkout"},
		{"value case differs", "domain", "CheckOut"},
		{"key case differs", "DOMAIN", "checkout"},
		{"both case differ", "Domain", "CHECKOUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusOK,

				emulateUpstreamFilters: true,
			}
			body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{
				LabelKey:   tc.labelKey,
				LabelValue: tc.labelValue,
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			assertAlertGroupIDs(t, decodeAlertGroupsResponse(t, body), []string{"entity-1"})
			assertNoEntityFilterOfType(t, state.lastEntityRequest, "label")
		})
	}
}

func TestGetAlertGroupsHandler_LabelValueStillExactNotSubstring(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupsWithZeroRuleEntity(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}
	body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{
		LabelKey:   "domain",
		LabelValue: "check",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	resp := decodeAlertGroupsResponse(t, body)
	if resp.Count != 0 {
		t.Fatalf("substring domain=check must not match domain=checkout, got %v", groupIDs(resp.Groups))
	}
}

// sampleAlertGroupsWithCaseVariantLabelKeys adds an entity that stores two
// label keys differing only by case ("domain" and "Domain") with different
// values. Compass treats label keys as byte-exact, so both coexist; the
// case-insensitive filter must match the entity regardless of the casing
// used in the query key.
func sampleAlertGroupsWithCaseVariantLabelKeys() []groupedAlertGroupEntitiesResponse {
	groups := sampleAlertGroupEntities()
	groups[0].Entities = append(groups[0].Entities, alertGroupEntity{
		ID:             "entity-5",
		Name:           "ZZZ Duplicate Label Keys",
		Type:           "alert-group",
		EntityClass:    alertGroupEntityClassGrafanaAlerts,
		Tier:           "p1",
		DataSourceName: "Grafana Prod",
		Metadata: alertGroupEntityMetadata{
			Team:   "checkout",
			Labels: map[string]string{"domain": "checkout", "Domain": "other"},
		},
	})
	return groups
}

// TestGetAlertGroupsHandler_LabelCaseInsensitiveAcrossDuplicateCaseVariantKeys
// guards the documented case-insensitive label filter against the regression
// where an entity carries duplicate case-variant keys with different values.
// Both entity-1 ({"domain":"checkout"}) and entity-5
// ({"domain":"checkout","Domain":"other"}) must match for every casing of the
// query key — the previous single-value resolution dropped entity-5 whenever
// the query key's casing selected the "Domain"->"other" variant.
func TestGetAlertGroupsHandler_LabelCaseInsensitiveAcrossDuplicateCaseVariantKeys(t *testing.T) {
	for _, tc := range []struct {
		name       string
		labelKey   string
		labelValue string
	}{
		{"lowercase key", "domain", "checkout"},
		{"uppercase key", "DOMAIN", "checkout"},
		{"mixed case key", "Domain", "CHECKOUT"},
		{"arbitrary case key", "DoMaIn", "CheCkOut"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := alertConfigTestServerState{
				alertRules:         sampleAlertConfigRules(),
				entityGroups:       sampleAlertGroupsWithCaseVariantLabelKeys(),
				alertRulesStatus:   http.StatusOK,
				entityLookupStatus: http.StatusOK,
			}
			body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{
				LabelKey:   tc.labelKey,
				LabelValue: tc.labelValue,
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			assertAlertGroupIDs(t, decodeAlertGroupsResponse(t, body), []string{"entity-1", "entity-5"})
			assertNoEntityFilterOfType(t, state.lastEntityRequest, "label")
		})
	}
}

func TestGetAlertGroupsHandler_LabelFilterRejectsNonMatchingValue(t *testing.T) {
	state := alertConfigTestServerState{
		alertRules:         sampleAlertConfigRules(),
		entityGroups:       sampleAlertGroupsWithCaseVariantLabelKeys(),
		alertRulesStatus:   http.StatusOK,
		entityLookupStatus: http.StatusOK,
	}
	body, _, err := executeGetAlertGroups(t, &state, GetAlertGroupsArgs{
		LabelKey:   "domain",
		LabelValue: "payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	resp := decodeAlertGroupsResponse(t, body)
	if resp.Count != 0 {
		t.Fatalf("domain=payments must match no entity, got %v", groupIDs(resp.Groups))
	}
}

// TestMatchesAlertGroupEntityFilters_LabelCaseInsensitiveDuplicateCaseVariantKeys
// is the direct regression test for the case-sensitivity violation: the same
// entity and labels must accept the matching value regardless of the casing
// of the query key, even when duplicate case-variant keys hold different
// values. Under the previous implementation the match outcome depended on the
// query key casing because a single value was resolved before comparison.
func TestMatchesAlertGroupEntityFilters_LabelCaseInsensitiveDuplicateCaseVariantKeys(t *testing.T) {
	labels := map[string]string{"domain": "checkout", "Domain": "other"}
	entity := alertGroupEntity{Metadata: alertGroupEntityMetadata{Labels: labels}}

	for _, tc := range []struct {
		name       string
		labelKey   string
		labelValue string
		want       bool
	}{
		{"lowercase key matches lowercase variant", "domain", "checkout", true},
		{"uppercase key matches lowercase variant", "DOMAIN", "checkout", true},
		{"mixed key matches lowercase variant", "Domain", "checkout", true},
		{"value case differs", "DOMAIN", "CheckOut", true},
		{"lowercase key matches uppercase variant", "domain", "other", true},
		{"uppercase key matches uppercase variant", "DOMAIN", "other", true},
		{"non-matching value rejected", "domain", "payments", false},
		{"non-matching key rejected", "env", "prod", false},
		{"nil labels no match", "domain", "checkout", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := entity
			if tc.name == "nil labels no match" {
				e = alertGroupEntity{Metadata: alertGroupEntityMetadata{Labels: nil}}
			}
			got := matchesAlertGroupEntityFilters(e, true, alertGroupEntityQuery{
				LabelKey:   tc.labelKey,
				LabelValue: tc.labelValue,
			})
			if got != tc.want {
				t.Fatalf("matchesAlertGroupEntityFilters(label_key=%q, label_value=%q) = %v, want %v",
					tc.labelKey, tc.labelValue, got, tc.want)
			}
		})
	}
}
