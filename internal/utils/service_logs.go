package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
)

// LogsPipelineSchemaHint teaches the model how to fix a rejected pipeline instead
// of leaving it to guess from a bare status code.
const LogsPipelineSchemaHint = `Pipeline stage schema: every stage needs "type" (filter | parse | aggregate | window_aggregate). filter: {"type":"filter","query":{"$and":[{"$eq":["ServiceName","svc"]},{"$containsWords":["Body","text"]}]}}. Field names are exact: ServiceName (not service_name), Body, SeverityText; attributes['name'] / resources['name'] for others. Body-derived JSON fields need a parse stage first. $regex and regexp parse patterns are RE2 (no lookaround or backreferences). To get exact field names + required parse stages for your scope, call get_log_attributes_for_pipeline with your filter stages.`

// MakeLogsJSONQueryAPI posts a raw log JSON pipeline to the query_range API with the given time range.
func MakeLogsJSONQueryAPI(ctx context.Context, client *http.Client, cfg models.Config, pipeline any, startMs, endMs int64, limit int, index string) (*http.Response, error) {
	// Basic validation
	if client == nil {
		return nil, errors.New("http client cannot be nil")
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		return nil, errors.New("API base URL cannot be empty")
	}
	if strings.TrimSpace(cfg.TokenManager.GetAccessToken(ctx)) == "" {
		return nil, errors.New("access token cannot be empty")
	}

	// Build URL
	logsURL := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointLogsQueryRange)
	queryParams := url.Values{}
	queryParams.Add("direction", "backward")
	queryParams.Add("start", fmt.Sprintf("%d", startMs/1000)) // seconds
	queryParams.Add("end", fmt.Sprintf("%d", endMs/1000))     // seconds
	queryParams.Add("region", cfg.Region)
	if limit > 0 {
		queryParams.Add("limit", fmt.Sprintf("%d", limit))
	}
	normalizedIndex, err := NormalizeLogIndex(index)
	if err != nil {
		return nil, err
	}
	if normalizedIndex != "" {
		queryParams.Add("index", normalizedIndex)
	}
	fullURL := fmt.Sprintf("%s?%s", logsURL, queryParams.Encode())

	// Build body
	body := map[string]any{
		"pipeline": pipeline,
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pipeline: %w", err)
	}

	// Create request
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Headers
	setServiceLogsHeaders(req, cfg.TokenManager.GetAccessToken(ctx))
	setDeadlineHeader(req)

	// Execute
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}

	return resp, nil
}

func setDeadlineHeader(req *http.Request) {
	deadline, ok := req.Context().Deadline()
	if !ok {
		return
	}
	remaining := time.Until(deadline).Milliseconds()
	if remaining < 0 {
		remaining = 0
	}
	req.Header.Set(constants.HeaderXLast9Deadline, strconv.FormatInt(remaining, 10))
}

// setServiceLogsHeaders sets the required HTTP headers
func setServiceLogsHeaders(req *http.Request, accessToken string) {
	bearerToken := constants.BearerPrefix + accessToken
	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, bearerToken)
}
