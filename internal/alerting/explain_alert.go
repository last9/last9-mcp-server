package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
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
	explainAlertDefaultLookbackMin  = 60
	explainAlertChangeLookbackSec   = 2 * 60 * 60
	explainAlertMaxCorrelated       = 10
	explainAlertMaxSiblingInstances = 5
	explainAlertMaxChanges          = 15
	explainAlertMaxChangeSamples    = 20
	explainAlertMaxChangeBytes      = 12000
	explainAlertDefaultEnv          = "prod"
)

type ExplainAlertArgs struct {
	RuleID          string  `json:"rule_id,omitempty" jsonschema:"Alert rule ID from get_alerts or get_alert_config"`
	RuleName        string  `json:"rule_name,omitempty" jsonschema:"Alert rule name (used when rule_id is omitted)"`
	EntityID        string  `json:"entity_id,omitempty" jsonschema:"Optional alert group / entity ID"`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Optional affected service name for APM and trace deviations"`
	Env             string  `json:"env,omitempty" jsonschema:"Optional deployment environment; omitting leaves APM/change events unfiltered and defaults trace deviations to prod"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Optional RFC3339 start (overrides lookback_minutes; start-only ends 60m after start)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"Optional RFC3339 end (overrides lookback_minutes)"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back when timestamps are omitted (default 60)"`
}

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
		mu               sync.Mutex
		wg               sync.WaitGroup
		correlated       []AlertRuleData
		correlatedWindow map[string]string
		changes          any
		serviceDevs      any
		traceDevs        any
		warnings         []string
	)
	addWarnings := func(msgs ...string) {
		if len(msgs) == 0 {
			return
		}
		mu.Lock()
		warnings = append(warnings, msgs...)
		mu.Unlock()
	}

	// Resolve rule state first so change events anchor to the firing time and
	// sibling exclusion knows the normalized rule_id even when called by name.
	ruleState, stateWarnings := fetchExplainRuleState(ctx, deps)
	addWarnings(stateWarnings...)
	targetIDs, episode, firingWarnings := extractRuleFiringContext(ruleState, deps.args.RuleID)
	addWarnings(firingWarnings...)

	wg.Add(2)
	go func() {
		defer wg.Done()
		res, win, w := fetchExplainCorrelatedAlerts(ctx, deps, targetIDs)
		addWarnings(w...)
		mu.Lock()
		correlated = res
		correlatedWindow = win
		mu.Unlock()
	}()
	go func() {
		defer wg.Done()
		res, w := fetchExplainChangeEvents(ctx, deps, episode)
		addWarnings(w...)
		mu.Lock()
		changes = res
		mu.Unlock()
	}()

	if strings.TrimSpace(deps.args.ServiceName) != "" {
		wg.Add(2)
		go func() {
			defer wg.Done()
			res, w := fetchExplainServiceDeviations(ctx, deps)
			addWarnings(w...)
			mu.Lock()
			serviceDevs = res
			mu.Unlock()
		}()
		go func() {
			defer wg.Done()
			res, w := fetchExplainTraceDeviations(ctx, deps)
			addWarnings(w...)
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
	if correlatedWindow != nil {
		out["correlated_alerts_window"] = correlatedWindow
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

// extractRuleFiringContext reads get_alert_rule_state output, keyed by rule ID.
// rule_name is a regex filter, so every matched rule is a target, not a sibling.
// The episode is the most recent one across matched rules; nil when none fired.
func extractRuleFiringContext(ruleState any, fallbackRuleID string) (map[string]bool, *firingEpisode, []string) {
	targetIDs := map[string]bool{}
	if id := strings.TrimSpace(fallbackRuleID); id != "" {
		targetIDs[id] = true
	}
	m, ok := ruleState.(map[string]any)
	if !ok {
		return targetIDs, nil, nil
	}
	var latest firingEpisode
	for key, val := range m {
		entries, ok := val.([]any)
		if !ok {
			continue
		}
		if id := strings.TrimSpace(key); id != "" {
			targetIDs[id] = true
		}
		if ep, ok := latestFiringEpisode(entries); ok && ep.start > latest.start {
			latest = ep
		}
	}
	if latest.start == 0 {
		return targetIDs, nil, nil
	}
	var warning string
	if latest.lastNormal == 0 {
		warning = fmt.Sprintf("change_events: firing episode was already active at the first sample (%s) and may have started earlier; widen start_time_iso to find its start", formatUnixUTC(latest.start))
	} else {
		warning = fmt.Sprintf("change_events: history is sampled, so firing began after %s (last normal sample) and may have started earlier than %s (first firing sample); events marked may_follow_firing may have followed the firing", formatUnixUTC(latest.lastNormal), formatUnixUTC(latest.start))
	}
	return targetIDs, &latest, []string{warning}
}

// firingEpisode bounds a transition into firing seen only through samples:
// it happened after lastNormal and no later than start.
type firingEpisode struct {
	// start is the first firing sample of the episode.
	start int64
	// lastNormal is the non-firing sample just before start; 0 when the
	// episode was already firing at the first sample, leaving no lower bound.
	lastNormal int64
}

// mayFollowFiring reports whether a change at ts falls inside the sampled
// interval, so it may have happened after the alert fired. An episode with no
// lower bound marks nothing; its warning already covers the whole window.
func (e firingEpisode) mayFollowFiring(ts float64) bool {
	return e.lastNormal > 0 && int64(ts) > e.lastNormal
}

// explainChangeEvent is a change-event series annotated with its position
// relative to the firing interval.
type explainChangeEvent struct {
	change_events.TimeSeries
	MayFollowFiring bool `json:"may_follow_firing,omitempty"`
}

// latestFiringEpisode finds the last run of firing samples in one rule's history.
func latestFiringEpisode(entries []any) (firingEpisode, bool) {
	type point struct {
		ts     int64
		firing bool
	}
	points := make([]point, 0, len(entries))
	for _, item := range entries {
		sample, ok := item.(map[string]any)
		if !ok {
			continue
		}
		tsVal, _ := sample["timestamp"].(float64)
		if tsVal <= 0 {
			continue
		}
		firingVal, _ := sample["is_firing"].(float64)
		points = append(points, point{ts: int64(tsVal), firing: firingVal > 0})
	}
	sort.Slice(points, func(i, j int) bool { return points[i].ts < points[j].ts })

	last := len(points) - 1
	for last >= 0 && !points[last].firing {
		last--
	}
	if last < 0 {
		return firingEpisode{}, false
	}
	first := last
	for first > 0 && points[first-1].firing {
		first--
	}
	ep := firingEpisode{start: points[first].ts}
	if first > 0 {
		ep.lastNormal = points[first-1].ts
	}
	return ep, true
}

func fetchExplainRuleState(ctx context.Context, deps explainAlertDeps) (any, []string) {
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

func fetchExplainCorrelatedAlerts(ctx context.Context, deps explainAlertDeps, targetIDs map[string]bool) ([]AlertRuleData, map[string]string, []string) {
	requestedSpan := deps.endSec - deps.startSec
	windowSec := requestedSpan
	var warnings []string
	var sectionWindow map[string]string

	if windowSec <= 0 {
		windowSec = int64(DefaultAlertsWindow / time.Second)
	}
	if windowSec > MaxAlertsMonitorWindowSeconds {
		windowSec = MaxAlertsMonitorWindowSeconds
		clampedStart := time.Unix(deps.endSec-windowSec, 0).UTC().Format(time.RFC3339)
		clampedEnd := time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339)
		sectionWindow = map[string]string{
			"start_time_iso": clampedStart,
			"end_time_iso":   clampedEnd,
		}
		warnings = append(warnings, fmt.Sprintf("correlated_alerts: requested window exceeded %ds; covered final %ds (%s to %s)", MaxAlertsMonitorWindowSeconds, windowSec, clampedStart, clampedEnd))
	}

	args := GetAlertsArgs{
		State:     "firing",
		Timestamp: float64(deps.endSec),
		Window:    float64(windowSec),
	}
	res, structured, err := NewGetAlertsHandler(deps.client, deps.cfg)(ctx, deps.req, args)
	if err != nil {
		warnings = append(warnings, "correlated_alerts: "+err.Error())
		return nil, sectionWindow, warnings
	}
	if res != nil && res.IsError {
		errText := extractCallToolErrorText(res)
		if errText == "" {
			errText = "upstream lookup failed"
		}
		warnings = append(warnings, "correlated_alerts: "+errText)
		return nil, sectionWindow, warnings
	}
	alertsResp, ok := structured.(AlertsResponse)
	if !ok {
		return nil, sectionWindow, warnings
	}

	targetName := strings.TrimSpace(deps.args.RuleName)
	var siblings []AlertRuleData
	eligible := 0
	instancesTrimmed := false
	for _, rule := range alertsResp.AlertRules {
		if targetIDs[rule.RuleID] {
			continue
		}
		if len(targetIDs) == 0 && targetName != "" && strings.EqualFold(strings.TrimSpace(rule.RuleName), targetName) {
			continue
		}
		eligible++
		if len(siblings) >= explainAlertMaxCorrelated {
			continue
		}
		if len(rule.Alerts) > explainAlertMaxSiblingInstances {
			rule.Alerts = rule.Alerts[:explainAlertMaxSiblingInstances]
			instancesTrimmed = true
		}
		siblings = append(siblings, rule)
	}
	// Disclose both caps so a capped list is never read as the full set of firing alerts.
	if eligible > len(siblings) || instancesTrimmed {
		warnings = append(warnings, fmt.Sprintf("correlated_alerts: showing %d of %d firing rules, up to %d instances per rule; call get_alerts for the full list", len(siblings), eligible, explainAlertMaxSiblingInstances))
	}
	return siblings, sectionWindow, warnings
}

// fetchExplainChangeEvents queries changes in the lookback before the episode's
// first firing sample, or before the window end when no episode was observed.
func fetchExplainChangeEvents(ctx context.Context, deps explainAlertDeps, episode *firingEpisode) (any, []string) {
	firingSec := deps.endSec
	if episode != nil {
		firingSec = episode.start
	}
	changeStart := time.Unix(firingSec-explainAlertChangeLookbackSec, 0).UTC().Format(time.RFC3339)
	changeEnd := time.Unix(firingSec, 0).UTC().Format(time.RFC3339)
	args := change_events.GetChangeEventsArgs{
		StartTimeISO: changeStart,
		EndTimeISO:   changeEnd,
		ServiceName:  strings.TrimSpace(deps.args.ServiceName),
		Env:          strings.TrimSpace(deps.args.Env),
	}
	queried, err := change_events.QueryChangeEvents(ctx, deps.client, deps.cfg, args)
	if err != nil {
		return nil, []string{"change_events: " + err.Error()}
	}

	inInterval := 0
	annotated := make([]explainChangeEvent, 0, len(queried.ChangeEvents))
	for _, ev := range queried.ChangeEvents {
		marked := explainChangeEvent{TimeSeries: ev}
		if episode != nil {
			for _, v := range ev.Values {
				if episode.mayFollowFiring(v.Timestamp) {
					marked.MayFollowFiring = true
					inInterval++
					break
				}
			}
		}
		annotated = append(annotated, marked)
	}

	truncated := false
	events := annotated
	if len(events) > explainAlertMaxChanges {
		events = events[:explainAlertMaxChanges]
		truncated = true
	}

	bounded := make([]explainChangeEvent, 0, len(events))
	totalBytes := 2 // "[]"
	for _, ev := range events {
		if len(ev.Values) > explainAlertMaxChangeSamples {
			ev.Values = ev.Values[len(ev.Values)-explainAlertMaxChangeSamples:]
			truncated = true
		}
		encoded, mErr := json.Marshal(ev)
		if mErr != nil {
			continue
		}
		if len(bounded) > 0 && totalBytes+1+len(encoded) > explainAlertMaxChangeBytes {
			truncated = true
			break
		}
		if len(bounded) == 0 && len(encoded) > explainAlertMaxChangeBytes {
			// Still keep a sample-trimmed single item if needed, but mark truncated.
			ev.Values = nil
			encoded, _ = json.Marshal(ev)
			truncated = true
		}
		totalBytes += len(encoded) + 1
		bounded = append(bounded, ev)
	}

	var warnings []string
	if truncated {
		warnings = append(warnings, "change_events: output truncated; call get_change_events with a narrower window or service_name/event_name filter")
	}

	out := map[string]any{
		"window": map[string]string{
			"start_time_iso": changeStart,
			"end_time_iso":   changeEnd,
		},
		"count":                 len(queried.ChangeEvents),
		"returned":              len(bounded),
		"truncated":             truncated,
		"available_event_names": queried.AvailableEventNames,
		"events":                bounded,
	}
	if episode != nil {
		interval := map[string]string{"by_iso": formatUnixUTC(episode.start)}
		if episode.lastNormal > 0 {
			interval["after_iso"] = formatUnixUTC(episode.lastNormal)
		}
		out["firing_interval"] = interval
		out["events_in_firing_interval"] = inInterval
	}
	return out, warnings
}

func fetchExplainServiceDeviations(ctx context.Context, deps explainAlertDeps) (any, []string) {
	args := apm.DeviationArgs{
		ServiceName:  strings.TrimSpace(deps.args.ServiceName),
		Env:          strings.TrimSpace(deps.args.Env),
		StartTimeISO: time.Unix(deps.startSec, 0).UTC().Format(time.RFC3339),
		EndTimeISO:   time.Unix(deps.endSec, 0).UTC().Format(time.RFC3339),
	}
	res, _, err := apm.NewAPMServiceDeviationsHandler(deps.client, deps.cfg)(ctx, deps.req, args)
	return decodeToolJSONResult(res, err, "service_deviations")
}

func fetchExplainTraceDeviations(ctx context.Context, deps explainAlertDeps) (any, []string) {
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

func extractCallToolErrorText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	var parts []string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			parts = append(parts, strings.TrimSpace(tc.Text))
		}
	}
	return strings.Join(parts, "; ")
}

func decodeToolJSONResult(res *mcp.CallToolResult, err error, label string) (any, []string) {
	if err != nil {
		return nil, []string{label + ": " + err.Error()}
	}
	if res == nil || len(res.Content) == 0 {
		return nil, nil
	}
	var warnings []string
	for _, extra := range res.Content[1:] {
		if tc, ok := extra.(*mcp.TextContent); ok && strings.TrimSpace(tc.Text) != "" {
			warnings = append(warnings, label+": "+strings.TrimSpace(tc.Text))
		}
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		return nil, warnings
	}
	if res.IsError {
		return nil, append(warnings, label+": "+tc.Text)
	}
	var parsed any
	if uErr := json.Unmarshal([]byte(tc.Text), &parsed); uErr != nil {
		if strings.TrimSpace(tc.Text) != "" {
			warnings = append(warnings, label+": "+strings.TrimSpace(tc.Text))
		}
		return tc.Text, warnings
	}
	return parsed, warnings
}
