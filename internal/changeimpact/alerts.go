package changeimpact

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/models"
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

// maxAlertMonitorSliceConcurrency bounds concurrent alert monitor slice fetches.
const maxAlertMonitorSliceConcurrency = 6

// fetchStartedAlerts returns alerts for scope that started firing inside
// its window, earliest first, one per alert instance. Slices run latest
// first in dedup order, so an instance several slices list keeps its newest state.
func fetchStartedAlerts(ctx context.Context, client *http.Client, cfg models.Config, scope alertScope) ([]StartedAlert, error) {
	slices := alertMonitorSlices(scope.window)
	if len(slices) == 0 {
		return nil, nil
	}
	results := make([]alerting.AlertsResponse, len(slices))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxAlertMonitorSliceConcurrency)
	for i, q := range slices {
		g.Go(func() error {
			resp, err := alerting.FetchAlertsMonitor(gctx, client, cfg, q)
			if err != nil {
				return err
			}
			results[i] = resp
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	seen := map[string]bool{}
	var started []StartedAlert
	for _, resp := range results {
		for _, rule := range resp.AlertRules {
			for _, a := range startedInScope(rule, scope) {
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
	window := scope.window
	var out []StartedAlert
	for _, inst := range rule.Alerts {
		since := inst.Since
		if since == 0 {
			since = rule.Since
		}
		if since < window.Start.Unix() || since > window.End.Unix() {
			continue
		}
		service, ok := matchService(rule, inst, scope.services)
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
	// json.Marshal sorts map keys, so equal label sets give equal keys.
	labels, _ := json.Marshal(inst.GroupLabels)
	return "labels:" + string(labels)
}

// matchService reads only service keys: any other label (team, component,
// exported_job) or free text can name a service by coincidence. Rules that
// group by something else often name the service in an annotation instead;
// a service label, when present, overrides it.
func matchService(rule alerting.AlertRuleData, inst alerting.AlertInstance, scope []string) (string, bool) {
	named := inst.GroupLabels
	if !hasServiceKey(named) {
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

func hasServiceKey(m map[string]interface{}) bool {
	for _, key := range serviceKeys {
		if _, ok := m[key]; ok {
			return true
		}
	}
	return false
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
