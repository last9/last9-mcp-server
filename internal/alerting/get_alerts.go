package alerting

import (
	"context"
	"errors"

	"fmt"
	"net/http"
	"strings"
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
	Limit           *int    `json:"limit,omitempty" jsonschema:"Positive maximum number of alert instances to show across all rules after state filtering. Omit for all matches."`
	State           string  `json:"state,omitempty" jsonschema:"Filter alert instances by firing or normal. For both states omit the state key entirely. Never send null or all."`
	TimeISO         string  `json:"time_iso,omitempty" jsonschema:"RFC3339 snapshot time, at or before now; up to 5 seconds of clock skew allowed. Preferred over timestamp; omit both only for a current-time snapshot."`
	Timestamp       float64 `json:"timestamp,omitempty" jsonschema:"Unix seconds snapshot time, at or before now; up to 5 seconds of clock skew allowed. Deprecated alias; omit both only for a current-time snapshot."`
	Window          float64 `json:"window,omitempty" jsonschema:"Seconds to look back from the snapshot time (default: 900, range: 1-3600). For an interval, time_iso is its end and window its length."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Time window in minutes (default: 15, range: 1-60). Used only when window is omitted."`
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

func GetAlertsOutputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[AlertsResponse](nil)
	if err != nil {
		panic(fmt.Sprintf("get_alerts output schema: %v", err))
	}
	rule := schema.Properties["alert_rules"].Items
	// Claim payloads evolve independently; keep them opaque so each tools/list
	// does not inline the same backend metadata at every claim location.
	claimObject := func() *jsonschema.Schema {
		return &jsonschema.Schema{Types: []string{"object", "null"}}
	}
	rule.Properties["claim"] = claimObject()
	rule.Properties["alerts"].Items.Properties["claim"] = claimObject()
	rule.Properties["claim_summary"] = claimObject()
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

		formattedResponse, rules := formatGetAlertsResponse(req, alertsResp, args)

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

func formatGetAlertsResponse(req *mcp.CallToolRequest, alertsResp AlertsResponse, args GetAlertsArgs) (string, []AlertRuleData) {
	var sb strings.Builder
	timeStr := time.Unix(alertsResp.Timestamp, 0).UTC().Format("2006-01-02 15:04:05 UTC")
	fmt.Fprintf(&sb, "Alerts for timestamp %s (window: %d seconds):\n", timeStr, alertsResp.Window)
	if local := utils.ProjectedTime(req, time.Unix(alertsResp.Timestamp, 0)); local != "" {
		metadata := utils.TimeProjectionMetadata(req, time.Unix(alertsResp.Timestamp, 0))
		fmt.Fprintf(&sb, "Local timestamp: %s (zone: %s, offset: %s)\n", local, metadata["zone"], metadata["utc_offset"])
	}

	totalAlertInstances := 0
	for _, rule := range alertsResp.AlertRules {
		totalAlertInstances += len(rule.Alerts)
	}

	rules := alertsResp.AlertRules
	if args.Limit == nil {
		fmt.Fprintf(&sb, "Found %d alert rule(s) with %d alert instance(s):\n\n", len(rules), totalAlertInstances)
	} else {
		rules = firstAlertInstances(rules, *args.Limit)
		fmt.Fprintf(&sb, "Showing %d of %d alert instance(s) across %d of %d alert rule(s):\n\n", min(*args.Limit, totalAlertInstances), totalAlertInstances, len(rules), len(alertsResp.AlertRules))
	}

	if len(rules) == 0 {
		if args.State != "" {
			fmt.Fprintf(&sb, "No %s alert instances found in the specified time window.\n", args.State)
		} else {
			sb.WriteString("No alerts found in the specified time window.\n")
		}
		return sb.String(), rules
	}

	for i, rule := range rules {
		fmt.Fprintf(&sb, "Alert Rule %d:\n", i+1)
		fmt.Fprintf(&sb, "  Rule ID: %s\n", rule.RuleID)
		fmt.Fprintf(&sb, "  Rule Name: %s\n", rule.RuleName)
		fmt.Fprintf(&sb, "  Alert Group: %s\n", rule.AlertGroupName)
		fmt.Fprintf(&sb, "  Alert Group ID: %s\n", rule.AlertGroupID)
		fmt.Fprintf(&sb, "  State: %s\n", rule.State)
		fmt.Fprintf(&sb, "  Severity: %s\n", rule.Severity)
		fmt.Fprintf(&sb, "  Rule Type: %s\n", rule.RuleType)

		if rule.LastFiredAt > 0 {
			lastFired := time.Unix(rule.LastFiredAt, 0).UTC().Format("2006-01-02 15:04:05 UTC")
			fmt.Fprintf(&sb, "  Last Fired At: %s\n", lastFired)
			if local := utils.ProjectedTime(req, time.Unix(rule.LastFiredAt, 0)); local != "" {
				fmt.Fprintf(&sb, "  Last Fired At Local: %s\n", local)
			}
		}

		if rule.Since > 0 {
			since := time.Unix(rule.Since, 0).UTC().Format("2006-01-02 15:04:05 UTC")
			fmt.Fprintf(&sb, "  Since: %s\n", since)
			if local := utils.ProjectedTime(req, time.Unix(rule.Since, 0)); local != "" {
				fmt.Fprintf(&sb, "  Since Local: %s\n", local)
			}
		}

		if rule.ClaimSummary != nil {
			cs := rule.ClaimSummary
			fmt.Fprintf(&sb, "  Acknowledgement: %d/%d firing acknowledged, %d unacknowledged", cs.AcknowledgedCount, cs.FiringCount, cs.UnacknowledgedCount)
			if cs.NewSinceLastAckCount > 0 {
				fmt.Fprintf(&sb, " (%d new since last ack)", cs.NewSinceLastAckCount)
			}
			sb.WriteByte('\n')
		}

		if rule.Claim != nil {
			writeAlertClaim(&sb, req, rule.Claim)
		}

		if len(rule.RuleProperties) > 0 {
			sb.WriteString("  Rule Properties:\n")
			for k, v := range rule.RuleProperties {
				fmt.Fprintf(&sb, "    %s: %v\n", k, v)
			}
		}

		if len(rule.Alerts) > 0 {
			fmt.Fprintf(&sb, "  Alert Instances (%d):\n", len(rule.Alerts))
			for j, alert := range rule.Alerts {
				fmt.Fprintf(&sb, "    Instance %d:\n", j+1)
				fmt.Fprintf(&sb, "      State: %s\n", alert.State)
				if alert.LabelHash != "" {
					fmt.Fprintf(&sb, "      Label Hash: %s\n", alert.LabelHash)
				}
				fmt.Fprintf(&sb, "      Current Value: %.4f\n", alert.CurrentValue)
				fmt.Fprintf(&sb, "      Metric Degradation: %.4f\n", alert.MetricDegradation)

				if alert.Claim != nil {
					writeInstanceClaim(&sb, req, alert.Claim)
				}

				if len(alert.GroupLabels) > 0 {
					sb.WriteString("      Group Labels:\n")
					for k, v := range alert.GroupLabels {
						fmt.Fprintf(&sb, "        %s: %v\n", k, v)
					}
				}

				if len(alert.Annotations) > 0 {
					sb.WriteString("      Annotations:\n")
					for k, v := range alert.Annotations {
						fmt.Fprintf(&sb, "        %s: %v\n", k, v)
					}
				}
			}
		}

		sb.WriteByte('\n')
	}

	return sb.String(), rules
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

func writeAlertClaim(sb *strings.Builder, req *mcp.CallToolRequest, c *AlertClaim) {
	const layout = "2006-01-02 15:04:05 UTC"
	sb.WriteString("  Claim:\n")
	fmt.Fprintf(sb, "    Owner User ID: %s\n", c.OwnerUserID)
	if c.OwnerName != "" {
		fmt.Fprintf(sb, "    Owner Name: %s\n", c.OwnerName)
	}
	if c.OwnerEmail != "" {
		fmt.Fprintf(sb, "    Owner Email: %s\n", c.OwnerEmail)
	}
	fmt.Fprintf(sb, "    Claimed By User ID: %s\n", c.ClaimedByUserID)
	if c.ClaimedAt > 0 {
		fmt.Fprintf(sb, "    Claimed At: %s\n", time.Unix(c.ClaimedAt, 0).UTC().Format(layout))
		if local := utils.ProjectedTime(req, time.Unix(c.ClaimedAt, 0)); local != "" {
			fmt.Fprintf(sb, "    Claimed At Local: %s\n", local)
		}
	}
	if c.MutedUntil > 0 {
		fmt.Fprintf(sb, "    Muted Until: %s\n", time.Unix(c.MutedUntil, 0).UTC().Format(layout))
		if local := utils.ProjectedTime(req, time.Unix(c.MutedUntil, 0)); local != "" {
			fmt.Fprintf(sb, "    Muted Until Local: %s\n", local)
		}
	}
	if c.ExpiresAt > 0 {
		fmt.Fprintf(sb, "    Expires At: %s\n", time.Unix(c.ExpiresAt, 0).UTC().Format(layout))
	}
	if c.Note != "" {
		fmt.Fprintf(sb, "    Note: %s\n", c.Note)
	}
}

func writeInstanceClaim(sb *strings.Builder, req *mcp.CallToolRequest, c *AlertClaim) {
	const layout = "2006-01-02 15:04:05 UTC"
	owner := c.OwnerName
	if owner == "" {
		owner = c.OwnerEmail
	}
	if owner == "" {
		owner = c.OwnerUserID
	}
	fmt.Fprintf(sb, "      Claim: %s", owner)
	var details []string
	if c.ClaimedAt > 0 {
		claimedAt := time.Unix(c.ClaimedAt, 0)
		details = append(details, "claimed "+claimedAt.UTC().Format(layout))
		if local := utils.ProjectedTime(req, claimedAt); local != "" {
			details = append(details, "claimed local "+local)
		}
	}
	if c.ExpiresAt > 0 {
		details = append(details, "expires "+time.Unix(c.ExpiresAt, 0).UTC().Format(layout))
	}
	if c.MutedUntil > 0 {
		mutedUntil := time.Unix(c.MutedUntil, 0)
		details = append(details, "muted until "+mutedUntil.UTC().Format(layout))
		if local := utils.ProjectedTime(req, mutedUntil); local != "" {
			details = append(details, "muted until local "+local)
		}
	}
	if len(details) > 0 {
		fmt.Fprintf(sb, " (%s)", strings.Join(details, ", "))
	}
	if c.Note != "" {
		fmt.Fprintf(sb, " — %s", c.Note)
	}
	sb.WriteByte('\n')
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
