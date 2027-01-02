package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

// Matches the API's own cap, so an oversized window fails here with the reason.
const maxOpsSummaryWindow = 31 * 24 * time.Hour

const (
	opsRulesLimit     = 20
	flappingMinPerDay = 1.0
)

const (
	metricAvailable   = "available"
	metricPartial     = "partial"
	metricUnavailable = "unavailable"
)

type GetAlertOperationsSummaryArgs struct {
	StartTimeISO string   `json:"start_time_iso" jsonschema:"(Required) Start of the window, RFC3339 (e.g. 2026-10-16T00:00:00Z)"`
	EndTimeISO   string   `json:"end_time_iso" jsonschema:"(Required) End of the window, RFC3339; at most 31 days after start_time_iso"`
	Timezone     string   `json:"timezone,omitempty" jsonschema:"IANA timezone the API uses for day boundaries, e.g. Asia/Kolkata (default: UTC)"`
	Severities   []string `json:"severities,omitempty" jsonschema:"Only alerts with these severities, e.g. P1 (default: all)"`
	Services     []string `json:"services,omitempty" jsonschema:"Only alerts for these services (default: all)"`
	IncludeRules bool     `json:"include_rules,omitempty" jsonschema:"Also return per-rule hygiene: top 20 rules by fire_count, plus flapping and unrouted rules (default: false)"`
}

type opsSummaryWindow struct {
	StartTimeISO string `json:"start_time_iso"`
	EndTimeISO   string `json:"end_time_iso"`
	Timezone     string `json:"timezone"`
}

type opsDelivered struct {
	Total alerts.HealthMetric `json:"total"`
	Slack alerts.HealthMetric `json:"slack"`
	Email alerts.HealthMetric `json:"email"`
}

type opsRules struct {
	Coverage       json.RawMessage      `json:"coverage"`
	Truncated      bool                 `json:"truncated"`
	TotalRules     int                  `json:"total_rules"`
	TopByFireCount []alerts.HygieneRule `json:"top_by_fire_count"`
	Flapping       []alerts.HygieneRule `json:"flapping"`
	FlappingTotal  int                  `json:"flapping_total"`
	Unrouted       []alerts.HygieneRule `json:"unrouted"`
	UnroutedTotal  int                  `json:"unrouted_total"`
}

type opsError struct {
	Field string `json:"field"`
	Error string `json:"error"`
}

type alertOperationsSummaryResult struct {
	Window               opsSummaryWindow    `json:"window"`
	SchemaVersion        *int                `json:"schema_version"`
	AlertsRaised         alerts.HealthMetric `json:"alerts_raised"`
	Acknowledged         alerts.HealthMetric `json:"acknowledged"`
	Unacknowledged       alerts.HealthMetric `json:"unacknowledged"`
	CurrentBacklog       alerts.HealthMetric `json:"current_backlog"`
	Delivered            opsDelivered        `json:"delivered"`
	NotificationOutcomes json.RawMessage     `json:"notification_outcomes"`
	TopRules             json.RawMessage     `json:"top_rules"`
	NeedsAttention       json.RawMessage     `json:"needs_attention"`
	Coverage             json.RawMessage     `json:"coverage"`
	Rules                *opsRules           `json:"rules"`
	Errors               []opsError          `json:"errors,omitempty"`
}

func NewGetAlertOperationsSummaryHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertOperationsSummaryArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetAlertOperationsSummaryArgs) (*mcp.CallToolResult, any, error) {
		in, window, msg := parseOpsSummaryArgs(args)
		if msg != "" {
			return utils.ToolErrorResult(msg), nil, nil
		}

		api := last9api.NewClient(client, cfg)
		var (
			summary    alerts.GetHealthSummaryResponse
			summaryErr error
			hygiene    alerts.GetHygieneResponse
			hygieneErr error
		)
		if args.IncludeRules {
			g, gctx := errgroup.WithContext(ctx)
			g.Go(func() error {
				summary, summaryErr = alerts.GetHealthSummary(gctx, api, in)
				return summaryErr
			})
			g.Go(func() error {
				hygiene, hygieneErr = alerts.GetHygiene(gctx, api, alerts.GetHygieneInput{
					From: in.From, To: in.To, Timezone: in.Timezone, Services: in.Services, Severities: in.Severities,
				})
				// Hygiene is optional: failing it must not cancel the summary request.
				return nil
			})
			_ = g.Wait()
		} else {
			summary, summaryErr = alerts.GetHealthSummary(ctx, api, in)
		}
		if summaryErr != nil {
			return opsSummaryErrorResult(summaryErr)
		}
		result := shapeOpsSummary(window, summary)

		if args.IncludeRules {
			if hygieneErr != nil {
				result.Errors = append(result.Errors, opsError{Field: "rules", Error: hygieneErr.Error()})
			} else {
				result.Rules = shapeOpsRules(hygiene)
			}
		}

		body, err := json.Marshal(result)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode alert operations summary: %w", err)
		}
		alertingURL := deeplink.NewBuilderForConfig(cfg).BuildAlertingLink(in.From.UnixMilli(), in.To.UnixMilli(), "", "")
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(alertingURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		}, nil, nil
	}
}

func parseOpsSummaryArgs(args GetAlertOperationsSummaryArgs) (alerts.GetHealthSummaryInput, opsSummaryWindow, string) {
	var in alerts.GetHealthSummaryInput
	start, msg := parseOpsTime("start_time_iso", args.StartTimeISO)
	if msg != "" {
		return in, opsSummaryWindow{}, msg
	}
	end, msg := parseOpsTime("end_time_iso", args.EndTimeISO)
	if msg != "" {
		return in, opsSummaryWindow{}, msg
	}
	if !start.Before(end) {
		return in, opsSummaryWindow{}, "end_time_iso must be after start_time_iso"
	}
	if end.Sub(start) > maxOpsSummaryWindow {
		return in, opsSummaryWindow{}, fmt.Sprintf("the window is %s; it can span at most 31 days, so split it into smaller windows", end.Sub(start))
	}
	tz := strings.TrimSpace(args.Timezone)
	if tz == "" {
		tz = "UTC"
	}
	// LoadLocation accepts "Local", which would mean this server's zone, not the user's.
	if _, err := time.LoadLocation(tz); err != nil || tz == "Local" {
		return in, opsSummaryWindow{}, fmt.Sprintf("timezone %q is not an IANA timezone name such as UTC or Asia/Kolkata", args.Timezone)
	}
	in = alerts.GetHealthSummaryInput{
		From: start.UTC(), To: end.UTC(), Timezone: tz,
		Services: nonEmptyTrimmed(args.Services), Severities: nonEmptyTrimmed(args.Severities),
	}
	if args.IncludeRules {
		for _, filter := range []struct {
			name   string
			values []string
		}{{"services", in.Services}, {"severities", in.Severities}} {
			for _, value := range filter.values {
				if strings.Contains(value, ",") {
					return in, opsSummaryWindow{}, fmt.Sprintf("%s entries cannot contain commas when include_rules is true; use separate array entries for multiple values, or set include_rules to false for a literal comma", filter.name)
				}
			}
		}
	}
	window := opsSummaryWindow{
		StartTimeISO: start.UTC().Format(time.RFC3339Nano),
		EndTimeISO:   end.UTC().Format(time.RFC3339Nano),
		Timezone:     tz,
	}
	return in, window, ""
}

func parseOpsTime(name, value string) (time.Time, string) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, name + " is required (RFC3339, e.g. 2026-10-16T00:00:00Z)"
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Sprintf("%s %q is not RFC3339, e.g. 2026-10-16T00:00:00Z", name, value)
	}
	return t, ""
}

func nonEmptyTrimmed(values []string) []string {
	var out []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func opsSummaryErrorResult(err error) (*mcp.CallToolResult, any, error) {
	if _, ok := utils.ExpectedEmptyStateMessage(err); ok {
		return nil, nil, err
	}
	var apiErr *utils.UpstreamHTTPError
	if !errors.As(err, &apiErr) {
		return nil, nil, err
	}
	if apiErr.StatusCode == http.StatusNotFound {
		return utils.ToolErrorResult("the alert health summary is not available in this environment (HTTP 404); tell the user alert raise and acknowledgement history is unavailable here, and do not retry"), nil, nil
	}
	return utils.ErrorResult(err), nil, nil
}

func shapeOpsSummary(window opsSummaryWindow, s alerts.GetHealthSummaryResponse) alertOperationsSummaryResult {
	var d alerts.HealthDelivered
	if s.Delivered != nil {
		d = *s.Delivered
	}
	return alertOperationsSummaryResult{
		Window:         window,
		SchemaVersion:  s.SchemaVersion,
		AlertsRaised:   normalizeHealthMetric(s.AlertsRaised),
		Acknowledged:   normalizeHealthMetric(s.Acknowledged),
		Unacknowledged: normalizeHealthMetric(s.Unacknowledged),
		CurrentBacklog: normalizeHealthMetric(s.CurrentBacklog),
		Delivered: opsDelivered{
			Total: normalizeHealthMetric(d.Total),
			Slack: normalizeHealthMetric(d.Slack),
			Email: normalizeHealthMetric(d.Email),
		},
		NotificationOutcomes: s.NotificationOutcomes,
		TopRules:             s.TopRules,
		NeedsAttention:       s.NeedsAttention,
		Coverage:             s.Coverage,
	}
}

// A count is served only under a status we know how to read; anything else is withheld
// so it can never be presented as a plain number.
func normalizeHealthMetric(m *alerts.HealthMetric) alerts.HealthMetric {
	if m == nil {
		return alerts.HealthMetric{Status: metricUnavailable, Reason: "not returned by the API"}
	}
	switch m.Status {
	case metricAvailable, metricPartial, metricUnavailable:
		return *m
	}
	return alerts.HealthMetric{Status: metricUnavailable, Reason: fmt.Sprintf("unrecognized status %q", m.Status)}
}

// A derived value follows the same rule as a count: no value without a status we can read.
func normalizeHygieneValue(v *alerts.HygieneValue) *alerts.HygieneValue {
	if v == nil {
		return &alerts.HygieneValue{Status: metricUnavailable, Reason: "not returned by the API"}
	}
	switch v.Status {
	case metricAvailable, metricPartial, metricUnavailable:
		return v
	}
	return &alerts.HygieneValue{Status: metricUnavailable, Reason: fmt.Sprintf("unrecognized status %q", v.Status)}
}

func normalizeHygieneRule(r alerts.HygieneRule) alerts.HygieneRule {
	for _, m := range []**alerts.HealthMetric{&r.FireCount, &r.FlapCount, &r.TimeFiringSeconds, &r.NotificationAttempts} {
		n := normalizeHealthMetric(*m)
		*m = &n
	}
	for _, v := range []**alerts.HygieneValue{&r.FlapsPerDay, &r.AckRate, &r.MedianTimeToAckSeconds} {
		*v = normalizeHygieneValue(*v)
	}
	return r
}

func shapeOpsRules(hygiene alerts.GetHygieneResponse) *opsRules {
	byFires := make([]alerts.HygieneRule, len(hygiene.Rules))
	for i, r := range hygiene.Rules {
		byFires[i] = normalizeHygieneRule(r)
	}
	sort.SliceStable(byFires, func(i, j int) bool { return fireCount(byFires[i]) > fireCount(byFires[j]) })

	var flapping, unrouted []alerts.HygieneRule
	for _, r := range byFires {
		if flapsPerDay(r) >= flappingMinPerDay {
			flapping = append(flapping, r)
		}
		if r.Routed != nil && !*r.Routed {
			unrouted = append(unrouted, r)
		}
	}
	sort.SliceStable(flapping, func(i, j int) bool { return flapsPerDay(flapping[i]) > flapsPerDay(flapping[j]) })

	return &opsRules{
		Coverage:       hygiene.Coverage,
		Truncated:      hygiene.Truncated,
		TotalRules:     len(hygiene.Rules),
		TopByFireCount: firstRules(byFires),
		Flapping:       firstRules(flapping),
		FlappingTotal:  len(flapping),
		Unrouted:       firstRules(unrouted),
		UnroutedTotal:  len(unrouted),
	}
}

// Rules are normalized first, so an unavailable or unrecognized value carries no number.
func fireCount(r alerts.HygieneRule) int64 {
	if r.FireCount.Count == nil {
		return -1
	}
	return *r.FireCount.Count
}

func flapsPerDay(r alerts.HygieneRule) float64 {
	if r.FlapsPerDay.Value == nil {
		return -1
	}
	return *r.FlapsPerDay.Value
}

func firstRules(rules []alerts.HygieneRule) []alerts.HygieneRule {
	if len(rules) > opsRulesLimit {
		rules = rules[:opsRulesLimit]
	}
	if rules == nil {
		return []alerts.HygieneRule{}
	}
	return rules
}
