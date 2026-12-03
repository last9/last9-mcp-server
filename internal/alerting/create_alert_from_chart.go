package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Backend defaults applied when optional create fields are omitted;
// cited verbatim in results so every default is auditable.
const (
	defaultThresholdOperator = ">"
	defaultThreshold         = "0.01"
	defaultEvalWindow        = 5
	defaultBadMinutes        = 3
	defaultSeverity          = severityBreach
)

var validThresholdOperators = map[string]bool{
	">": true, "<": true, ">=": true, "<=": true, "==": true, "!=": true,
}

// CreateAlertFromChartArgs holds the input arguments for
// create_alert_from_chart: chart identity plus flat rule-editor fields.
type CreateAlertFromChartArgs struct {
	Surface           string            `json:"surface" jsonschema:"(Required) Surface identifier; one of discover-service or discover-exceptions"`
	ChartKey          string            `json:"chart_key" jsonschema:"(Required) Chart key within the surface, for example apdex, error_rate, response_time, exception_count"`
	ServiceName       string            `json:"service_name" jsonschema:"(Required) Service/entity name the chart is scoped to"`
	SignalKey         string            `json:"signal_key" jsonschema:"(Required) Signal key returned by describe_alert_chart for this chart"`
	Name              string            `json:"name" jsonschema:"(Required) Alert rule name; duplicate names are rejected with a conflict"`
	Env               string            `json:"env,omitempty" jsonschema:"Environment when the chart distinguishes one, for example prod"`
	Attributes        map[string]string `json:"attributes,omitempty" jsonschema:"Extra identity dimensions some charts need; use exactly the key names describe_alert_chart reports"`
	Threshold         *float64          `json:"threshold,omitempty" jsonschema:"Breach threshold in the signal's own unit as reported by describe_alert_chart; must be 0 or more; omit for the backend default 0.01 (rate/count signals only — score-unit signals like apdex need an explicit threshold)"`
	ThresholdOperator string            `json:"threshold_operator,omitempty" jsonschema:"Comparison operator: > < >= <= == or !=; default >"`
	EvalWindow        *int              `json:"eval_window,omitempty" jsonschema:"Evaluation window in minutes, range 1-60; default 5"`
	BadMinutes        *int              `json:"bad_minutes,omitempty" jsonschema:"Minutes within eval_window the condition must hold before firing, range 1-eval_window; default 3"`
	Severity          string            `json:"severity,omitempty" jsonschema:"Severity: breach or threat; when omitted the backend derives it from the algorithm and static chart rules default to breach"`
	GroupID           string            `json:"group_id,omitempty" jsonschema:"Alert group UUID the chart resolves to; normally omit. The backend rejects any group other than the chart's own, so use only a group_id already returned for this chart"`
	Description       string            `json:"description,omitempty" jsonschema:"Responder-facing symptom, impact, and intended action stored on the rule as properties.description"`
	OnNoData          string            `json:"on_no_data,omitempty" jsonschema:"Set to alert to fire a No data alert after 2x eval_window minutes without samples; omit to leave off"`
}

// NewCreateAlertFromChartHandler returns the MCP tool handler for
// create_alert_from_chart: one-call static-threshold rule creation from a
// covered Discover chart identity.
func NewCreateAlertFromChartHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateAlertFromChartArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, mcpReq *mcp.CallToolRequest, args CreateAlertFromChartArgs) (*mcp.CallToolResult, any, error) {
		surface := strings.TrimSpace(args.Surface)
		if surface == "" {
			return utils.ToolErrorResult("surface is required"), nil, nil
		}
		if msg := uncoveredSurfaceError(surface, cfg.ToolFilter); msg != "" {
			return utils.ToolErrorResult(msg), nil, nil
		}
		chartKey := strings.TrimSpace(args.ChartKey)
		if chartKey == "" {
			return utils.ToolErrorResult("chart_key is required"), nil, nil
		}
		serviceName := strings.TrimSpace(args.ServiceName)
		if serviceName == "" {
			return utils.ToolErrorResult("service_name is required"), nil, nil
		}
		signalKey := strings.TrimSpace(args.SignalKey)
		if signalKey == "" {
			return utils.ToolErrorResult("signal_key is required"), nil, nil
		}
		name := strings.TrimSpace(args.Name)
		if name == "" {
			return utils.ToolErrorResult("name is required"), nil, nil
		}
		if args.ThresholdOperator != "" && !validThresholdOperators[args.ThresholdOperator] {
			return utils.ToolErrorResult("threshold_operator must be one of > < >= <= == !="), nil, nil
		}
		if args.Threshold != nil && *args.Threshold < 0 {
			return utils.ToolErrorResult("threshold must be a non-negative number"), nil, nil
		}
		evalWindow := defaultEvalWindow
		if args.EvalWindow != nil {
			if *args.EvalWindow < 1 || *args.EvalWindow > 60 {
				return utils.ToolErrorResult("eval_window must be between 1 and 60 minutes"), nil, nil
			}
			evalWindow = *args.EvalWindow
		}
		if args.BadMinutes != nil && (*args.BadMinutes < 1 || *args.BadMinutes > evalWindow) {
			return utils.ToolErrorResult(fmt.Sprintf("bad_minutes must be between 1 and eval_window (%d minutes)", evalWindow)), nil, nil
		}
		if args.Severity != "" && args.Severity != severityBreach && args.Severity != severityThreat {
			return utils.ToolErrorResult("severity must be breach or threat"), nil, nil
		}
		if args.OnNoData != "" && args.OnNoData != "alert" {
			return utils.ToolErrorResult("on_no_data must be alert or omitted"), nil, nil
		}
		ctx, cancel := newAlertWriteContext(ctx)
		defer cancel()

		req := alerts.IntelligenceRequest{
			Surface:    surface,
			ChartKey:   chartKey,
			Entity:     alertIntelEntity(serviceName, args.Env, args.Attributes),
			SignalKey:  signalKey,
			Name:       name,
			CreatedVia: newCreatedViaFields(mcpReq),
		}
		// Omitted optionals stay zero-valued so omitempty drops them from the
		// wire payload and the backend defaults apply untouched.
		if args.Threshold != nil {
			req.Threshold = strconv.FormatFloat(*args.Threshold, 'f', -1, 64)
		}
		req.ThresholdOperator = args.ThresholdOperator
		if args.EvalWindow != nil {
			req.EvalWindow = *args.EvalWindow
		}
		if args.BadMinutes != nil {
			req.BadMinutes = *args.BadMinutes
		}
		req.Severity = args.Severity
		req.GroupID = strings.TrimSpace(args.GroupID)
		req.Description = args.Description
		req.OnNoData = args.OnNoData

		api := last9api.NewClient(client, cfg)
		body, err := alerts.CreateAlertFromChart(ctx, api, req)
		if err != nil {
			var apiErr *utils.UpstreamHTTPError
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &apiErr) && !errors.As(err, &unknown) {
				if classifyAlertIntelligenceError(apiErr.StatusCode, apiErr.Body) == classUnknownSignal {
					describedBody, describeErr := alerts.DescribeAlertChart(ctx, api, alerts.IntelligenceRequest{
						Surface: req.Surface, ChartKey: req.ChartKey, Entity: req.Entity,
					})
					var described alerts.IntelligenceResponse
					if describeErr == nil {
						_ = json.Unmarshal(describedBody, &described)
					}
					return utils.ToolErrorResult(unknownSignalGuidance(apiErr, signalKey, described.Signals)), nil, nil
				}
				return utils.ToolErrorResult(alertIntelGuidance(apiErr)), nil, nil
			}
			return nil, nil, err
		}

		var resp alerts.IntelligenceResponse
		if err := json.Unmarshal(body, &resp); err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("failed to parse alert intelligence response: %w", err))
		}
		if strings.TrimSpace(resp.ID) == "" {
			return nil, nil, utils.MarkUnusableWriteResponse(errors.New("alert intelligence create returned success but no rule id"))
		}
		if resp.GroupID == "" {
			resp.GroupID = req.GroupID
		}
		if failure := disableChartRule(ctx, api, resp.GroupID, resp.ID); failure != nil {
			return failure, nil, nil
		}
		return alertRuleMutationResult(cfg, createFromChartReport(resp, args), deeplink.AlertRuleReference{
			RuleID: resp.ID, GroupID: resp.GroupID, GroupName: resp.GroupName,
		}), nil, nil
	}
}

// disableChartRule turns the just-created rule into a draft, as create_alert creates one.
// The chart create takes no is_disabled, so the rule is live until this lands; a failure
// is reported as such, never as a failed create the agent would retry into a duplicate.
func disableChartRule(ctx context.Context, api *last9api.Client, groupID, ruleID string) *mcp.CallToolResult {
	const noRetry = "; do not retry create_alert_from_chart, which would create a duplicate rule."
	if groupID == "" {
		return utils.ToolErrorResult(fmt.Sprintf("Created alert rule %s, but the response named no alert group, so it was not disabled and may be live. "+
			"Find its entity_id with get_alert_config (rule_name), then run patch_alert with that entity_id, id=%s and is_disabled=true, or remove it with delete_alert"+noRetry, ruleID, ruleID))
	}
	disabled := true
	err := entities.PatchAlertRule(ctx, api, entities.AlertRuleInput{
		EntityID: groupID,
		RuleID:   ruleID,
		Body:     alertPatchBody{IsDisabled: &disabled},
	})
	if err == nil {
		return nil
	}
	return utils.ToolErrorResult(fmt.Sprintf("Created alert rule %s in group %s, but %s. "+
		"Run patch_alert entity_id=%s id=%s is_disabled=true (safe to repeat), or remove it with delete_alert"+noRetry,
		ruleID, groupID, disableFailure(err), groupID, ruleID))
}

// disableFailure states what is known about the failed disable from the error's type alone:
// the raw error carries the request URL and the client's generic retry advice.
func disableFailure(err error) string {
	var unknown *utils.WriteOutcomeUnknownError
	var apiErr *utils.UpstreamHTTPError
	switch {
	case errors.As(err, &unknown):
		return fmt.Sprintf("whether the disable landed is unknown (%s), so it may be live and can fire", unknown.Cause)
	case errors.As(err, &apiErr):
		return fmt.Sprintf("the disable was refused (HTTP %d), so it is live and can fire", apiErr.StatusCode)
	default:
		return "the disable request failed without an answer from the API, so it may be live and can fire"
	}
}

// createFromChartReport renders the post-create summary: rule/group linkage,
// the effective condition with each applied backend default called out, and
// the draft note so callers know the rule will not fire until promoted.
func createFromChartReport(resp alerts.IntelligenceResponse, args CreateAlertFromChartArgs) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Created alert rule %s", resp.ID)
	if resp.GroupID != "" {
		fmt.Fprintf(&b, " in group %s", resp.GroupID)
	}
	if resp.KPIID != "" {
		fmt.Fprintf(&b, " (KPI %s)", resp.KPIID)
	}
	fmt.Fprintf(&b, " for signal %s on %s/%s.", args.SignalKey, strings.TrimSpace(args.Surface), strings.TrimSpace(args.ChartKey))

	settings := make([]string, 0, 5)
	setting := func(label, value string, defaulted bool) {
		if defaulted {
			value += " (backend default)"
		}
		settings = append(settings, "- "+label+": "+value)
	}
	op := args.ThresholdOperator
	if op == "" {
		op = defaultThresholdOperator
	}
	setting("threshold_operator", op, args.ThresholdOperator == "")
	threshold := defaultThreshold
	if args.Threshold != nil {
		threshold = strconv.FormatFloat(*args.Threshold, 'f', -1, 64)
	}
	setting("threshold", threshold, args.Threshold == nil)
	window := defaultEvalWindow
	if args.EvalWindow != nil {
		window = *args.EvalWindow
	}
	setting("eval_window", fmt.Sprintf("%d minutes", window), args.EvalWindow == nil)
	bad := defaultBadMinutes
	if args.BadMinutes != nil {
		bad = *args.BadMinutes
	}
	setting("bad_minutes", strconv.Itoa(bad), args.BadMinutes == nil)
	severity := args.Severity
	if severity == "" {
		setting("severity", defaultSeverity+" (backend default for static chart rules)", false)
	} else {
		setting("severity", severity, false)
	}

	b.WriteString("\n\nApplied settings:\n")
	b.WriteString(strings.Join(settings, "\n"))
	b.WriteString("\n\n" + draftCreatedNote)
	return b.String()
}
