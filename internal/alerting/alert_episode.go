package alerting

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// alertEpisode names one alert as get_alerts lists it.
type alertEpisode struct {
	AlertGroupID, RuleID, RuleType, Severity, LabelHash string
}

// ackLookbackSeconds is the widest window the alert monitor serves (get_alerts' maximum).
const ackLookbackSeconds = 3600

// requireRecentAlert returns a tool error unless get_alerts' source lists this exact alert
// in the last hour. The claim API records a claim for any id triple, and episodes may come
// from scheduled searches as well as alert rules, so the monitor is the one place to check.
func requireRecentAlert(ctx context.Context, api *last9api.Client, episode alertEpisode) (*mcp.CallToolResult, error) {
	return checkRecentAlert(ctx, api, episode, false)
}

func requireFiringAlert(ctx context.Context, api *last9api.Client, episode alertEpisode) (*mcp.CallToolResult, error) {
	return checkRecentAlert(ctx, api, episode, true)
}

func checkRecentAlert(ctx context.Context, api *last9api.Client, episode alertEpisode, firingOnly bool) (*mcp.CallToolResult, error) {
	var monitor AlertsResponse
	query := url.Values{}
	query.Set("timestamp", strconv.FormatInt(utils.Now().Unix(), 10))
	query.Set("window", strconv.Itoa(ackLookbackSeconds))
	err := api.Do(ctx, "list recent alerts", last9api.Request{Method: http.MethodGet, Path: constants.EndpointAlertsMonitor}, &monitor, last9api.WithQuery(query))
	if err != nil {
		return nil, withUpstreamBody(err)
	}
	foundNonFiring := false
	nonFiringState := ""
	for _, rule := range monitor.AlertRules {
		if strings.EqualFold(rule.AlertGroupID, strings.TrimSpace(episode.AlertGroupID)) &&
			strings.EqualFold(rule.RuleID, strings.TrimSpace(episode.RuleID)) &&
			strings.EqualFold(rule.RuleType, strings.TrimSpace(episode.RuleType)) {
			if episode.Severity != "" && !strings.EqualFold(rule.Severity, strings.TrimSpace(episode.Severity)) {
				continue
			}
			if episode.LabelHash != "" {
				for _, instance := range rule.Alerts {
					if instance.LabelHash != strings.TrimSpace(episode.LabelHash) {
						continue
					}
					if firingOnly && !isFiringAlertState(instance.State) {
						foundNonFiring = true
						nonFiringState = instance.State
						break
					}
					return nil, nil
				}
				continue
			}
			if firingOnly && !isFiringAlertState(rule.State) {
				foundNonFiring = true
				nonFiringState = rule.State
				continue
			}
			return nil, nil
		}
	}
	if foundNonFiring {
		status := "is not firing"
		if strings.EqualFold(nonFiringState, "normal") || strings.EqualFold(nonFiringState, "resolved") {
			status = "has already resolved"
		}
		return utils.ToolErrorResult("this alert " + status + " (state: " + nonFiringState + ") and cannot be acknowledged or reassigned; nothing was changed"), nil
	}
	return utils.ToolErrorResult("no alert with this alert_group_id, rule_id and rule_type fired in the last hour; nothing was changed. Copy all three from the alert in get_alerts"), nil
}

func isFiringAlertState(state string) bool {
	return strings.EqualFold(strings.TrimSpace(state), "firing")
}
