package changeimpact

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/change_events"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type AnalyzeChangeImpactArgs struct {
	ChangeEvent     *change_events.TimeSeries `json:"change_event,omitempty" jsonschema:"Unchanged get_change_events row. Uses service_name (legacy service), deployment_environment and earliest timestamp. Excludes service and timestamp."`
	Service         string                    `json:"service,omitempty" jsonschema:"Required with timestamp unless using change_event"`
	Timestamp       string                    `json:"timestamp,omitempty" jsonschema:"Required with service unless using change_event. RFC3339 or Unix seconds string."`
	Env             string                    `json:"env,omitempty" jsonschema:"Exact environment, default event environment or all"`
	BaselineMinutes int                       `json:"baseline_minutes,omitempty" jsonschema:"Baseline minutes (default 60, clamped 30–120)"`
	AfterMinutes    int                       `json:"after_minutes,omitempty" jsonschema:"Minutes after change (default baseline_minutes, clamped 30–120 and capped at now)"`
}

func NewAnalyzeChangeImpactHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, AnalyzeChangeImpactArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args AnalyzeChangeImpactArgs) (*mcp.CallToolResult, any, error) {
		req, err := requestFromArgs(args)
		if err != nil {
			return nil, nil, err
		}
		report := Analyze(ctx, client, cfg, req)
		payload, err := json.Marshal(report)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal change impact report: %w", err)
		}
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(report.DashboardURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
		}, nil, nil
	}
}

func requestFromArgs(args AnalyzeChangeImpactArgs) (Request, error) {
	service := strings.TrimSpace(args.Service)
	timestamp := strings.TrimSpace(args.Timestamp)
	req := Request{
		Env:             strings.TrimSpace(args.Env),
		BaselineMinutes: args.BaselineMinutes,
		AfterMinutes:    args.AfterMinutes,
	}

	if args.ChangeEvent != nil {
		if service != "" || timestamp != "" {
			return Request{}, fmt.Errorf("pass change_event or service and timestamp, not both")
		}
		event := args.ChangeEvent
		req.Service = strings.TrimSpace(event.Metric["service_name"])
		if req.Service == "" {
			req.Service = strings.TrimSpace(event.Metric["service"])
		}
		if req.Service == "" {
			return Request{}, fmt.Errorf("change_event has no metric.service_name or metric.service; pass service and timestamp instead")
		}
		if len(event.Values) == 0 {
			return Request{}, fmt.Errorf("change_event has no values, so its time is unknown; pass service and timestamp instead")
		}
		earliest := event.Values[0].Timestamp
		for _, p := range event.Values[1:] {
			earliest = min(earliest, p.Timestamp)
		}
		req.Change = time.Unix(int64(earliest), 0).UTC()
		if req.Env == "" {
			req.Env = strings.TrimSpace(event.Metric["deployment_environment"])
		}
		req.ChangeSummary = strings.TrimSpace(event.Summary)
		if req.ChangeSummary == "" {
			req.ChangeSummary = change_events.ExtractSummary(event.Metric)
		}
		req.ChangeComment = strings.TrimSpace(event.ChangeComment)
		if req.ChangeComment == "" {
			req.ChangeComment = change_events.ExtractChangeComment(event.Metric)
		}
		return req, nil
	}

	if service == "" {
		return Request{}, fmt.Errorf("analyze_change_impact needs change_event or service and timestamp")
	}
	if timestamp == "" {
		return Request{}, fmt.Errorf("timestamp is required with service")
	}
	change, err := parseChangeTimestamp(timestamp)
	if err != nil {
		return Request{}, err
	}
	req.Service = service
	req.Change = change
	return req, nil
}

// Above this a digit-only timestamp is milliseconds or finer, not seconds.
const maxUnixSeconds = 1e11

func parseChangeTimestamp(value string) (time.Time, error) {
	if secs, err := strconv.ParseInt(value, 10, 64); err == nil {
		if secs <= 0 || secs >= maxUnixSeconds {
			return time.Time{}, fmt.Errorf("timestamp %q looks like milliseconds or is out of range; pass unix seconds or RFC3339", value)
		}
		return time.Unix(secs, 0).UTC(), nil
	}
	t, err := utils.ParseToolTimestamp(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("timestamp: %w", err)
	}
	return t, nil
}
