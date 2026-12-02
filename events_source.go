package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/change_events"
	eventspkg "last9-mcp/internal/events"
	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/traces"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func eventSource(client *http.Client, cfg models.Config) eventspkg.Source {
	return func(ctx context.Context, name string, filters map[string]any, since, until time.Time) ([]eventspkg.Occurrence, error) {
		if since.IsZero() {
			since = until.Add(-5 * time.Minute)
		}
		in := eventSourceInput{client: client, cfg: cfg, filters: filters, since: since, until: until}
		switch name {
		case eventspkg.AlertStateChanged:
			return alertOccurrences(ctx, in)
		case eventspkg.ChangeEventCreated:
			return changeOccurrences(ctx, in)
		case eventspkg.ExceptionNewFingerprint:
			return exceptionOccurrences(ctx, in)
		default:
			return nil, fmt.Errorf("unknown event type %q", name)
		}
	}
}

type eventSourceInput struct {
	client       *http.Client
	cfg          models.Config
	filters      map[string]any
	since, until time.Time
}

func alertOccurrences(ctx context.Context, in eventSourceInput) ([]eventspkg.Occurrence, error) {
	resp, err := alerting.FetchAlertsMonitor(ctx, in.client, in.cfg, alerting.AlertsMonitorQuery{Timestamp: in.until.Unix(), Window: min(int64(in.until.Sub(in.since).Seconds())+1, alerting.MaxAlertsMonitorWindowSeconds)})
	if err != nil {
		return nil, err
	}
	var out []eventspkg.Occurrence
	for _, rule := range resp.AlertRules {
		for _, instance := range rule.Alerts {
			ts := time.Unix(max(instance.Since, instance.LastFiredAt), 0).UTC()
			if ts.Before(in.since) {
				continue
			}
			data := map[string]any{"alert_group_id": rule.AlertGroupID, "rule_id": rule.RuleID, "rule": rule.RuleName, "group": rule.AlertGroupName, "state": instance.State, "value": instance.CurrentValue, "threshold": instance.MetricDegradation, "timestamp": ts}
			out = append(out, eventspkg.Occurrence{EventID: fmt.Sprintf("%s:%s:%s:%d", rule.AlertGroupID, rule.RuleID, instance.LabelHash, ts.Unix()), Name: eventspkg.AlertStateChanged, Timestamp: ts, Data: data})
		}
	}
	return out, nil
}

func changeOccurrences(ctx context.Context, in eventSourceInput) ([]eventspkg.Occurrence, error) {
	start, end := in.since.Format(time.RFC3339Nano), in.until.Format(time.RFC3339Nano)
	args := change_events.GetChangeEventsArgs{StartTimeISO: start, EndTimeISO: end, ServiceName: stringFilter(in.filters, "service_name"), Env: stringFilter(in.filters, "env"), EventName: stringFilter(in.filters, "event_name")}
	result, _, err := change_events.NewGetChangeEventsHandler(in.client, in.cfg)(ctx, &mcp.CallToolRequest{}, args)
	if err != nil {
		return nil, err
	}
	var body struct {
		ChangeEvents []change_events.TimeSeries `json:"change_events"`
	}
	if err := decodeToolJSON(result, &body); err != nil {
		return nil, err
	}
	var out []eventspkg.Occurrence
	for _, series := range body.ChangeEvents {
		for _, point := range series.Values {
			ts := time.Unix(0, int64(point.Timestamp*float64(time.Second))).UTC()
			data := map[string]any{"metric": series.Metric, "values": []change_events.TimeSeriesPoint{point}}
			for k, v := range series.Metric {
				data[k] = v
			}
			out = append(out, eventspkg.Occurrence{EventID: fmt.Sprintf("%x:%d", changeSeriesID(series.Metric), ts.UnixNano()), Name: eventspkg.ChangeEventCreated, Timestamp: ts, Data: data})
		}
	}
	return out, nil
}

func changeSeriesID(metric map[string]string) [sha256.Size]byte {
	b, _ := json.Marshal(metric)
	return sha256.Sum256(b)
}

func exceptionOccurrences(ctx context.Context, in eventSourceInput) ([]eventspkg.Occurrence, error) {
	start := in.since.Truncate(time.Second).Add(-time.Second).Format(time.RFC3339Nano)
	args := traces.GetExceptionsArgs{StartTimeISO: &start, EndTimeISO: in.until.Format(time.RFC3339Nano), ServiceName: stringFilter(in.filters, "service_name"), Env: stringFilter(in.filters, "env"), Limit: 100}
	result, _, err := traces.NewGetExceptionsHandler(in.client, in.cfg)(ctx, &mcp.CallToolRequest{}, args)
	if err != nil {
		return nil, err
	}
	var body struct {
		Exceptions []map[string]any `json:"exceptions"`
	}
	if err := decodeToolJSON(result, &body); err != nil {
		return nil, err
	}
	var out []eventspkg.Occurrence
	for _, row := range body.Exceptions {
		ts, err := time.Parse(time.RFC3339Nano, fmt.Sprint(row["first_seen"]))
		if err != nil || ts.Before(in.since) {
			continue
		}
		out = append(out, eventspkg.Occurrence{EventID: fmt.Sprint(row["exception_id"]), Name: eventspkg.ExceptionNewFingerprint, Timestamp: ts, Data: row})
	}
	return out, nil
}

func decodeToolJSON(result *mcp.CallToolResult, dst any) error {
	if result == nil || result.IsError || len(result.Content) == 0 {
		return fmt.Errorf("event source returned no usable data")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return fmt.Errorf("event source returned non-text data")
	}
	return json.Unmarshal([]byte(text.Text), dst)
}

func stringFilter(filters map[string]any, key string) string {
	value, _ := filters[key].(string)
	return value
}
