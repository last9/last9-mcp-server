package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	sessionDefaultLookback = 1440
	sessionSpanLimit       = 5000
	timelineMaxEvents      = 300
	slowRequestMs          = 1000
)

type GetRUMSessionArgs struct {
	App             string  `json:"app" jsonschema:"(Required) RUM application name, exactly as list_rum_applications returns it"`
	SessionID       string  `json:"session_id" jsonschema:"(Required) Session id from search_rum_sessions or get_rum_errors"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes to look back from now (default: 1440, minimum: 1, maximum: 10080). Ignored when start_time_iso is set."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start of the window, RFC3339 (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End of the window, RFC3339; defaults to now"`
}

type timelineEvent struct {
	Time       string   `json:"time"`
	Type       string   `json:"type"`
	Name       string   `json:"name"`
	Route      string   `json:"route,omitempty"`
	DurationMs *float64 `json:"duration_ms,omitempty"`
	Status     string   `json:"status,omitempty"`
	Detail     string   `json:"detail,omitempty"`
	TraceID    string   `json:"trace_id,omitempty"`
	ViewID     string   `json:"view_id,omitempty"`
}

type sessionCounts struct {
	Views        int `json:"views"`
	Errors       int `json:"errors"`
	Requests     int `json:"requests"`
	FailedOrSlow int `json:"failed_or_slow_requests"`
	Interactions int `json:"interactions"`
	LongTasks    int `json:"long_tasks"`
}

var sessionLabels = map[string]string{
	"Timestamp": "ts", "SpanName": "name", "SpanKind": "kind", "Duration": "duration", "TraceId": "trace", "StatusCode": "status",
	fieldView: "view", fieldRoute: "route", fieldScreen: "screen",
	"attributes['exception.type']": "exc_type", "attributes['exception.message']": "exc_message",
	"attributes['http.status_code']": "http_status", "attributes['user.id']": "user_id", "attributes['user.email']": "user_email",
	"resources['browser.name']": "browser", "resources['os.name']": "os", "resources['enduser.geo.country']": "country",
	fieldVersion: "version", fieldServiceVersion: "svc_version",
	"resources['device.type']": "device", "resources['device.model.name']": "device_model",
	fieldErrorFP: "fingerprint", fieldStartType: "start_type", fieldStartDuration: "start_dur",
	fieldViewTTID: "ttid", fieldViewTTFD: "ttfd", fieldErrorType: "error_type", fieldANRDurationMs: "anr_dur",
}

func NewGetRUMSessionHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMSessionArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRUMSessionArgs) (*mcp.CallToolResult, any, error) {
		if err := requireApp(args.App); err != nil {
			return nil, nil, err
		}
		if strings.TrimSpace(args.SessionID) == "" {
			return nil, nil, fmt.Errorf("session_id is required: take one from search_rum_sessions or get_rum_errors")
		}
		w, err := resolveWindow(windowArgs{startISO: args.StartTimeISO, endISO: args.EndTimeISO, lookbackMinutes: args.LookbackMinutes, defaultLookback: sessionDefaultLookback})
		if err != nil {
			return nil, nil, err
		}
		url := deeplink.NewBuilderForConfig(cfg).BuildRUMLink(w.fromMs(), w.toMs(), deeplink.RUMLinkParams{App: args.App, Tab: "sessions", SessionID: args.SessionID})
		labels := map[string]any{}
		for field, alias := range sessionLabels {
			labels[field] = alias
		}
		for _, v := range vitals {
			labels[v.valueField()] = "v_" + v.key
		}
		rows, err := newQuerier(client, cfg).run(ctx, w,
			filterStage(scope(args.App, "", eq(fieldSession, args.SessionID))),
			map[string]any{"type": "select", "labels": labels, "limit": sessionSpanLimit})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read RUM session: %w", err)
		}
		spans, err := selectedRows(rows)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to read RUM session: %w", err)
		}
		if len(spans) == 0 {
			return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(
				"No spans for session %q of app %q between %s and %s. Widen the window or check the id with search_rum_sessions.", args.SessionID, args.App, iso(w.start), iso(w.end))}}}, nil, nil
		}
		out := buildSession(spans)
		out["session_id"], out["app"], out["url"] = args.SessionID, args.App, url
		if len(spans) == sessionSpanLimit {
			out["_warnings"] = []string{fmt.Sprintf("read the session's latest %d spans only; narrow the window to see earlier activity", sessionSpanLimit)}
		}
		body, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(url), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

// buildSession keeps views, errors, failed or slow requests and vitals on
// the timeline; every other span only adds to a count.
func buildSession(spans []map[string]any) map[string]any {
	sort.SliceStable(spans, func(i, j int) bool {
		ti, tj := spanTime(spans[i]), spanTime(spans[j])
		if ti.IsZero() != tj.IsZero() {
			return !ti.IsZero()
		}
		return ti.Before(tj)
	})
	counts := sessionCounts{}
	views := map[string]bool{}
	events := []timelineEvent{}
	who := map[string]string{}
	var first, last time.Time
	for _, s := range spans {
		for _, k := range []string{"user_id", "user_email", "browser", "os", "device", "country", "version"} {
			val := str(s, k)
			if val == "" && k == "device" {
				val = str(s, "device_model")
			}
			if val == "" && k == "version" {
				val = str(s, "svc_version")
			}
			if who[k] == "" && val != "" {
				who[k] = val
			}
		}
		if v := str(s, "view"); v != "" {
			views[v] = true
		}
		ts := spanTime(s)
		if !ts.IsZero() {
			if first.IsZero() || ts.Before(first) {
				first = ts
			}
			if last.IsZero() || ts.After(last) {
				last = ts
			}
		}
		name := str(s, "name")
		timeStr := ""
		if !ts.IsZero() {
			timeStr = iso(ts)
		}
		ev := timelineEvent{Time: timeStr, Name: name, Route: templateRoute(firstNonEmpty(str(s, "route"), str(s, "screen"))), ViewID: str(s, "view")}
		durMs, hasDur := num(s, "duration")
		durMs /= 1e6
		isClient := str(s, "kind") == "SPAN_KIND_CLIENT"
		if isClient {
			counts.Requests++
			if str(s, "status") == "STATUS_CODE_ERROR" || durMs >= slowRequestMs {
				counts.FailedOrSlow++
			}
		}
		switch {
		case str(s, "fingerprint") != "":
			counts.Errors++
			ev.Type, ev.Status, ev.Detail, ev.TraceID = "error", str(s, "exc_type"), str(s, "exc_message"), str(s, "trace")
		case isClient:
			failed := str(s, "status") == "STATUS_CODE_ERROR"
			if !failed && durMs < slowRequestMs {
				continue
			}
			ev.Type, ev.Status, ev.TraceID = "request", str(s, "http_status"), str(s, "trace")
		case name == "View":
			ev.Type = "view"
			if ttid, ok := num(s, "ttid"); ok {
				ev.Detail = fmt.Sprintf("ttid %v ms", round(ttid, 0))
			}
		case name == "AppStart":
			ev.Type = "app_start"
			if st := str(s, "start_type"); st != "" {
				ev.Detail = st + " start"
			}
			if sd, ok := num(s, "start_dur"); ok {
				durMs, hasDur = sd, true
			}
		case str(s, "status") == "STATUS_CODE_ERROR":
			counts.Errors++
			ev.Type, ev.Status, ev.TraceID = "error", firstNonEmpty(str(s, "exc_type"), str(s, "error_type"), name), str(s, "trace")
			if msg := str(s, "exc_message"); msg != "" {
				ev.Detail = msg
			} else if anrMs, ok := num(s, "anr_dur"); ok {
				ev.Detail = fmt.Sprintf("ANR %v ms", round(anrMs, 0))
			}
		case strings.HasPrefix(name, "Web Vital - "):
			ev.Type = "vital"
			if v, ok := vitalBySpan(name); ok {
				if value, ok := num(s, "v_"+v.key); ok {
					ev.Detail = fmt.Sprintf("%s %v %s (%s)", v.key, round(value, v.places()), v.unit, v.rate(value))
				}
			}
			hasDur = false
		case strings.HasPrefix(name, "interaction:"):
			counts.Interactions++
			continue
		case name == "Long Task":
			counts.LongTasks++
			continue
		default:
			continue
		}
		if hasDur {
			d := round(durMs, 1)
			ev.DurationMs = &d
		}
		events = append(events, ev)
	}
	counts.Views = len(views)
	firstStr, lastStr, durSec := "", "", 0.0
	if !first.IsZero() {
		firstStr, lastStr = iso(first), iso(last)
		durSec = round(last.Sub(first).Seconds(), 1)
	}
	out := map[string]any{
		"user": who, "first_seen": firstStr, "last_seen": lastStr, "duration_seconds": durSec,
		"counts": counts, "timeline": events,
	}
	if len(events) > timelineMaxEvents {
		out["timeline"] = events[len(events)-timelineMaxEvents:]
		out["timeline_omitted"] = len(events) - timelineMaxEvents
	}
	return out
}

func spanTime(m map[string]any) time.Time {
	switch v := m["ts"].(type) {
	case string:
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
			return time.UnixMilli(int64(f * 1000)).UTC()
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			return time.UnixMilli(int64(v * 1000)).UTC()
		}
	}
	return time.Time{}
}
