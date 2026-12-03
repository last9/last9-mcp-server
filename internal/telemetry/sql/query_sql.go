package sql

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultQuerySQLLimit     = 200
	maxQuerySQLLimit         = 1000
	maxQuerySQLResponseBytes = 10 << 20
	maxConcurrentQuerySQL    = 3
)

var querySQLSlots = make(chan struct{}, maxConcurrentQuerySQL)

type QuerySQLArgs struct {
	SQL          string `json:"sql" jsonschema:"(Required) Single read-only ClickHouse SELECT over the logical logs or spans table"`
	StartTimeISO string `json:"start_time_iso" jsonschema:"(Required) Inclusive RFC3339 start bound; normalized to UTC"`
	EndTimeISO   string `json:"end_time_iso" jsonschema:"(Required) Exclusive RFC3339 end bound; normalized to UTC"`
	Limit        *int   `json:"limit,omitempty" jsonschema:"Maximum returned rows (default: 200, minimum: 1, maximum: 1000)"`
	Region       string `json:"region,omitempty" jsonschema:"Optional region override; defaults to the configured datasource region"`
}

type querySQLRequest struct {
	SQL          string `json:"sql"`
	StartTimeISO string `json:"start_time_iso"`
	EndTimeISO   string `json:"end_time_iso"`
	Limit        int    `json:"limit"`
}

func NewQuerySQLHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, QuerySQLArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args QuerySQLArgs) (*mcp.CallToolResult, any, error) {
		request, region, err := validateQuerySQLArgs(args, cfg.Region)
		if err != nil {
			return nil, nil, err
		}

		select {
		case querySQLSlots <- struct{}{}:
			defer func() { <-querySQLSlots }()
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("query_sql is busy: %d concurrent query_sql calls were already running and none finished before this call's deadline: %w", maxConcurrentQuerySQL, ctx.Err())
		}

		body, status, err := executeQuerySQL(ctx, client, cfg, region, request)
		if err != nil {
			if errors.Is(err, errQuerySQLResponseTooLarge) {
				return utils.ToolErrorResult("SQL query response exceeded the 10 MiB safety limit. Reduce the time window, row limit, or selected columns."), nil, nil
			}
			return nil, nil, err
		}
		if status < http.StatusOK || status >= http.StatusMultipleChoices {
			return querySQLUpstreamError(status, body), nil, nil
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func validateQuerySQLArgs(args QuerySQLArgs, defaultRegion string) (querySQLRequest, string, error) {
	if strings.TrimSpace(args.SQL) == "" {
		return querySQLRequest{}, "", errors.New("sql is required")
	}
	start, err := parseRequiredRFC3339("start_time_iso", args.StartTimeISO)
	if err != nil {
		return querySQLRequest{}, "", err
	}
	end, err := parseRequiredRFC3339("end_time_iso", args.EndTimeISO)
	if err != nil {
		return querySQLRequest{}, "", err
	}
	if !end.After(start) {
		return querySQLRequest{}, "", errors.New("end_time_iso must be after start_time_iso")
	}
	if args.Limit != nil && (*args.Limit < 1 || *args.Limit > maxQuerySQLLimit) {
		return querySQLRequest{}, "", fmt.Errorf("limit must be between 1 and %d", maxQuerySQLLimit)
	}
	limit := defaultQuerySQLLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	region := strings.TrimSpace(args.Region)
	if region == "" {
		region = defaultRegion
	}
	return querySQLRequest{
		SQL:          strings.TrimSpace(args.SQL),
		StartTimeISO: start.Format(time.RFC3339Nano),
		EndTimeISO:   end.Format(time.RFC3339Nano),
		Limit:        limit,
	}, region, nil
}

func parseRequiredRFC3339(name, value string) (time.Time, error) {
	if strings.TrimSpace(value) == "" {
		return time.Time{}, fmt.Errorf("%s is required", name)
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be RFC3339: %w", name, err)
	}
	return parsed.UTC(), nil
}

var errQuerySQLResponseTooLarge = errors.New("SQL query response too large")

func executeQuerySQL(ctx context.Context, client *http.Client, cfg models.Config, region string, input querySQLRequest) ([]byte, int, error) {
	if client == nil {
		return nil, 0, errors.New("http client cannot be nil")
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		return nil, 0, errors.New("API base URL cannot be empty")
	}
	body, err := json.Marshal(input)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal SQL query: %w", err)
	}
	endpoint, err := url.Parse(cfg.APIBaseURL + constants.EndpointTelemetrySQLQuery)
	if err != nil {
		return nil, 0, fmt.Errorf("parse SQL query URL: %w", err)
	}
	query := endpoint.Query()
	query.Set("region", region)
	endpoint.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("create SQL query request: %w", err)
	}
	token := strings.TrimSpace(cfg.TokenManager.GetAccessToken(ctx))
	if token == "" {
		return nil, 0, errors.New("access token cannot be empty")
	}
	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+token)

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("SQL query request: %w", err)
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxQuerySQLResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("read SQL query response: %w", err)
	}
	if len(responseBody) > maxQuerySQLResponseBytes {
		return nil, 0, errQuerySQLResponseTooLarge
	}
	return responseBody, resp.StatusCode, nil
}

func querySQLUpstreamError(status int, body []byte) *mcp.CallToolResult {
	message := "SQL query failed upstream. Retry later or narrow the query."
	switch status {
	case http.StatusBadRequest:
		message = "SQL query was rejected. Check ClickHouse syntax, use only the logical logs or spans table, and remove SETTINGS, FORMAT, or multiple statements."
	case http.StatusNotFound:
		message = "SQL querying is not enabled for this organization. Use get_logs or get_traces instead."
	case http.StatusRequestTimeout:
		message = "SQL query exceeded its time budget. Reduce the time window or simplify the query."
	case http.StatusUnprocessableEntity:
		message = "SQL query could not be executed within its budget. Reduce the time window, row limit, or query complexity."
	}
	if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
		var envelope struct {
			Error string `json:"error"`
		}
		if len(body) <= 4<<10 && json.Unmarshal(body, &envelope) == nil {
			if detail := utils.SanitizeUpstreamBody(envelope.Error); detail != "" {
				message += " Upstream response: " + detail
			}
		}
	}
	return utils.ToolErrorResult(message)
}
