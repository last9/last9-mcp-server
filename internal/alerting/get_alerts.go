package alerting

import (
	"context"
	"errors"

	"fmt"

	"net/http"

	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type AlertsResponse = alerts.GetMonitorDetailsResponse
type AlertRuleData = alerts.AlertRuleData
type AlertClaim = alerts.AlertClaim
type AlertInstance = alerts.AlertInstance

// MaxAlertsMonitorWindowSeconds is the widest window one alerts-monitor call accepts.
const MaxAlertsMonitorWindowSeconds = 3600

type AlertsMonitorQuery = alerts.GetMonitorInput

func FetchAlertsMonitor(ctx context.Context, client *http.Client, cfg models.Config, q AlertsMonitorQuery) (AlertsResponse, error) {
	return alerts.GetMonitorDetails(ctx, last9api.NewClient(client, cfg), q)
}

// DefaultAlertsWindow is get_alerts' window when the caller sets none.
const DefaultAlertsWindow = 15 * time.Minute

const alertSnapshotClockSkew = 5 * time.Second

// Many MCP clients give up on a call after 60 seconds, so stop first and leave
// the agent an answer it can act on. A var so tests can shorten it.
var getAlertsTimeout = 45 * time.Second

type GetAlertsArgs struct {
	Limit           *int    `json:"limit,omitempty" jsonschema:"Positive cross-rule cap after filtering, default unlimited"`
	State           string  `json:"state,omitempty" jsonschema:"firing or normal. Omit for both, never null or all."`
	TimeISO         string  `json:"time_iso,omitempty" jsonschema:"RFC3339 snapshot time, at or before now; up to 5 seconds of clock skew allowed. Preferred over timestamp; omit both only for a current-time snapshot."`
	Timestamp       float64 `json:"timestamp,omitempty" jsonschema:"Unix seconds snapshot time, at or before now; up to 5 seconds of clock skew allowed. Deprecated alias; omit both only for a current-time snapshot."`
	Window          float64 `json:"window,omitempty" jsonschema:"Seconds to look back from the snapshot time (default: 900, range: 1-3600). For an interval, time_iso is its end and window its length."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes (1–60, default 15) without window"`
}

func GetAlertsInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[GetAlertsArgs](nil)
	if err != nil {
		panic(fmt.Sprintf("get_alerts input schema: %v", err))
	}
	schema.Properties["state"].Enum = []any{"firing", "normal"}
	schema.Properties["limit"].Type = "integer"
	schema.Properties["limit"].Types = nil
	schema.Properties["limit"].Minimum = jsonschema.Ptr(1.0)
	return schema
}

func NewGetAlertsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetAlertsArgs) (*mcp.CallToolResult, any, error) {
		if args.Limit != nil && *args.Limit < 1 {
			return nil, nil, fmt.Errorf("limit must be a positive integer")
		}
		if args.State != "" && args.State != "firing" && args.State != "normal" {
			return nil, nil, fmt.Errorf("state must be firing or normal; omit it to include both")
		}
		window := int64(DefaultAlertsWindow / time.Second)
		if args.Window != 0 {
			window = int64(args.Window)
		} else if args.LookbackMinutes != 0 {
			if args.LookbackMinutes < 1 || args.LookbackMinutes > 60 {
				return nil, nil, fmt.Errorf("lookback_minutes must be between 1 and 60")
			}
			window = int64(args.LookbackMinutes * 60)
		}

		if window < 1 || window > MaxAlertsMonitorWindowSeconds {
			return nil, nil, fmt.Errorf("window must be between 1 and %d seconds", MaxAlertsMonitorWindowSeconds)
		}

		// Resolve timestamp using shared time-range logic.
		timeParams := map[string]interface{}{}
		if args.TimeISO != "" {
			timeParams["end_time_iso"] = args.TimeISO
		} else if args.Timestamp != 0 {
			timeParams["end_time_iso"] = time.Unix(int64(args.Timestamp), 0).UTC().Format(time.RFC3339)
		} else if args.LookbackMinutes != 0 && args.Window == 0 {
			timeParams["lookback_minutes"] = args.LookbackMinutes
		}

		defaultLookbackMinutes := int(window / 60)
		if defaultLookbackMinutes < 1 {
			defaultLookbackMinutes = 1
		}

		now := utils.Now()
		_, endTime, err := utils.GetTimeRangeAt(timeParams, defaultLookbackMinutes, now)
		if err != nil {
			if args.TimeISO != "" {
				return nil, nil, fmt.Errorf("invalid time_iso format: %w", err)
			}
			return nil, nil, err
		}
		timestamp := endTime.Unix()
		if timestamp > now.Add(alertSnapshotClockSkew).Unix() {
			return nil, nil, fmt.Errorf("alert snapshot time is in the future. Omit time_iso and timestamp for a snapshot as of now, or supply a past time for a historical snapshot.")
		}

		fetchCtx, cancel := context.WithTimeout(ctx, getAlertsTimeout)
		defer cancel()
		alertsResp, err := FetchAlertsMonitor(fetchCtx, client, cfg, AlertsMonitorQuery{Timestamp: timestamp, Window: window, State: args.State})
		if err != nil {
			if ctx.Err() == nil && errors.Is(fetchCtx.Err(), context.DeadlineExceeded) {
				return getAlertsTimeoutResult(), nil, nil
			}
			if message, ok := utils.ExpectedEmptyStateMessage(err); ok {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: message}}}, AlertsResponse{AlertRules: []AlertRuleData{}}, nil
			}
			return nil, nil, err
		}

		// Format the response
		timeStr := time.Unix(alertsResp.Timestamp, 0).UTC().Format("2006-01-02 15:04:05 UTC")
		formattedResponse := fmt.Sprintf("Alerts for timestamp %s (window: %d seconds):\n", timeStr, alertsResp.Window)
		if local := utils.ProjectedTime(req, time.Unix(alertsResp.Timestamp, 0)); local != "" {
			metadata := utils.TimeProjectionMetadata(req, time.Unix(alertsResp.Timestamp, 0))
			formattedResponse += fmt.Sprintf("Local timestamp: %s (zone: %s, offset: %s)\n", local, metadata["zone"], metadata["utc_offset"])
		}

		totalAlertInstances := 0
		for _, rule := range alertsResp.AlertRules {
			totalAlertInstances += len(rule.Alerts)
		}

		rules := alertsResp.AlertRules
		if args.Limit == nil {
			formattedResponse += fmt.Sprintf("Found %d alert rule(s) with %d alert instance(s):\n\n", len(rules), totalAlertInstances)
		} else {
			rules = firstAlertInstances(rules, *args.Limit)
			formattedResponse += fmt.Sprintf("Showing %d of %d alert instance(s) across %d of %d alert rule(s):\n\n", min(*args.Limit, totalAlertInstances), totalAlertInstances, len(rules), len(alertsResp.AlertRules))
		}

		if len(rules) == 0 {
			if args.State != "" {
				formattedResponse += fmt.Sprintf("No %s alert instances found in the specified time window.\n", args.State)
			} else {
				formattedResponse += "No alerts found in the specified time window.\n"
			}
		} else {
			for i, rule := range rules {
				formattedResponse += fmt.Sprintf("Alert Rule %d:\n", i+1)
				formattedResponse += fmt.Sprintf("  Rule ID: %s\n", rule.RuleID)
				formattedResponse += fmt.Sprintf("  Rule Name: %s\n", rule.RuleName)
				formattedResponse += fmt.Sprintf("  Alert Group: %s\n", rule.AlertGroupName)
				formattedResponse += fmt.Sprintf("  Alert Group ID: %s\n", rule.AlertGroupID)
				formattedResponse += fmt.Sprintf("  State: %s\n", rule.State)
				formattedResponse += fmt.Sprintf("  Severity: %s\n", rule.Severity)
				formattedResponse += fmt.Sprintf("  Rule Type: %s\n", rule.RuleType)

				if rule.LastFiredAt > 0 {
					lastFired := time.Unix(rule.LastFiredAt, 0).UTC().Format("2006-01-02 15:04:05 UTC")
					formattedResponse += fmt.Sprintf("  Last Fired At: %s\n", lastFired)
					if local := utils.ProjectedTime(req, time.Unix(rule.LastFiredAt, 0)); local != "" {
						formattedResponse += fmt.Sprintf("  Last Fired At Local: %s\n", local)
					}
				}

				if rule.Since > 0 {
					since := time.Unix(rule.Since, 0).UTC().Format("2006-01-02 15:04:05 UTC")
					formattedResponse += fmt.Sprintf("  Since: %s\n", since)
					if local := utils.ProjectedTime(req, time.Unix(rule.Since, 0)); local != "" {
						formattedResponse += fmt.Sprintf("  Since Local: %s\n", local)
					}
				}

				if rule.Claim != nil {
					formattedResponse += formatAlertClaim(req, rule.Claim)
				}

				if len(rule.RuleProperties) > 0 {
					formattedResponse += "  Rule Properties:\n"
					for k, v := range rule.RuleProperties {
						formattedResponse += fmt.Sprintf("    %s: %v\n", k, v)
					}
				}

				if len(rule.Alerts) > 0 {
					formattedResponse += fmt.Sprintf("  Alert Instances (%d):\n", len(rule.Alerts))
					for j, alert := range rule.Alerts {
						formattedResponse += fmt.Sprintf("    Instance %d:\n", j+1)
						formattedResponse += fmt.Sprintf("      State: %s\n", alert.State)
						if alert.LabelHash != "" {
							formattedResponse += fmt.Sprintf("      Label Hash: %s\n", alert.LabelHash)
						}
						formattedResponse += fmt.Sprintf("      Current Value: %.4f\n", alert.CurrentValue)
						formattedResponse += fmt.Sprintf("      Metric Degradation: %.4f\n", alert.MetricDegradation)

						if len(alert.GroupLabels) > 0 {
							formattedResponse += "      Group Labels:\n"
							for k, v := range alert.GroupLabels {
								formattedResponse += fmt.Sprintf("        %s: %v\n", k, v)
							}
						}

						if len(alert.Annotations) > 0 {
							formattedResponse += "      Annotations:\n"
							for k, v := range alert.Annotations {
								formattedResponse += fmt.Sprintf("        %s: %v\n", k, v)
							}
						}
					}
				}

				formattedResponse += "\n"
			}
		}

		// Build deep link URL
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		fromMs := (timestamp - window) * 1000
		toMs := timestamp * 1000
		singleRuleID := ""
		singleSeverity := ""
		if len(rules) == 1 {
			singleRuleID = rules[0].RuleID
			singleSeverity = rules[0].Severity
		}
		dashboardURL := dlBuilder.BuildAlertingLink(fromMs, toMs, singleSeverity, singleRuleID)
		meta := deeplink.ToMeta(dashboardURL)
		if len(rules) > 0 {
			ruleLinks := buildGetAlertsRuleLinks(dlBuilder, alertTimeWindow{fromMs: fromMs, toMs: toMs}, rules)
			if len(ruleLinks) > 0 && meta != nil {
				meta["links"] = ruleLinks
			}
		}
		alertsResp.AlertRules = rules

		return &mcp.CallToolResult{
			Meta: meta,
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: formattedResponse,
				},
			},
		}, alertsResp, nil
	}
}

func getAlertsTimeoutResult() *mcp.CallToolResult {
	result := utils.ToolErrorResult(fmt.Sprintf("get_alerts stopped after %s because the alerts API had not answered. Which alerts are firing is unknown; do not report that none are. Retry at most once. If it times out again, tell the user the alerts API is not responding.", getAlertsTimeout))
	result.Meta = mcp.Meta{
		utils.ErrorTypeMetaKey:     utils.SystemErrorType,
		utils.GuidanceCauseMetaKey: utils.GuidanceCauseTimeout,
	}
	return result
}

func firstAlertInstances(rules []AlertRuleData, limit int) []AlertRuleData {
	var shown []AlertRuleData
	for _, rule := range rules {
		count := min(limit, len(rule.Alerts))
		if count == 0 {
			continue
		}
		rule.Alerts = rule.Alerts[:count]
		shown = append(shown, rule)
		limit -= count
		if limit == 0 {
			break
		}
	}
	return shown
}

func formatAlertClaim(req *mcp.CallToolRequest, c *AlertClaim) string {
	const layout = "2006-01-02 15:04:05 UTC"
	out := "  Claim:\n"
	out += fmt.Sprintf("    Owner User ID: %s\n", c.OwnerUserID)
	if c.OwnerName != "" {
		out += fmt.Sprintf("    Owner Name: %s\n", c.OwnerName)
	}
	if c.OwnerEmail != "" {
		out += fmt.Sprintf("    Owner Email: %s\n", c.OwnerEmail)
	}
	out += fmt.Sprintf("    Claimed By User ID: %s\n", c.ClaimedByUserID)
	if c.ClaimedAt > 0 {
		out += fmt.Sprintf("    Claimed At: %s\n", time.Unix(c.ClaimedAt, 0).UTC().Format(layout))
		if local := utils.ProjectedTime(req, time.Unix(c.ClaimedAt, 0)); local != "" {
			out += fmt.Sprintf("    Claimed At Local: %s\n", local)
		}
	}
	if c.MutedUntil > 0 {
		out += fmt.Sprintf("    Muted Until: %s\n", time.Unix(c.MutedUntil, 0).UTC().Format(layout))
		if local := utils.ProjectedTime(req, time.Unix(c.MutedUntil, 0)); local != "" {
			out += fmt.Sprintf("    Muted Until Local: %s\n", local)
		}
	}
	return out
}

type alertTimeWindow struct {
	fromMs int64
	toMs   int64
}

func buildGetAlertsRuleLinks(dlBuilder *deeplink.Builder, win alertTimeWindow, rules []AlertRuleData) []map[string]string {
	const maxLinks = 10
	seen := make(map[string]struct{}, len(rules))
	links := make([]map[string]string, 0, min(len(rules), maxLinks))
	for _, rule := range rules {
		if rule.RuleID == "" {
			continue
		}
		if _, ok := seen[rule.RuleID]; ok {
			continue
		}
		seen[rule.RuleID] = struct{}{}
		u := dlBuilder.BuildAlertingLink(win.fromMs, win.toMs, rule.Severity, rule.RuleID)
		if u == "" {
			continue
		}
		label := rule.RuleName
		if label == "" {
			label = rule.RuleID
		}
		links = append(links, map[string]string{
			"label": label,
			"url":   u,
		})
		if len(links) >= maxLinks {
			break
		}
	}
	return links
}
