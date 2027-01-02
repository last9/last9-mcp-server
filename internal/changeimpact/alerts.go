package changeimpact

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

// envLabels are the group labels alert rules use to name an environment.
var envLabels = []string{"env", "environment", "deployment_environment", "deployment.environment"}

// serviceKeys are the group label and annotation keys alert rules use to name a service.
var serviceKeys = []string{"service", "service_name", "service.name"}

type alertScope struct {
	window   apm.TimeWindow
	services []string
	// env is exact; empty means every environment.
	env string
}

// fetchStartedAlerts returns alerts for scope that started firing inside
// its window, earliest first, one per alert instance. Slices run latest
// first, so an instance several slices list keeps its newest state.
func fetchStartedAlerts(ctx context.Context, client *http.Client, cfg models.Config, scope alertScope) ([]StartedAlert, error) {
	slices := alertMonitorSlices(scope.window)
	responses := make([]alerting.AlertsResponse, len(slices))
	fetches := make([]func(context.Context) error, len(slices))
	for i, q := range slices {
		fetches[i] = func(ctx context.Context) error {
			var err error
			responses[i], err = alerting.FetchAlertsMonitor(ctx, client, cfg, q)
			return err
		}
	}
	if err := utils.RunOrdered(ctx, fetches...); err != nil {
		return nil, err
	}
	sm := newServiceMatcher(scope.services)
	seen := map[string]bool{}
	var started []StartedAlert
	for _, resp := range responses {
		for _, rule := range resp.AlertRules {
			for _, a := range startedInScopeWithMatcher(rule, scope, sm) {
				key := a.RuleID + "\x00" + a.instance
				if !seen[key] {
					seen[key] = true
					started = append(started, a)
				}
			}
		}
	}
	sort.SliceStable(started, func(i, j int) bool {
		if started[i].startedUnix != started[j].startedUnix {
			return started[i].startedUnix < started[j].startedUnix
		}
		return started[i].RuleID < started[j].RuleID
	})
	return started, nil
}

// startedInScope matches a rule to a scoped service by a service group label
// or annotation, or by its alert group's name, and keeps instances whose firing began
// inside the window. An instance without its own start falls back to the
// rule's; a rule with no instances has nothing firing and yields none. With an
// env, instances labelled with another env are dropped.
func startedInScope(rule alerting.AlertRuleData, scope alertScope) []StartedAlert {
	return startedInScopeWithMatcher(rule, scope, newServiceMatcher(scope.services))
}

func startedInScopeWithMatcher(rule alerting.AlertRuleData, scope alertScope, sm serviceMatcher) []StartedAlert {
	if len(scope.services) == 0 || len(rule.Alerts) == 0 {
		return nil
	}
	window := scope.window
	startUnix, endUnix := window.Start.Unix(), window.End.Unix()
	groupBest := len(sm.scope)
	if idx, ok := sm.match(rule.AlertGroupName); ok {
		groupBest = idx
	}
	var out []StartedAlert
	for _, inst := range rule.Alerts {
		since := inst.Since
		if since == 0 {
			since = rule.Since
		}
		if since < startUnix || since > endUnix {
			continue
		}
		service, ok := matchServiceWithMatcher(inst, sm, groupBest)
		if !ok {
			continue
		}
		envMatch, ok := matchEnv(inst, scope.env)
		if !ok {
			continue
		}
		out = append(out, StartedAlert{
			RuleID: rule.RuleID, RuleName: rule.RuleName, AlertGroup: rule.AlertGroupName,
			Severity: rule.Severity, State: firstNonEmpty(inst.State, rule.State),
			StartedAt: time.Unix(since, 0).UTC().Format(time.RFC3339), Service: service,
			EnvMatch: envMatch, env: envLabel(inst), startedUnix: since, instance: instanceKey(inst),
		})
	}
	return out
}

// instanceKey identifies an alert instance within its rule: by label hash, or
// by its group labels when the hash is missing. Instances of one rule can
// start in the same second, so a start time cannot tell them apart.
func instanceKey(inst alerting.AlertInstance) string {
	if inst.LabelHash != "" {
		return "hash:" + inst.LabelHash
	}
	if len(inst.GroupLabels) == 0 {
		return "labels:"
	}
	var b strings.Builder
	b.Grow(len("labels:") + len(inst.GroupLabels)*24)
	b.WriteString("labels:")
	writeCanonicalMap(&b, inst.GroupLabels)
	return b.String()
}

func writeCanonicalMap(b *strings.Builder, m map[string]interface{}) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	if len(keys) > 1 {
		sort.Strings(keys)
	}
	for _, k := range keys {
		writeLenPrefixed(b, k)
		writeCanonicalValue(b, m[k])
	}
}

func writeLenPrefixed(b *strings.Builder, s string) {
	var buf [20]byte
	b.Write(strconv.AppendInt(buf[:0], int64(len(s)), 10))
	b.WriteByte(':')
	b.WriteString(s)
}

func writeCanonicalValue(b *strings.Builder, v interface{}) {
	switch val := v.(type) {
	case string:
		b.WriteByte('s')
		writeLenPrefixed(b, val)
	case nil:
		b.WriteByte('n')
	case bool:
		if val {
			b.WriteByte('t')
		} else {
			b.WriteByte('f')
		}
	case float64:
		var buf [32]byte
		b.WriteByte('d')
		b.Write(strconv.AppendFloat(buf[:0], val, 'g', -1, 64))
		b.WriteByte(';')
	case int:
		var buf [20]byte
		b.WriteByte('i')
		b.Write(strconv.AppendInt(buf[:0], int64(val), 10))
		b.WriteByte(';')
	case int64:
		var buf [20]byte
		b.WriteByte('i')
		b.Write(strconv.AppendInt(buf[:0], val, 10))
		b.WriteByte(';')
	case map[string]interface{}:
		var buf [20]byte
		b.WriteByte('m')
		b.Write(strconv.AppendInt(buf[:0], int64(len(val)), 10))
		b.WriteByte(';')
		writeCanonicalMap(b, val)
	case []interface{}:
		var buf [20]byte
		b.WriteByte('a')
		b.Write(strconv.AppendInt(buf[:0], int64(len(val)), 10))
		b.WriteByte(';')
		for _, elem := range val {
			writeCanonicalValue(b, elem)
		}
	default:
		b.WriteByte('u')
		writeLenPrefixed(b, fmt.Sprint(val))
	}
}

type serviceMatcher struct {
	scope    []string
	byLower  map[string]int
	allASCII bool
}

func newServiceMatcher(scope []string) serviceMatcher {
	sm := serviceMatcher{scope: scope, allASCII: true}
	if len(scope) == 0 {
		return sm
	}
	byLower := make(map[string]int, len(scope))
	for i, s := range scope {
		lower, ascii := lowerASCII(s)
		if !ascii {
			sm.allASCII = false
			return sm
		}
		if _, exists := byLower[lower]; !exists {
			byLower[lower] = i
		}
	}
	sm.byLower = byLower
	return sm
}

func (sm serviceMatcher) match(candidate string) (int, bool) {
	if sm.allASCII {
		if lower, ascii := lowerASCII(candidate); ascii {
			idx, ok := sm.byLower[lower]
			return idx, ok
		}
	}
	for i, s := range sm.scope {
		if strings.EqualFold(candidate, s) {
			return i, true
		}
	}
	return 0, false
}

func lowerASCII(s string) (string, bool) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return "", false
		}
		if c >= 'A' && c <= 'Z' {
			b := make([]byte, len(s))
			copy(b, s[:i])
			b[i] = c + ('a' - 'A')
			for j := i + 1; j < len(s); j++ {
				cj := s[j]
				if cj >= 0x80 {
					return "", false
				}
				if cj >= 'A' && cj <= 'Z' {
					cj += 'a' - 'A'
				}
				b[j] = cj
			}
			return string(b), true
		}
	}
	return s, true
}

func stringValue(v interface{}) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// matchService reads only service keys: any other label (team, component,
// exported_job) or free text can name a service by coincidence. Rules that
// group by something else often name the service in an annotation instead;
// a service label, when present, overrides it.
func matchService(rule alerting.AlertRuleData, inst alerting.AlertInstance, scope []string) (string, bool) {
	sm := newServiceMatcher(scope)
	groupBest := len(sm.scope)
	if idx, ok := sm.match(rule.AlertGroupName); ok {
		groupBest = idx
	}
	return matchServiceWithMatcher(inst, sm, groupBest)
}

func matchServiceWithMatcher(inst alerting.AlertInstance, sm serviceMatcher, groupBest int) (string, bool) {
	if groupBest == 0 && len(sm.scope) > 0 {
		return sm.scope[0], true
	}
	best := lookupServiceKey(inst.GroupLabels, sm, groupBest)
	if best == -1 {
		best = lookupServiceKey(inst.Annotations, sm, groupBest)
		if best == -1 {
			best = groupBest
		}
	}
	if best < len(sm.scope) {
		return sm.scope[best], true
	}
	return "", false
}

func lookupServiceKey(m map[string]interface{}, sm serviceMatcher, best int) int {
	hasKey := false
	for _, key := range serviceKeys {
		v, ok := m[key]
		if !ok {
			continue
		}
		hasKey = true
		if idx, found := sm.match(stringValue(v)); found && idx < best {
			best = idx
		}
	}
	if hasKey {
		return best
	}
	return -1
}

func envLabel(inst alerting.AlertInstance) string {
	for _, key := range envLabels {
		if v, ok := inst.GroupLabels[key]; ok {
			return fmt.Sprint(v)
		}
	}
	return ""
}

// matchEnv rejects an instance whose env label names another environment,
// ignoring case as matchService does. One without any env label is kept but
// marked unlabelled, not claimed as a match.
func matchEnv(inst alerting.AlertInstance, env string) (string, bool) {
	if env == "" {
		return "", true
	}
	labelled := false
	for _, key := range envLabels {
		v, ok := inst.GroupLabels[key]
		if !ok {
			continue
		}
		if !strings.EqualFold(fmt.Sprint(v), env) {
			return "", false
		}
		labelled = true
	}
	if !labelled {
		return envMatchUnlabelled, true
	}
	return envMatchExact, true
}
