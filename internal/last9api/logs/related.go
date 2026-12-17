package logs

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const pathRelatedLogs = "/logs/related"

type GetRelatedLogsInput struct {
	TimestampNS       string
	Service           string
	ResourceFilters   map[string]string
	AttributeFilters  map[string]string
	TraceID           string
	FallbackToService bool
	Before            int
	After             int
	MaxWindowSeconds  int
	Index             string
}

type relatedRequest struct {
	TimestampNS       string        `json:"timestamp_ns"`
	Mode              string        `json:"mode"`
	Scope             *relatedScope `json:"scope,omitempty"`
	TraceID           string        `json:"trace_id,omitempty"`
	FallbackToService bool          `json:"fallback_to_service,omitempty"`
	Before            int           `json:"before"`
	After             int           `json:"after"`
	MaxWindowSeconds  int           `json:"max_window_seconds"`
	Index             string        `json:"index,omitempty"`
	Region            string        `json:"region"`
}

type relatedScope struct {
	Service          string            `json:"service,omitempty"`
	ResourceFilters  map[string]string `json:"resource_filters,omitempty"`
	AttributeFilters map[string]string `json:"attribute_filters,omitempty"`
}

type RelatedLogStream struct {
	Stream map[string]string `json:"stream"`
	Values [][]string        `json:"values"`
}

type RelatedLogsStats struct {
	Partial               bool     `json:"partial"`
	BeforeWindowExhausted bool     `json:"before_window_exhausted"`
	AfterWindowExhausted  bool     `json:"after_window_exhausted"`
	BeforeFailedChunks    int      `json:"before_failed_chunks"`
	AfterFailedChunks     int      `json:"after_failed_chunks"`
	FellBackToService     bool     `json:"fell_back_to_service"`
	Errors                []string `json:"errors"`
}

type GetRelatedLogsResponse struct {
	Before []RelatedLogStream `json:"before"`
	After  []RelatedLogStream `json:"after"`
	Stats  RelatedLogsStats   `json:"stats"`
}

// GetRelatedLogs calls POST /logs/related.
func GetRelatedLogs(ctx context.Context, c *last9api.Client, in GetRelatedLogsInput) (GetRelatedLogsResponse, error) {
	mode := "scope"
	scope := &relatedScope{Service: in.Service, ResourceFilters: in.ResourceFilters, AttributeFilters: in.AttributeFilters}
	if in.TraceID != "" {
		mode = "trace_id"
		scope = nil
		if in.Service != "" {
			scope = &relatedScope{Service: in.Service}
		}
	}
	body := relatedRequest{
		TimestampNS: in.TimestampNS, Mode: mode, Scope: scope,
		TraceID: in.TraceID, FallbackToService: in.FallbackToService,
		Before: in.Before, After: in.After, MaxWindowSeconds: in.MaxWindowSeconds, Index: in.Index,
		Region: c.Region(),
	}
	var wire struct {
		Before *[]RelatedLogStream `json:"before"`
		After  *[]RelatedLogStream `json:"after"`
		Stats  *RelatedLogsStats   `json:"stats"`
	}
	err := c.Do(ctx, "related logs", last9api.Request{Method: http.MethodPost, Path: pathRelatedLogs, Body: body}, &wire, last9api.WithRequiredBody())
	if err == nil {
		if wire.Before == nil {
			return GetRelatedLogsResponse{}, errors.New("related logs: response is missing before")
		}
		if wire.After == nil {
			return GetRelatedLogsResponse{}, errors.New("related logs: response is missing after")
		}
		if wire.Stats == nil {
			return GetRelatedLogsResponse{}, errors.New("related logs: response is missing stats")
		}
		return GetRelatedLogsResponse{Before: *wire.Before, After: *wire.After, Stats: *wire.Stats}, nil
	}
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		return GetRelatedLogsResponse{}, fmt.Errorf("related logs: endpoint is not available on this backend; ask a Last9 admin to upgrade the deployment")
	}
	return GetRelatedLogsResponse{}, err
}
