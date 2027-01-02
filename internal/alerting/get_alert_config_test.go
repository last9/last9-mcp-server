package alerting

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	listedRuleID     = regexp.MustCompile(`(?m)^  ID: (\S+)$`)
	listedNextCursor = regexp.MustCompile(`cursor="([^"]+)"`)
)

// pagingRules mirrors a production rule: an indicator, an expression and a runbook. Each rule
// is in its own alert group, so each needs its own KPI lookup.
func pagingRules(n, descriptionLen int) AlertConfigResponse {
	rules := make(AlertConfigResponse, n)
	for i := range rules {
		rules[i] = AlertRule{
			ID:             fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
			RuleName:       fmt.Sprintf("Checkout latency %03d", i),
			EntityID:       fmt.Sprintf("entity-%03d", i),
			State:          "active",
			Severity:       "breach",
			Algorithm:      "static_threshold",
			Expression:     "latency > 500",
			EvalWindow:     5,
			ExpressionArgs: map[string]AlertRuleExpressionArg{"latency": {ID: fmt.Sprintf("kpi-%03d", i)}},
			Properties: map[string]any{
				"description": strings.Repeat("d", descriptionLen),
				"runbook":     map[string]any{"link": fmt.Sprintf("https://runbooks.example.com/checkout/%03d", i)},
			},
		}
	}
	return rules
}

func pagingState(rules AlertConfigResponse) *alertConfigTestServerState {
	state := &alertConfigTestServerState{
		alertRules:   rules,
		entityGroups: sampleAlertGroupEntities(),
		monitorRules: []AlertRuleData{},
		kpiResponses: map[string]kpiResponse{},
	}
	for _, rule := range rules {
		id := rule.ExpressionArgs["latency"].ID
		state.kpiResponses[id] = kpiResponse{ID: id, Definition: kpiDefinition{
			Query: `histogram_quantile(0.95, sum by (le) (rate(http_server_request_duration_bucket{service_name="checkout"}[5m])))`, Unit: "ms",
		}}
	}
	return state
}

func alertConfigText(t *testing.T, state *alertConfigTestServerState, args GetAlertConfigArgs) string {
	t.Helper()
	text, _, err := executeGetAlertConfig(t, state, args)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func listedIDs(text string) []string {
	var ids []string
	for _, match := range listedRuleID.FindAllStringSubmatch(text, -1) {
		ids = append(ids, match[1])
	}
	return ids
}

func nextCursor(text string) string {
	if match := listedNextCursor.FindStringSubmatch(text); match != nil {
		return match[1]
	}
	return ""
}

func ruleIDs(rules AlertConfigResponse) []string {
	ids := make([]string, len(rules))
	for i, rule := range rules {
		ids[i] = rule.ID
	}
	return ids
}

func TestGetAlertConfigDefaultPageIsBounded(t *testing.T) {
	state := pagingState(pagingRules(271, 120))

	text := alertConfigText(t, state, GetAlertConfigArgs{})

	if len(text) > alertConfigResponseBound {
		t.Errorf("default response is %d bytes, want at most %d", len(text), alertConfigResponseBound)
	}
	if got := listedIDs(text); !slices.Equal(got, ruleIDs(state.alertRules[:maxAlertConfigPageRules])) {
		t.Errorf("listed %d rules %v, want the first %d", len(got), got, maxAlertConfigPageRules)
	}
	if !strings.HasPrefix(text, "Found 271 alert rules:\n\nShowing rules 1-25 in rule ID order. For the next page, repeat the same filters with cursor=") {
		t.Errorf("heading does not report the total and the next page:\n%.400s", text)
	}
	if got := state.kpiCalls.Load(); got != maxAlertConfigPageRules {
		t.Errorf("KPI lookups = %d, want one per listed rule (%d)", got, maxAlertConfigPageRules)
	}
	if got := strings.Count(text, "  Recent Evaluations (1-minute samples"); got != maxAlertConfigPageRules {
		t.Errorf("rules with evaluation history = %d, want %d", got, maxAlertConfigPageRules)
	}
}

func TestGetAlertConfigPageLooksUpEachAlertGroupOnce(t *testing.T) {
	rules := pagingRules(40, 0)
	for i := range rules {
		rules[i].EntityID = fmt.Sprintf("entity-%d", i%5)
	}
	state := pagingState(rules)

	text := alertConfigText(t, state, GetAlertConfigArgs{})

	if got := state.kpiCalls.Load(); got != 5 {
		t.Errorf("KPI lookups = %d, want one per alert group on the page (5)", got)
	}
	if got := strings.Count(text, "      Unit: ms\n"); got != maxAlertConfigPageRules {
		t.Errorf("rules with a resolved KPI = %d, want %d", got, maxAlertConfigPageRules)
	}
}

func TestGetAlertConfigCursorPagingReturnsEveryRuleOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		descriptionLen     int
		minPages, maxPages int
	}{
		"rule-limited pages":             {descriptionLen: 120, minPages: 3, maxPages: 3},
		"byte-limited pages":             {descriptionLen: 3000, minPages: 4, maxPages: 59},
		"rules larger than the byte cap": {descriptionLen: alertConfigResponseBound, minPages: 60, maxPages: 60},
	} {
		t.Run(name, func(t *testing.T) {
			rules := pagingRules(60, tc.descriptionLen)
			state := pagingState(slices.Clone(rules))
			var got []string
			var args GetAlertConfigArgs
			for page := 1; ; page++ {
				slices.Reverse(state.alertRules)
				text := alertConfigText(t, state, args)
				ids := listedIDs(text)
				if len(text) > alertConfigResponseBound && len(ids) > 1 {
					t.Errorf("page %d lists %d rules in %d bytes, want at most %d", page, len(ids), len(text), alertConfigResponseBound)
				}
				if want := fmt.Sprintf("Showing rules %d-%d ", len(got)+1, len(got)+len(ids)); !strings.Contains(text, want) {
					t.Errorf("page %d does not say %q:\n%.300s", page, want, text)
				}
				if want := fmt.Sprintf("Alert Rule %d:\n", len(got)+1); !strings.Contains(text, want) {
					t.Errorf("page %d does not number its first rule %q", page, want)
				}
				got = append(got, ids...)
				if args.Cursor = nextCursor(text); args.Cursor == "" {
					if !strings.Contains(text, "the last page") {
						t.Errorf("page %d has no cursor but is not marked last:\n%.300s", page, text)
					}
					if page < tc.minPages || page > tc.maxPages {
						t.Errorf("paged in %d calls, want %d to %d", page, tc.minPages, tc.maxPages)
					}
					if got, most := int(state.kpiCalls.Load()), len(rules)+page*(kpiLookupConcurrency-1); got > most {
						t.Errorf("KPI lookups = %d for %d rules in %d pages, want at most %d (one batch wasted per page)", got, len(rules), page, most)
					}
					break
				}
				if page > len(rules) {
					t.Fatal("cursor paging never ended")
				}
			}
			if !slices.Equal(got, ruleIDs(rules)) {
				t.Errorf("paged rules = %v, want each of %d once", got, len(rules))
			}
		})
	}
}

// A rule larger than the page on its own is listed with its free text shortened, so its
// structured fields after that text survive and the page's cursor stays within the bound.
func TestGetAlertConfigShortensOversizedRuleFreeText(t *testing.T) {
	huge := strings.Repeat("x", 2*alertConfigResponseBound)
	for name, oversize := range map[string]func(*AlertRule){
		"description": func(r *AlertRule) { r.Properties["description"] = huge },
		"expression":  func(r *AlertRule) { r.Expression = huge },
		"rule name":   func(r *AlertRule) { r.RuleName = huge },
		"many fields": func(r *AlertRule) {
			r.Expression = huge[:alertConfigResponseBound/2]
			r.Condition = huge[:alertConfigResponseBound/2]
			r.Properties["description"] = huge[:alertConfigResponseBound/2]
		},
		// Short values leave no free text to shorten; the property count is what overflows.
		"many short properties": func(r *AlertRule) {
			for i := range alertConfigResponseBound / 8 {
				r.Properties[fmt.Sprintf("p%05d", i)] = "v"
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			rules := pagingRules(3, 120)
			oversize(&rules[0])
			state := pagingState(rules)

			text := alertConfigText(t, state, GetAlertConfigArgs{})

			if len(text) > alertConfigResponseBound {
				t.Errorf("page is %d bytes, want at most %d", len(text), alertConfigResponseBound)
			}
			if got := listedIDs(text); !slices.Equal(got, ruleIDs(rules[:1])) {
				t.Errorf("listed %v, want only the oversized rule", got)
			}
			for _, want := range []string{"  Severity: breach\n", "  Updated: ", "  Group Timeseries Notifications: false\n"} {
				if !strings.Contains(text, want) {
					t.Errorf("oversized rule lost %q", want)
				}
			}
			if !regexp.MustCompile(`\[truncated \d+ (bytes|properties)\]`).MatchString(text) {
				t.Errorf("shortened text is not marked [truncated N bytes] or [truncated N properties]")
			}
			next := alertConfigText(t, state, GetAlertConfigArgs{Cursor: nextCursor(text)})
			if got := listedIDs(next); !slices.Equal(got, ruleIDs(rules[1:])) {
				t.Errorf("next page = %v, want the rules after the oversized one", got)
			}
		})
	}
}

func TestGetAlertConfigCursorSurvivesDeletedRules(t *testing.T) {
	rules := pagingRules(40, 0)
	state := pagingState(rules)
	first := alertConfigText(t, state, GetAlertConfigArgs{})
	state.alertRules = slices.Clone(rules[maxAlertConfigPageRules:])

	text := alertConfigText(t, state, GetAlertConfigArgs{Cursor: nextCursor(first)})

	if got := listedIDs(text); !slices.Equal(got, ruleIDs(rules[maxAlertConfigPageRules:])) {
		t.Errorf("second page after deleting the first = %v, want the other 15 rules", got)
	}
}

func TestGetAlertConfigCursorPastTheLastRule(t *testing.T) {
	rules := pagingRules(26, 0)
	state := pagingState(rules)
	first := alertConfigText(t, state, GetAlertConfigArgs{})
	state.alertRules = slices.Clone(rules[:25])

	text := alertConfigText(t, state, GetAlertConfigArgs{Cursor: nextCursor(first)})

	if text != "Found 25 alert rules:\n\nNo rules follow this cursor.\n\n" {
		t.Errorf("text = %q", text)
	}
}

func TestGetAlertConfigLimit(t *testing.T) {
	state := pagingState(pagingRules(4, 0))
	for _, tc := range []struct {
		limit, want int
		hasCursor   bool
	}{
		{limit: 1, want: 1, hasCursor: true},
		{limit: 3, want: 3, hasCursor: true},
		{limit: 4, want: 4},
		{limit: maxAlertConfigPageRules, want: 4},
	} {
		text := alertConfigText(t, state, GetAlertConfigArgs{Limit: &tc.limit})
		if got := len(listedIDs(text)); got != tc.want || (nextCursor(text) != "") != tc.hasCursor {
			t.Errorf("limit %d: %d rules, cursor %q", tc.limit, got, nextCursor(text))
		}
		if !tc.hasCursor && strings.Contains(text, "Showing rules") {
			t.Errorf("limit %d: complete result carries a paging note:\n%.200s", tc.limit, text)
		}
	}
}

func TestGetAlertConfigPagesWithinFilters(t *testing.T) {
	rules := pagingRules(60, 0)
	for i := range rules {
		if i%2 == 1 {
			rules[i].Severity = "threat"
		}
	}
	state := pagingState(rules)
	limit := 10

	first := alertConfigText(t, state, GetAlertConfigArgs{Severity: "threat", SearchTerm: "Checkout"})
	second := alertConfigText(t, state, GetAlertConfigArgs{Severity: "Threat", SearchTerm: "checkout", Cursor: nextCursor(first), Limit: &limit})

	if !strings.Contains(first, "Found 30 alert rules:\n\nShowing rules 1-25 ") || !strings.Contains(second, "Found 30 alert rules:\n\nShowing rules 26-30 ") {
		t.Errorf("pages do not count the filtered rules:\n%.200s\n%.200s", first, second)
	}
	if ids := append(listedIDs(first), listedIDs(second)...); len(ids) != 30 || strings.Contains(first+second, "  Severity: breach\n") {
		t.Errorf("listed %d rules, want the 30 threat rules", len(ids))
	}
}

func TestGetAlertConfigRejectsInvalidPagingBeforeRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request to %s", r.URL.Path)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer srv.Close()
	handler := NewGetAlertConfigHandler(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	})
	zero, negative, tooMany := 0, -1, maxAlertConfigPageRules+1
	unfiltered := alertConfigFilterKey(GetAlertConfigArgs{})

	for name, tc := range map[string]struct {
		args GetAlertConfigArgs
		want string
	}{
		"zero limit":      {GetAlertConfigArgs{Limit: &zero}, "limit must be between 1 and 25, got 0"},
		"negative limit":  {GetAlertConfigArgs{Limit: &negative}, "limit must be between 1 and 25, got -1"},
		"limit over max":  {GetAlertConfigArgs{Limit: &tooMany}, "limit must be between 1 and 25, got 26"},
		"not base64":      {GetAlertConfigArgs{Cursor: "not a cursor"}, "cursor is malformed"},
		"no rule ID":      {GetAlertConfigArgs{Cursor: encodeAlertConfigCursor("", unfiltered)}, "cursor is malformed"},
		"filter added":    {GetAlertConfigArgs{Cursor: encodeAlertConfigCursor("rule-1", unfiltered), Severity: "breach"}, "different filters"},
		"filter replaced": {GetAlertConfigArgs{Cursor: encodeAlertConfigCursor("rule-1", alertConfigFilterKey(GetAlertConfigArgs{RuleName: "checkout"})), SearchTerm: "checkout"}, "different filters"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAlertConfigFilterKeyCanonicalizesEquivalentFilters(t *testing.T) {
	base := GetAlertConfigArgs{
		RuleID:                        "rule-1",
		RuleName:                      "checkout",
		Severity:                      "breach",
		Tags:                          []string{"prod", "tier-1"},
		NotificationChannelTypes:      []string{"slack", "pagerduty"},
		NotificationChannelNames:      []string{"ops-alerts", "oncall"},
		NotificationChannelSeverities: []string{"breach", "threat"},
	}
	equivalent := GetAlertConfigArgs{
		AlertRuleID:                   " RULE-1 ",
		RuleName:                      "  Checkout ",
		Severity:                      " BREACH",
		Tags:                          []string{" Tier-1 ", "prod", "PROD", ""},
		NotificationChannelTypes:      []string{"PagerDuty", " slack "},
		NotificationChannelNames:      []string{"Oncall", "ops-alerts", "oncall"},
		NotificationChannelSeverities: []string{"THREAT", " breach "},
	}
	if got, want := alertConfigFilterKey(equivalent), alertConfigFilterKey(base); got != want {
		t.Fatalf("equivalent filter keys differ: got %q, want %q", got, want)
	}
	different := base
	different.Tags = []string{"prod", "tier-2"}
	if alertConfigFilterKey(different) == alertConfigFilterKey(base) {
		t.Fatal("different tags must produce distinct cursor filter keys")
	}
}
