package alerts

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"last9-mcp/internal/last9api"
)

const pathMonitorHistory = "/alerts/monitor/history"

const opMonitorHistory = "alerts monitor history"

type GetMonitorHistoryInput struct {
	StartTime, EndTime, Step int64
	RuleID, AlertGroupID     string
	RuleName, AlertGroupName string
	LabelFilters, State      string
}

type MonitorHistoryDatapoint struct {
	Timestamp int64 `json:"timestamp"`
	IsFiring  int   `json:"is_firing"`
}

type GetMonitorHistoryResponse struct {
	StartTime int64                                `json:"start_time"`
	EndTime   int64                                `json:"end_time"`
	Step      int64                                `json:"step"`
	Rules     map[string][]MonitorHistoryDatapoint `json:"rules"`
}

func (in GetMonitorHistoryInput) query() url.Values {
	q := url.Values{}
	q.Set("start_time", strconv.FormatInt(in.StartTime, 10))
	q.Set("end_time", strconv.FormatInt(in.EndTime, 10))
	q.Set("step", strconv.FormatInt(in.Step, 10))
	for key, value := range map[string]string{
		"rule_id":          in.RuleID,
		"alert_group_id":   in.AlertGroupID,
		"rule_name":        in.RuleName,
		"alert_group_name": in.AlertGroupName,
		"label_filters":    in.LabelFilters,
		"state":            in.State,
	} {
		if value != "" {
			q.Set(key, value)
		}
	}
	return q
}

// GetMonitorHistory calls GET /alerts/monitor/history.
func GetMonitorHistory(ctx context.Context, c *last9api.Client, in GetMonitorHistoryInput) (GetMonitorHistoryResponse, error) {
	// Callers read an absent rule as not firing, so a reply without rules must fail.
	var wire struct {
		StartTime int64                                 `json:"start_time"`
		EndTime   int64                                 `json:"end_time"`
		Step      int64                                 `json:"step"`
		Rules     *map[string][]MonitorHistoryDatapoint `json:"rules"`
	}
	err := c.Do(ctx, opMonitorHistory, last9api.Request{Method: http.MethodGet, Path: pathMonitorHistory}, &wire,
		last9api.WithQuery(in.query()), last9api.WithRequiredBody())
	if err != nil {
		return GetMonitorHistoryResponse{}, err
	}
	if wire.Rules == nil {
		return GetMonitorHistoryResponse{}, fmt.Errorf("%s: response has no rules", opMonitorHistory)
	}
	return GetMonitorHistoryResponse{
		StartTime: wire.StartTime,
		EndTime:   wire.EndTime,
		Step:      wire.Step,
		Rules:     *wire.Rules,
	}, nil
}
