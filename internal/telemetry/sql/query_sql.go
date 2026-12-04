package sql

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"last9-mcp/internal/last9api"
	apisql "last9-mcp/internal/last9api/sql"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultQuerySQLLimit  = 200
	maxQuerySQLLimit      = 1000
	maxConcurrentQuerySQL = 3
)

var querySQLSlots = make(chan struct{}, maxConcurrentQuerySQL)

type QuerySQLArgs struct {
	SQL          string `json:"sql" jsonschema:"(Required) Single read-only ClickHouse SELECT over the logical logs or spans table"`
	StartTimeISO string `json:"start_time_iso" jsonschema:"(Required) Inclusive RFC3339 start bound; normalized to UTC"`
	EndTimeISO   string `json:"end_time_iso" jsonschema:"(Required) Exclusive RFC3339 end bound; normalized to UTC"`
	Limit        *int   `json:"limit,omitempty" jsonschema:"Maximum returned rows (default: 200, minimum: 1, maximum: 1000)"`
	Region       string `json:"region,omitempty" jsonschema:"Optional region override; defaults to the configured datasource region"`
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

		requestCfg := cfg
		requestCfg.Region = region
		body, err := apisql.QuerySQL(ctx, last9api.NewClient(client, requestCfg), request)
		var tooLarge *last9api.ResponseTooLargeError
		var upstream *utils.UpstreamHTTPError
		switch {
		case errors.As(err, &tooLarge):
			return utils.ToolErrorResult("SQL query response exceeded the 10 MiB safety limit. Reduce the time window, row limit, or selected columns."), nil, nil
		case errors.As(err, &upstream):
			return querySQLUpstreamError(upstream), nil, nil
		case err != nil:
			return nil, nil, err
		}

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func validateQuerySQLArgs(args QuerySQLArgs, defaultRegion string) (apisql.QuerySQLInput, string, error) {
	if strings.TrimSpace(args.SQL) == "" {
		return apisql.QuerySQLInput{}, "", errors.New("sql is required")
	}
	start, err := parseRequiredRFC3339("start_time_iso", args.StartTimeISO)
	if err != nil {
		return apisql.QuerySQLInput{}, "", err
	}
	end, err := parseRequiredRFC3339("end_time_iso", args.EndTimeISO)
	if err != nil {
		return apisql.QuerySQLInput{}, "", err
	}
	if !end.After(start) {
		return apisql.QuerySQLInput{}, "", errors.New("end_time_iso must be after start_time_iso")
	}
	if args.Limit != nil && (*args.Limit < 1 || *args.Limit > maxQuerySQLLimit) {
		return apisql.QuerySQLInput{}, "", fmt.Errorf("limit must be between 1 and %d", maxQuerySQLLimit)
	}
	limit := defaultQuerySQLLimit
	if args.Limit != nil {
		limit = *args.Limit
	}
	region := strings.TrimSpace(args.Region)
	if region == "" {
		region = defaultRegion
	}
	return apisql.QuerySQLInput{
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

func querySQLUpstreamError(upstream *utils.UpstreamHTTPError) *mcp.CallToolResult {
	message := "SQL query failed upstream. Retry later or narrow the query."
	switch upstream.StatusCode {
	case http.StatusBadRequest:
		message = "SQL query was rejected. Check ClickHouse syntax, use only the logical logs or spans table, and remove SETTINGS, FORMAT, or multiple statements."
	case http.StatusNotFound:
		message = "SQL querying is not enabled for this organization. Use get_logs or get_traces instead."
	case http.StatusRequestTimeout:
		message = "SQL query exceeded its time budget. Reduce the time window or simplify the query."
	case http.StatusUnprocessableEntity:
		message = "SQL query could not be executed within its budget. Reduce the time window, row limit, or query complexity."
	}
	if upstream.StatusCode == http.StatusBadRequest || upstream.StatusCode == http.StatusUnprocessableEntity {
		if detail := validationDetail(upstream.Body); detail != "" {
			message += " Upstream response: " + detail
		}
	}
	return utils.ToolErrorResult(message)
}

// The shared client hands over the body already sanitized and truncated, so a long
// error no longer parses as JSON; relay that bounded text rather than nothing.
func validationDetail(body string) string {
	var envelope struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(body), &envelope) == nil {
		return utils.SanitizeUpstreamBody(envelope.Error)
	}
	return body
}
