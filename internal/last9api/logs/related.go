package logs

import (
	"context"
	"encoding/json"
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
	TimestampNS       string            `json:"timestamp_ns"`
	Service           string            `json:"service,omitempty"`
	ResourceFilters   map[string]string `json:"resource_filters,omitempty"`
	AttributeFilters  map[string]string `json:"attribute_filters,omitempty"`
	TraceID           string            `json:"trace_id,omitempty"`
	FallbackToService bool              `json:"fallback_to_service,omitempty"`
	Before            int               `json:"before"`
	After             int               `json:"after"`
	MaxWindowSeconds  int               `json:"max_window_seconds"`
	Index             string            `json:"index,omitempty"`
	Region            string            `json:"region"`
}

type GetRelatedLogsResponse struct {
	Before                []json.RawMessage `json:"before"`
	After                 []json.RawMessage `json:"after"`
	Partial               bool              `json:"partial"`
	BeforeWindowExhausted bool              `json:"before_window_exhausted"`
	AfterWindowExhausted  bool              `json:"after_window_exhausted"`
	BeforeFailedChunks    int               `json:"before_failed_chunks"`
	AfterFailedChunks     int               `json:"after_failed_chunks"`
	FellBackToService     bool              `json:"fell_back_to_service"`
	Errors                []string          `json:"errors"`
}

// GetRelatedLogs calls POST /logs/related.
func GetRelatedLogs(ctx context.Context, c *last9api.Client, in GetRelatedLogsInput) (GetRelatedLogsResponse, error) {
	body := relatedRequest{
		TimestampNS: in.TimestampNS, Service: in.Service, ResourceFilters: in.ResourceFilters,
		AttributeFilters: in.AttributeFilters, TraceID: in.TraceID, FallbackToService: in.FallbackToService,
		Before: in.Before, After: in.After, MaxWindowSeconds: in.MaxWindowSeconds, Index: in.Index,
		Region: c.Region(),
	}
	var out GetRelatedLogsResponse
	err := c.Do(ctx, "related logs", last9api.Request{Method: http.MethodPost, Path: pathRelatedLogs, Body: body}, &out)
	if err == nil {
		return out, nil
	}
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		return GetRelatedLogsResponse{}, fmt.Errorf("related logs: endpoint is not available on this backend; ask a Last9 admin to upgrade the deployment")
	}
	return GetRelatedLogsResponse{}, err
}
