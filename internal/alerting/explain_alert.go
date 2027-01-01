package alerting

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/change_events"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	explainAlertDefaultLookbackMin = 60
	explainAlertChangeLookbackSec  = 2 * 60 * 60
	explainAlertMaxCorrelated      = 10
	explainAlertMaxChanges         = 15
	explainAlertDefaultEnv         = "prod"
)

// ExplainAlertArgs holds the input arguments for explain_alert.
type ExplainAlertArgs struct {
	RuleID          string  `json:"rule_id,omitempty" jsonschema:"Alert rule ID from get_alerts or get_alert_config"`
	RuleName        string  `json:"rule_name,omitempty" jsonschema:"Alert rule name (used when rule_id is omitted)"`
	EntityID        string  `json:"entity_id,omitempty" jsonschema:"Optional alert group / entity ID"`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Optional affected service name for APM and trace deviations"`
	Env             string  `json:"env,omitempty" jsonschema:"Optional deployment environment (used with service_name)"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Optional RFC3339 window start"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"Optional RFC3339 window end"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back (default 60)"`
}

// NewExplainAlertHandler returns the read-only composite triage handler for explain_alert.
func NewExplainAlertHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ExplainAlertArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args ExplainAlertArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.RuleID) == "" && strings.TrimSpace(args.RuleName) == "" {
			return utils.ToolErrorResult("explain_alert requires rule_id or rule_name"), nil, nil
		}

		startSec, endSec, err := resolveExplainAlertWindow(args)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}

		bundle := collectExplainAlertBundle(ctx, explainAlertDeps{
			client: client, cfg: cfg, req: req, args: args, startSec: startSec, endSec: endSec,
		})

		payload, err := json.Marshal(bundle)
		if err != nil {
			return nil, nil, err
		}

		dl := deeplink.NewBuilderForConfig(cfg).BuildAlertingLink(startSec*1000, endSec*1000, "", "")
		if strings.TrimSpace(args.RuleID) != "" {
			dl = deeplink.NewBuilderForConfig(cfg).BuildAlertRuleLink(args.RuleID, args.EntityID)
		}
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(dl),
			Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		}, nil, nil
	}
}

type explainAlertDeps struct {
	client   *http.Client
	cfg      models.Config
	req      *mcp.CallToolRequest
	args     ExplainAlertArgs
	startSec int64
	endSec   int64
}

func resolveExplainAlertWindow(args ExplainAlertArgs) (int64, int64, error) {
	params := map[string]any{}
	if args.StartTimeISO != "" {
		params["start_time_iso"] = args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		params["end_time_iso"] = args.EndTimeISO
	}
	if args.LookbackMinutes > 0 {
		params["lookback_minutes"] = args.LookbackMinutes
	}
	start, end, err := utils.GetTimeRange(params, explainAlertDefaultLookbackMin)
	if err != nil {
		return 0, 0, err
	}
	return start.Unix(), end.Unix(), nil
}

func collectExplainAlertBundle(ctx context.Context, deps explainAlertDeps) map[string]any {
	var (
		mu              sync.Mutex
		wg              sync.WaitGroup
		ruleState       any
		correlated      []AlertRuleData
		changes         any
		serviceDevs     any
		traceDevs       any
		warnings        []string
	)
	addWarning := func(msg string) {
		mu.Lock()
		warnings = append(warnings, msg)
		mu.Unlock()
	}

	wg.Add(3)
	go func() {
		defer wg.Done()
		res, w := fetchExplainRuleState(ctx, deps)
		if w != "" {
			addWarning(w)
		}
		mu.Lock()
		ruleState = res
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		res, w := fetchExplainCorrelatedAlerts(ctx, deps)
		if w != "" {
			addWarning(w)
		}
		mu.Lock()
		correlated = res
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		res, w := fetchExplainChangeEvents(ctx, deps)
		if w != "" {
			addWarning(w)
		}
		mu.Lock()
		changes = res
		mu.Unlock()
	}()

	if strings.TrimSpace(deps.args.ServiceName) != "" {
		wg.Add(2)
		go func() {
			defer wg.Done()
			res, w := fetchExplainServiceDeviations(ctx, deps)
			if w != "" {
				addWarning(w)
			}
			mu.Lock()
			serviceDevs = res
			mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			res, w := fetchExplainTraceDeviations(ctx, deps)
			if w != "" {
				addWarning(w)
			}
			mu.Lock()
			traceDevs = res
			mu.Unlock()
		}()
	}

	wg.Wait()

	out := map[string]any{
		"window": map[string]any{
			"start_time_iso": time.Unix(deps.startSec, 0).UTC().Format(time.RFC3339),
			"end_time_iso":   time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339),
		},
		"alert":             ruleState,
		"change_events":     changes,
		"correlated_alerts": correlated,
		"next_tools": []string{
			"get_alert_evidence",
			"get_alert_rule_state",
			"analyze_change_impact",
			"get_service_profile",
		},
	}
	if serviceDevs != nil {
		out["service_deviations"] = serviceDevs
	}
	if traceDevs != nil {
		out["trace_attribute_deviations"] = traceDevs
	}
	if len(warnings) > 0 {
		out["warnings"] = warnings
	}
	return out
}

func fetchExplainRuleState(ctx context.Context, deps explainAlertDeps) (any, string) {
	req := AlertRuleStateRequest{
		RuleID:       strings.TrimSpace(deps.args.RuleID),
		RuleName:     strings.TrimSpace(deps.args.RuleName),
		AlertGroupID: strings.TrimSpace(deps.args.EntityID),
		StartTime:    TimestampArg(time.Unix(deps.startSec, 0).UTC().Format(time.RFC3339)),
		EndTime:      TimestampArg(time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339)),
	}
	res, _, err := NewAlertRuleStateHandler(deps.client, deps.cfg)(ctx, deps.req, req)
	return decodeToolJSONResult(res, err, "alert_rule_state")
}

func fetchExplainCorrelatedAlerts(ctx context.Context, deps explainAlertDeps) ([]AlertRuleData, string) {
	windowSec := min(deps.endSec-deps.startSec, MaxAlertsMonitorWindowSeconds)
	if windowSec <= 0 {
		windowSec = int64(DefaultAlertsWindow / time.Second)
	}
	lim := explainAlertMaxCorrelated + 1
	args := GetAlertsArgs{
		State:     "firing",
		Timestamp: float64(deps.endSec),
		Window:    float64(windowSec),
		Limit:     &lim,
	}
	_, structured, err := NewGetAlertsHandler(deps.client, deps.cfg)(ctx, deps.req, args)
	if err != nil {
		return nil, "correlated_alerts: " + err.Error()
	}
	alertsResp, ok := structured.(AlertsResponse)
	if !ok {
		return nil, ""
	}
	var siblings []AlertRuleData
	for _, rule := range alertsResp.AlertRules {
		if deps.args.RuleID != "" && rule.RuleID == deps.args.RuleID {
			continue
		}
		siblings = append(siblings, rule)
		if len(siblings) >= explainAlertMaxCorrelated {
			break
		}
	}
	return siblings, ""
}

func fetchExplainChangeEvents(ctx context.Context, deps explainAlertDeps) (any, string) {
	changeStart := time.Unix(deps.startSec-explainAlertChangeLookbackSec, 0).UTC().Format(time.RFC3339)
	changeEnd := time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339)
	args := change_events.GetChangeEventsArgs{
		StartTimeISO: changeStart,
		EndTimeISO:   changeEnd,
		ServiceName:  strings.TrimSpace(deps.args.ServiceName),
		Env:          strings.TrimSpace(deps.args.Env),
	}
	queried, err := change_events.QueryChangeEvents(ctx, deps.client, deps.cfg, args)
	if err != nil {
		return nil, "change_events: " + err.Error()
	}
	events := queried.ChangeEvents
	if len(events) > explainAlertMaxChanges {
		events = events[:explainAlertMaxChanges]
	}
	return map[string]any{
		"count":                 len(queried.ChangeEvents),
		"returned":              len(events),
		"available_event_names": queried.AvailableEventNames,
		"events":                events,
	}, ""
}

func fetchExplainServiceDeviations(ctx context.Context, deps explainAlertDeps) (any, string) {
	args := apm.DeviationArgs{
		ServiceName:  strings.TrimSpace(deps.args.ServiceName),
		Env:          strings.TrimSpace(deps.args.Env),
		StartTimeISO: time.Unix(deps.startSec, 0).UTC().Format(time.RFC3339),
		EndTimeISO:   time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339),
	}
	res, _, err := apm.NewAPMServiceDeviationsHandler(deps.client, deps.cfg)(ctx, deps.req, args)
	return decodeToolJSONResult(res, err, "service_deviations")
}

func fetchExplainTraceDeviations(ctx context.Context, deps explainAlertDeps) (any, string) {
	env := strings.TrimSpace(deps.args.Env)
	if env == "" {
		env = explainAlertDefaultEnv
	}
	endTime := time.Unix(deps.endSec, 0).UTC()
	startTime := endTime.Add(-15 * time.Minute)
	if deps.endSec-deps.startSec < 15*60 && deps.endSec > deps.startSec {
		startTime = time.Unix(deps.startSec, 0).UTC()
	}
	args := traces.GetTraceAttributeDeviationsArgs{
		ComparisonMode: "errors",
		ServiceName:    strings.TrimSpace(deps.args.ServiceName),
		Environment:    env,
		StartTimeISO:   startTime.Format(time.RFC3339),
		EndTimeISO:     endTime.Format(time.RFC3339),
	}
	res, _, err := traces.NewGetTraceAttributeDeviationsHandler(deps.client, deps.cfg)(ctx, deps.req, args)
	return decodeToolJSONResult(res, err, "trace_attribute_deviations")
}

func decodeToolJSONResult(res *mcp.CallToolResult, err error, label string) (any, string) {
	if err != nil {
		return nil, label + ": " + err.Error()
	}
	if res == nil || len(res.Content) == 0 {
		return nil, ""
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return nil, ""
	}
	if res.IsError {
		return nil, label + ": " + tc.Text
	}
	var parsed any
	if uErr := json.Unmarshal([]byte(tc.Text), &parsed); uErr != nil {
		return tc.Text, ""
	}
	return parsed, ""
}
