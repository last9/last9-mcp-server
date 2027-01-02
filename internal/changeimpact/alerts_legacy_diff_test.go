package changeimpact

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
)

// legacyMatchService and legacyInstanceKey are the pre-#1012 implementations,
// kept verbatim as the oracle for the faster serviceMatcher and canonical key.
func legacyMatchService(rule alerting.AlertRuleData, inst alerting.AlertInstance, scope []string) (string, bool) {
	named := inst.GroupLabels
	if !legacyHasServiceKey(named) {
		named = inst.Annotations
	}
	for _, service := range scope {
		if strings.EqualFold(rule.AlertGroupName, service) {
			return service, true
		}
		for _, key := range serviceKeys {
			if v, ok := named[key]; ok && strings.EqualFold(fmt.Sprint(v), service) {
				return service, true
			}
		}
	}
	return "", false
}

func legacyHasServiceKey(m map[string]interface{}) bool {
	for _, key := range serviceKeys {
		if _, ok := m[key]; ok {
			return true
		}
	}
	return false
}

func legacyInstanceKey(inst alerting.AlertInstance) string {
	if inst.LabelHash != "" {
		return "hash:" + inst.LabelHash
	}
	labels, _ := json.Marshal(inst.GroupLabels)
	return "labels:" + string(labels)
}

// Names collide across case, Unicode folding (Kelvin sign, ß/SS, É) and JSON
// types, so random draws hit scope-order ties, label-over-annotation overrides
// and non-ASCII fallbacks far more often than real alert data does.
var diffNames = []string{"checkout", "Checkout", "CHECKOUT", "web", "Web", "k", "K", "\u212a", "café", "CAFÉ", "Café", "straße", "STRASSE", "123", "true", ""}

func randDiffValue(r *rand.Rand) interface{} {
	switch r.Intn(10) {
	case 0:
		return 123
	case 1:
		return true
	case 2:
		return nil
	default:
		return diffNames[r.Intn(len(diffNames))]
	}
}

// randDiffLabels returns a JSON-decoded map, so values carry the types the
// alerts API decoder produces (float64, bool, nil, string), in random key order.
func randDiffLabels(r *rand.Rand, keys []string) map[string]interface{} {
	m := map[string]interface{}{}
	for _, key := range keys {
		if r.Intn(3) == 0 {
			m[key] = randDiffValue(r)
		}
	}
	if len(m) == 0 && r.Intn(2) == 0 {
		return nil
	}
	raw, _ := json.Marshal(m)
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		panic(err)
	}
	return decoded
}

func randDiffScope(r *rand.Rand) []string {
	scope := make([]string, r.Intn(4))
	for i := range scope {
		scope[i] = diffNames[r.Intn(len(diffNames))]
	}
	return scope
}

func TestStartedInScopeMatchesLegacyOnRandomShapes(t *testing.T) {
	r := rand.New(rand.NewSource(1012))
	labelKeys := append([]string{"team", "env"}, serviceKeys...)
	window := apm.TimeWindow{Start: time.Unix(1000, 0), End: time.Unix(2000, 0)}

	for i := 0; i < 20000; i++ {
		rule := alerting.AlertRuleData{RuleID: "r", AlertGroupName: diffNames[r.Intn(len(diffNames))], Since: 1500}
		for n := r.Intn(4); n > 0; n-- {
			rule.Alerts = append(rule.Alerts, alerting.AlertInstance{
				GroupLabels: randDiffLabels(r, labelKeys),
				Annotations: randDiffLabels(r, serviceKeys),
			})
		}
		scope := alertScope{window: window, services: randDiffScope(r)}

		var want []string
		for _, inst := range rule.Alerts {
			if service, ok := legacyMatchService(rule, inst, scope.services); ok {
				want = append(want, service)
			}
		}
		var got []string
		for _, alert := range startedInScope(rule, scope) {
			got = append(got, alert.Service)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			raw, _ := json.Marshal(rule)
			t.Fatalf("scope %q, rule %s:\n got  %q\n want %q", scope.services, raw, got, want)
		}
		for _, inst := range rule.Alerts {
			service, ok := matchService(rule, inst, scope.services)
			wantService, wantOK := legacyMatchService(rule, inst, scope.services)
			if service != wantService || ok != wantOK {
				t.Fatalf("matchService(%q, %v, %v, %q) = (%q, %v), want (%q, %v)",
					rule.AlertGroupName, inst.GroupLabels, inst.Annotations, scope.services, service, ok, wantService, wantOK)
			}
		}
	}
}

// Dedup depends only on which instances share a key, so the new key must group
// decoded labels as json.Marshal did, except that null and empty labels (both
// "no labels") now share one key where json.Marshal told "null" from "{}".
func TestInstanceKeyPartitionsLikeLegacy(t *testing.T) {
	legacyKey := func(inst alerting.AlertInstance) string {
		if inst.GroupLabels == nil {
			inst.GroupLabels = map[string]interface{}{}
		}
		return legacyInstanceKey(inst)
	}
	r := rand.New(rand.NewSource(1012))
	keys := []string{"service", "env", "pod"}
	insts := make([]alerting.AlertInstance, 400)
	for i := range insts {
		insts[i] = alerting.AlertInstance{GroupLabels: randDiffLabels(r, keys)}
		if r.Intn(10) == 0 {
			insts[i].LabelHash = diffNames[r.Intn(len(diffNames))]
		}
	}
	for i := range insts {
		for j := i; j < len(insts); j++ {
			got := instanceKey(insts[i]) == instanceKey(insts[j])
			want := legacyKey(insts[i]) == legacyKey(insts[j])
			if got != want {
				t.Fatalf("same key = %v, legacy %v, for\n  %+v\n  %+v", got, want, insts[i], insts[j])
			}
		}
	}
}
