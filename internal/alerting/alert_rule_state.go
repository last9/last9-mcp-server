package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

type AlertRuleStateRequest struct {
	RuleID         string       `json:"rule_id,omitempty" jsonschema:"Exact rule ID, default all"`
	AlertGroupID   string       `json:"alert_group_id,omitempty" jsonschema:"Optional filter by alert group ID"`
	RuleName       string       `json:"rule_name,omitempty" jsonschema:"Optional regex filter by rule name"`
	AlertGroupName string       `json:"alert_group_name,omitempty" jsonschema:"Optional regex filter by alert group name"`
	LabelFilters   string       `json:"label_filters,omitempty" jsonschema:"Optional exact matches, comma-separated key=value, e.g. cluster=prod"`
	State          string       `json:"state,omitempty" jsonschema:"Optional state filter (e.g. firing)"`
	StartTime      TimestampArg `json:"start_time" jsonschema:"(Required) Inclusive RFC3339 or Unix seconds."`
	EndTime        TimestampArg `json:"end_time" jsonschema:"(Required) Inclusive end, same formats as start_time"`
	Step           int64        `json:"step,omitempty" jsonschema:"Optional seconds between samples"`
}

func PrepareAlertRuleStateArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, nil
	}
	if fields["start_time_iso"] != nil {
		return nil, errors.New(`unexpected additional properties ["start_time_iso"]. Use start_time for the beginning of the alert-history window. You can pass the same RFC3339 timestamp.`)
	}
	var missing []string
	for _, name := range []string{"start_time", "end_time"} {
		if fields[name] == nil {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		// The schema error alone names the arguments but not how to fill them,
		// and agents read it as the history API being unavailable.
		return nil, fmt.Errorf("missing required %s: get_alert_rule_state has no default window. For \"since T\", set start_time to T and end_time to now. %s.",
			strings.Join(missing, " and "), timestampFormatHint)
	}
	rawStep, ok := fields["step"]
	if !ok {
		return raw, nil
	}
	step, err := normalizeAlertRuleStateStep(rawStep)
	if err != nil {
		return nil, err
	}
	if step == nil {
		return raw, nil
	}
	fields["step"] = step
	return json.Marshal(fields)
}

// normalizeAlertRuleStateStep rewrites a duration string such as "5m" to
// seconds, returning nil to leave other values to schema validation. An
// explicit 0 is rejected because only an omitted step selects the default.
func normalizeAlertRuleStateStep(raw json.RawMessage) (json.RawMessage, error) {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		if f, err := n.Float64(); err == nil && f == 0 {
			return nil, errors.New("step must be greater than 0; omit step to use the default")
		}
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return nil, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(s))
	if err != nil || d < time.Second {
		return nil, nil
	}
	return json.Marshal(int64(d / time.Second))
}

// TimestampArg is a time argument as the caller sent it: a JSON integer or string.
// The handler parses it, so a bad value gets an error naming the argument.
type TimestampArg string

func (a *TimestampArg) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*a = TimestampArg(s)
		return nil
	}
	*a = TimestampArg(data)
	return nil
}

// AlertRuleStateInputSchema is the inferred schema with start_time and end_time
// widened to integer or string, which inference cannot express.
func AlertRuleStateInputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[AlertRuleStateRequest](&jsonschema.ForOptions{
		TypeSchemas: map[reflect.Type]*jsonschema.Schema{
			reflect.TypeFor[TimestampArg](): {Types: []string{"integer", "string"}},
		},
	})
	if err != nil {
		panic(fmt.Sprintf("get_alert_rule_state input schema: %v", err))
	}
	return schema
}

const (
	alertRuleStateMaxPoints             = 100
	alertRuleStateConcurrency           = 5
	alertRuleStateDefaultSamples        = 25
	alertRuleStateFutureSkewAllowance   = 15 * time.Minute
	alertRuleStateHistoryMaxSpanSeconds = 30 * 24 * 3600
)

// defaultAlertRuleStateStep aims for ~25 samples (end_time included) to keep the
// fan-out small, but never steps past the monitor lookback unless the sample cap
// forces it, since a wider step leaves gaps no sample observes.
func defaultAlertRuleStateStep(span int64) int64 {
	if span < 60 {
		return max(1, span)
	}
	step := min(max(60, ceilDiv(span, alertRuleStateDefaultSamples-1)), MaxAlertsMonitorWindowSeconds)
	return max(step, ceilDiv(span, alertRuleStateMaxPoints-1))
}

func ceilDiv(a, b int64) int64 {
	if a <= 0 {
		return 0
	}
	return (a-1)/b + 1
}

// alertRuleStateTimeout bounds the whole sampling run well below the clients'
// 3-minute tool-call timeout, so a slow upstream gets guidance instead of silence.
var alertRuleStateTimeout = 60 * time.Second

// earliestAlertTime (2000-01-01) rejects small numbers, which are durations or
// relative offsets rather than timestamps.
var earliestAlertTime = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).Unix()

const timestampFormatHint = "Use Unix epoch seconds like 1718000000 or RFC3339 like 2024-06-10T06:13:20Z; get_current_time returns the current time in both"

// parseTimestampArg returns arg as Unix seconds. Integers of 13, 16 or 19 digits
// are read as epoch milliseconds, microseconds or nanoseconds.
func parseTimestampArg(name string, arg TimestampArg) (int64, error) {
	raw := strings.TrimSpace(string(arg))
	if raw == "" {
		return 0, fmt.Errorf("%s is required. %s", name, timestampFormatHint)
	}
	var sec int64
	if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
		sec = epochSeconds(n)
	} else if t, err := utils.ParseToolTimestamp(raw); err == nil {
		sec = t.Unix()
	} else {
		return 0, fmt.Errorf("%s %q is not a timestamp. %s", name, raw, timestampFormatHint)
	}
	if sec < earliestAlertTime {
		return 0, fmt.Errorf("%s %q is before 2000-01-01: pass an absolute time, not a duration or offset. %s", name, raw, timestampFormatHint)
	}
	return sec, nil
}

const labelFiltersHint = `label_filters takes exact matches as comma-separated key=value pairs, e.g. cluster=prod,env=staging. Regex (=~), negation (!=, !~) and alternatives (a|b) are not supported: make one call per value`

// labelFiltersQuery validates label_filters and rewrites each key=value pair as
// the key:value pair the monitor API parses. key:value is accepted as sent.
func labelFiltersQuery(filters string) (string, error) {
	if strings.TrimSpace(filters) == "" {
		return "", nil
	}
	pairs := strings.Split(filters, ",")
	for i, pair := range pairs {
		key, value, ok := cutLabelPair(pair)
		if !ok {
			return "", fmt.Errorf("label_filters pair %q is not supported. %s", strings.TrimSpace(pair), labelFiltersHint)
		}
		pairs[i] = key + ":" + value
	}
	return strings.Join(pairs, ","), nil
}

// cutLabelPair splits pair at its first '=' or ':', so a value may contain
// either (instance=host:9090).
func cutLabelPair(pair string) (key, value string, ok bool) {
	sep := strings.IndexAny(pair, "=:")
	if sep < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(pair[:sep])
	value = strings.TrimSpace(pair[sep+1:])
	if unquoted, err := strconv.Unquote(value); err == nil {
		value = unquoted
	}
	if key == "" || value == "" || strings.ContainsAny(key, "!~\" ") || strings.HasPrefix(value, "~") || strings.Contains(value, "|") {
		return "", "", false
	}
	return key, value, true
}

func epochSeconds(n int64) int64 {
	switch {
	case n >= 1e17:
		return n / 1e9
	case n >= 1e14:
		return n / 1e6
	case n >= 1e11:
		return n / 1e3
	default:
		return n
	}
}

func NewAlertRuleStateHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, AlertRuleStateRequest) (*mcp.CallToolResult, any, error) {
	if client == nil {
		client = http.DefaultClient
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, args AlertRuleStateRequest) (*mcp.CallToolResult, any, error) {
		startTime, err := parseTimestampArg("start_time", args.StartTime)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		endTime, err := parseTimestampArg("end_time", args.EndTime)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		if startTime >= endTime {
			return utils.ToolErrorResult("start_time must be less than end_time"), nil, nil
		}
		if args.Step < 0 {
			return utils.ToolErrorResult("step must be greater than 0"), nil, nil
		}
		labelFilters, err := labelFiltersQuery(args.LabelFilters)
		if err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}

		var notes []string
		now := utils.Now().Unix()
		if startTime < now && endTime > now && endTime-now <= int64(alertRuleStateFutureSkewAllowance/time.Second) {
			origEnd := endTime
			endTime = now
			notes = append(notes, fmt.Sprintf("end_time was clamped from %s to current time %s (upstream only answers for past instants).", formatUnixUTC(origEnd), formatUnixUTC(now)))
		}

		// Cannot overflow: parseTimestampArg rejects times before 2000, so both ends are positive.
		span := endTime - startTime

		step := args.Step
		if step == 0 {
			step = defaultAlertRuleStateStep(span)
		} else if span/step >= alertRuleStateMaxPoints-1 && ceilDiv(span, step)+1 > alertRuleStateMaxPoints {
			minStep := ceilDiv(span, alertRuleStateMaxPoints-1)
			notes = append(notes, fmt.Sprintf("step was increased from %d to %d seconds to stay within the %d-sample limit.", step, minStep, alertRuleStateMaxPoints))
			step = minStep
		}
		points := ceilDiv(span, step) + 1
		if step > MaxAlertsMonitorWindowSeconds {
			notes = append(notes, fmt.Sprintf("samples are %d seconds apart but each looks back only %d seconds, so firings between samples are missed; split the range for full coverage.", step, MaxAlertsMonitorWindowSeconds))
		}
		sampleTime := func(i int64) int64 {
			if i >= points-1 {
				return endTime
			}
			return startTime + i*step
		}
		if msg := futureSampleError(startTime, sampleTime(points-1), now); msg != "" {
			return utils.ToolErrorResult(msg), nil, nil
		}

		api := last9api.NewClient(client, cfg)
		sampleCtx, cancel := context.WithTimeout(ctx, alertRuleStateTimeout)
		defer cancel()
		_, loc := utils.RequestLocation(req)

		var finalResults map[string][]ruleStateDatapoint
		if span <= alertRuleStateHistoryMaxSpanSeconds {
			hist, err := alerts.GetMonitorHistory(sampleCtx, api, alerts.GetMonitorHistoryInput{
				StartTime:      startTime,
				EndTime:        endTime,
				Step:           step,
				RuleID:         args.RuleID,
				AlertGroupID:   args.AlertGroupID,
				RuleName:       args.RuleName,
				AlertGroupName: args.AlertGroupName,
				LabelFilters:   labelFilters,
				State:          args.State,
			})
			switch {
			case err == nil:
				finalResults = historyDatapoints(hist.Rules, loc)
			case isHistoryEndpointUnavailable(err):
				// Older backends lack the history API; sample per timestamp below.
			case ctx.Err() == nil && errors.Is(sampleCtx.Err(), context.DeadlineExceeded):
				return utils.ToolErrorResult(fmt.Sprintf(
					"get_alert_rule_state timed out after %s while fetching alert history. Retry with a narrower start_time/end_time or filter by alert_group_id or rule_name.",
					alertRuleStateTimeout)), nil, nil
			default:
				return nil, nil, err
			}
		}

		if finalResults == nil {
			schedule := ruleStateSchedule{points: points, sampleTime: sampleTime}
			samples, fetched, err := sampleRuleStates(sampleCtx, api, schedule, ruleStateQuery{
				monitor: alerts.GetMonitorInput{
					// One monitor call answers for at most MaxAlertsMonitorWindowSeconds.
					Window:         min(step, MaxAlertsMonitorWindowSeconds),
					AlertGroupID:   args.AlertGroupID,
					RuleName:       args.RuleName,
					AlertGroupName: args.AlertGroupName,
					LabelFilters:   labelFilters,
					State:          args.State,
				},
				ruleID: args.RuleID,
			})
			if err != nil {
				if ctx.Err() != nil || !errors.Is(sampleCtx.Err(), context.DeadlineExceeded) {
					return nil, nil, err
				}
				got := countTrue(fetched)
				if got == 0 {
					return utils.ToolErrorResult(fmt.Sprintf(
						"get_alert_rule_state timed out after %s with 0 of %d samples fetched; each sample is one upstream call. Retry with fewer samples: increase step or narrow start_time/end_time, and filter by alert_group_id or rule_name.",
						alertRuleStateTimeout, points)), nil, nil
				}
				notes = append(notes, fmt.Sprintf("partial result: timed out after %s with %d of %d samples fetched; unfetched timestamps are omitted. Increase step or narrow start_time/end_time for complete coverage.", alertRuleStateTimeout, got, points))
			}
			finalResults = sampledDatapoints(samples, fetched, schedule, loc)
		}

		if len(finalResults) == 0 && (args.RuleID != "" || args.AlertGroupID != "" || args.RuleName != "" || args.AlertGroupName != "") {
			notes = append(notes, "No alert rules matched the supplied filters in the sampled time range. Check rule_id, alert_group_id, rule_name and alert_group_name with get_alert_config; broaden the time range or remove other filters. An empty history does not establish whether the group or rule exists.")
		}
		formattedBytes, err := json.Marshal(finalResults)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal results: %w", err)
		}

		content := []mcp.Content{
			&mcp.TextContent{
				Text: string(formattedBytes),
			},
		}
		if len(notes) > 0 {
			content = append(content, &mcp.TextContent{
				Text: "Note: " + strings.Join(notes, " "),
			})
		}

		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(deeplink.NewBuilderForConfig(cfg).BuildAlertRuleLink(args.RuleID, args.AlertGroupID)),
			Content: content,
		}, nil, nil
	}
}

// futureSampleError checks the last scheduled sample, not end_time: an end_time
// past now is fine while no sample lands after it.
func futureSampleError(start, lastSample, now int64) string {
	if lastSample <= now {
		return ""
	}
	remedy := fmt.Sprintf("set end_time to %d or earlier, or call get_current_time and use its value as end_time", now)
	if start >= now {
		// Moving end_time alone would put it at or before start_time.
		remedy = fmt.Sprintf("set start_time before %d and end_time to %d or earlier, or call get_current_time and end the window at its value", now, now)
	}
	return fmt.Sprintf("sample at %d (%s) is in the future: the current time is %d (%s). The upstream only answers for past instants; %s.",
		lastSample, formatUnixUTC(lastSample), now, formatUnixUTC(now), remedy)
}

func formatUnixUTC(sec int64) string {
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

// ruleState is all a sample keeps of a rule, so completed samples do not hold
// annotations and labels on the heap while the rest are fetched.
type ruleState struct {
	ruleID string
	firing bool
}

type ruleStateDatapoint struct {
	Timestamp      int64  `json:"timestamp"`
	TimestampLocal string `json:"timestamp_local,omitempty"`
	IsFiring       int    `json:"is_firing"`
}

func newRuleStateDatapoint(t int64, firing int, loc *time.Location) ruleStateDatapoint {
	dp := ruleStateDatapoint{Timestamp: t, IsFiring: firing}
	if loc != nil {
		dp.TimestampLocal = time.Unix(t, 0).In(loc).Format(time.RFC3339)
	}
	return dp
}

func historyDatapoints(rules map[string][]alerts.MonitorHistoryDatapoint, loc *time.Location) map[string][]ruleStateDatapoint {
	out := make(map[string][]ruleStateDatapoint, len(rules))
	for ruleID, rows := range rules {
		dps := make([]ruleStateDatapoint, len(rows))
		for i, row := range rows {
			dps[i] = newRuleStateDatapoint(row.Timestamp, row.IsFiring, loc)
		}
		out[ruleID] = dps
	}
	return out
}

type ruleStateSchedule struct {
	points     int64
	sampleTime func(i int64) int64
}

type ruleStateQuery struct {
	monitor alerts.GetMonitorInput
	ruleID  string
}

// sampleRuleStates calls the monitor once per scheduled sample. On error, fetched
// still marks the samples that completed, so a timeout can return a partial result.
func sampleRuleStates(ctx context.Context, api *last9api.Client, schedule ruleStateSchedule, q ruleStateQuery) ([][]ruleState, []bool, error) {
	samples := make([][]ruleState, schedule.points)
	fetched := make([]bool, schedule.points)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(alertRuleStateConcurrency)
	// Index-bounded by the validated `points` so the loop terminates by
	// construction; a value-bounded `t <= end_time` loop can run unbounded
	// when the span arithmetic overflows.
	for i := int64(0); i < schedule.points; i++ {
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			sample := q.monitor
			sample.Timestamp = schedule.sampleTime(i)
			rules, err := fetchRuleStates(gctx, api, sample, q.ruleID)
			if err != nil {
				return err
			}
			samples[i] = rules
			fetched[i] = true
			return nil
		})
	}
	return samples, fetched, g.Wait()
}

// sampledDatapoints builds a timeseries over the fetched samples for every rule seen.
// A rule absent from a fetched sample is zero-filled; unfetched samples are omitted.
func sampledDatapoints(samples [][]ruleState, fetched []bool, schedule ruleStateSchedule, loc *time.Location) map[string][]ruleStateDatapoint {
	firing := make(map[string]map[int64]int)
	var timestamps []int64
	for i, rules := range samples {
		if !fetched[i] {
			continue
		}
		t := schedule.sampleTime(int64(i))
		timestamps = append(timestamps, t)
		for _, rule := range rules {
			if firing[rule.ruleID] == nil {
				firing[rule.ruleID] = make(map[int64]int)
			}
			if rule.firing {
				firing[rule.ruleID][t] = 1
			}
		}
	}
	out := make(map[string][]ruleStateDatapoint, len(firing))
	for ruleID, byTime := range firing {
		dps := make([]ruleStateDatapoint, len(timestamps))
		for i, t := range timestamps {
			dps[i] = newRuleStateDatapoint(t, byTime[t], loc)
		}
		out[ruleID] = dps
	}
	return out
}

func countTrue(flags []bool) int {
	n := 0
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

func isHistoryEndpointUnavailable(err error) bool {
	var httpErr *utils.UpstreamHTTPError
	if !errors.As(err, &httpErr) {
		return false
	}
	return httpErr.StatusCode == http.StatusNotFound ||
		httpErr.StatusCode == http.StatusMethodNotAllowed ||
		httpErr.StatusCode == http.StatusNotImplemented
}

func fetchRuleStates(ctx context.Context, api *last9api.Client, in alerts.GetMonitorInput, ruleID string) ([]ruleState, error) {
	resp, err := alerts.GetMonitor(ctx, api, in)
	if err != nil {
		return nil, fmt.Errorf("sample at timestamp %d: %w", in.Timestamp, err)
	}
	var states []ruleState
	for _, rule := range resp.AlertRules {
		if ruleID == "" || rule.RuleID == ruleID {
			states = append(states, ruleState{ruleID: rule.RuleID, firing: rule.State == "firing"})
		}
	}
	return states, nil
}
