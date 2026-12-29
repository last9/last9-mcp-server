package traces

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
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/otelids"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	ServiceLookbackMinutesDefault = 60
	TraceIDLookbackMinutesDefault = 4320
	LimitDefault                  = 10
)

// GetServiceTracesArgs defines the input structure for getting traces by service or ID
type GetServiceTracesArgs struct {
	TraceID         string  `json:"trace_id,omitempty" jsonschema:"Specific 32-character hexadecimal OpenTelemetry trace ID."`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Name of service to get traces for"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from now (default: 4320 for trace_id, 60 for service_name, minimum: 1)"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339/ISO8601 format (e.g. 2026-02-09T15:04:05Z). Leave empty to default to now - lookback_minutes."`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339/ISO8601 format (e.g. 2026-02-09T16:04:05Z). Leave empty to default to current time."`
	Limit           float64 `json:"limit,omitempty" jsonschema:"Maximum number of traces to return (optional, default: 10)"`
	Env             string  `json:"env,omitempty" jsonschema:"Environment to filter by. Empty string if environment is unknown."`
	Region          string  `json:"region,omitempty" jsonschema:"Region to query (optional). Defaults to configured region."`
}

// GetTracesQueryParams holds the parsed and validated parameters
type GetTracesQueryParams struct {
	TraceID         string
	ServiceName     string
	LookbackMinutes int
	Region          string
	Limit           int
	Env             string
}

// TraceQueryRequest represents the request structure for trace queries
type TraceQueryRequest struct {
	Pipeline []QueryStep `json:"pipeline"`
}

// QueryStep represents a single step in the trace query
type QueryStep struct {
	Query map[string]interface{} `json:"query"`
	Type  string                 `json:"type"`
}

// TraceData represents structured trace data
type TraceData struct {
	TraceID     string `json:"trace_id"`
	SpanID      string `json:"span_id"`
	SpanKind    string `json:"span_kind"`
	SpanName    string `json:"span_name"`
	ServiceName string `json:"service_name"`
	Duration    int64  `json:"duration"`
	Timestamp   int64  `json:"timestamp"`
	TraceState  string `json:"trace_state"`
	StatusCode  string `json:"status_code"`
	URL         string `json:"url,omitempty"`
}

// TraceQueryResponse represents the structured response
type TraceQueryResponse struct {
	Data    []TraceData `json:"data"`
	Success bool        `json:"success"`
	Message string      `json:"message"`
}

// Field order matches json.Marshal on a map[string]any so output is byte-identical.
type projectedTraceData struct {
	Duration       int64  `json:"duration"`
	ServiceName    string `json:"service_name"`
	SpanID         string `json:"span_id"`
	SpanKind       string `json:"span_kind"`
	SpanName       string `json:"span_name"`
	StatusCode     string `json:"status_code"`
	Timestamp      int64  `json:"timestamp"`
	TimestampLocal string `json:"timestamp_local"`
	TraceID        string `json:"trace_id"`
	TraceState     string `json:"trace_state"`
	URL            string `json:"url,omitempty"`
}

type projectedTraceQueryResponse struct {
	Data    []projectedTraceData `json:"data"`
	L9Time  map[string]any       `json:"l9_time,omitempty"`
	Message string               `json:"message"`
	Success bool                 `json:"success"`
}

func marshalServiceTraceResponse(req *mcp.CallToolRequest, traceResponse TraceQueryResponse) ([]byte, error) {
	_, loc := utils.RequestLocation(req)
	if loc == nil {
		return json.Marshal(traceResponse)
	}
	projected := projectedTraceQueryResponse{
		Message: traceResponse.Message,
		Success: traceResponse.Success,
	}
	if traceResponse.Data != nil {
		projected.Data = make([]projectedTraceData, len(traceResponse.Data))
		var first time.Time
		for i, row := range traceResponse.Data {
			instant := traceInstantInt64(row.Timestamp)
			if i == 0 {
				first = instant
			}
			projected.Data[i] = projectedTraceData{
				Duration:       row.Duration,
				ServiceName:    row.ServiceName,
				SpanID:         row.SpanID,
				SpanKind:       row.SpanKind,
				SpanName:       row.SpanName,
				StatusCode:     row.StatusCode,
				Timestamp:      row.Timestamp,
				TimestampLocal: instant.In(loc).Format(time.RFC3339),
				TraceID:        row.TraceID,
				TraceState:     row.TraceState,
				URL:            row.URL,
			}
		}
		if !first.IsZero() {
			projected.L9Time = utils.TimeProjectionMetadata(req, first)
		}
	}
	return json.Marshal(projected)
}

// TraceDetailsResponse represents the response returned by the dedicated trace details endpoint.
type TraceDetailsResponse struct {
	Traces []TraceDetailsSpan `json:"traces"`
}

// TraceDetailsSpan represents a single span from the dedicated trace details endpoint.
type TraceDetailsSpan struct {
	Timestamp          string                   `json:"Timestamp"`
	TraceID            string                   `json:"TraceId"`
	SpanID             string                   `json:"SpanId"`
	ParentSpanID       string                   `json:"ParentSpanId"`
	TraceState         string                   `json:"TraceState"`
	SpanName           string                   `json:"SpanName"`
	SpanKind           string                   `json:"SpanKind"`
	ServiceName        string                   `json:"ServiceName"`
	ResourceAttributes map[string]string        `json:"ResourceAttributes"`
	Duration           int64                    `json:"Duration"`
	StatusCode         string                   `json:"StatusCode"`
	SpanAttributes     map[string]interface{}   `json:"SpanAttributes,omitempty"`
	Events             []map[string]interface{} `json:"Events,omitempty"`
	Links              []map[string]interface{} `json:"Links,omitempty"`
}

// validateGetServiceTracesArgs validates the input arguments
func validateGetServiceTracesArgs(args GetServiceTracesArgs) error {
	// Exactly one of trace_id or service_name must be provided
	if args.TraceID == "" && args.ServiceName == "" {
		return errors.New("either trace_id or service_name must be provided")
	}

	if args.TraceID != "" && args.ServiceName != "" {
		return errors.New("cannot specify both trace_id and service_name - use only one")
	}

	// Validate lookback only. Limit is optional and forwarded as provided.
	if args.LookbackMinutes != 0 && args.LookbackMinutes < 1 {
		return errors.New("lookback_minutes must be at least 1")
	}

	return nil
}

// parseGetServiceTraceParams extracts and validates parameters from input struct
func parseGetServiceTraceParams(args GetServiceTracesArgs, cfg models.Config) (*GetTracesQueryParams, error) {
	// Validate arguments
	if err := validateGetServiceTracesArgs(args); err != nil {
		return nil, err
	}

	// Parse parameters with defaults
	queryParams := &GetTracesQueryParams{
		TraceID:         args.TraceID,
		ServiceName:     args.ServiceName,
		LookbackMinutes: ServiceLookbackMinutesDefault,
		Region:          cfg.Region,
		Limit:           LimitDefault,
		Env:             args.Env,
	}

	if args.TraceID != "" {
		normalized, err := otelids.NormalizeTraceID(args.TraceID)
		if err != nil {
			return nil, rejectOTelID("get_service_traces", err)
		}
		queryParams.TraceID = normalized
		queryParams.LookbackMinutes = TraceIDLookbackMinutesDefault
	}

	// Override defaults with provided values
	if args.LookbackMinutes != 0 {
		queryParams.LookbackMinutes = int(args.LookbackMinutes)
	}
	if args.Limit >= 1 {
		queryParams.Limit = int(args.Limit)
	}

	return queryParams, nil
}

// buildGetTracesFilters creates the filter conditions for the trace query
func buildGetTracesFilters(params *GetTracesQueryParams) []map[string]interface{} {
	var filters []map[string]interface{}

	// Filter by trace ID if provided
	if params.TraceID != "" {
		filters = append(filters, map[string]interface{}{
			"$eq": []interface{}{"TraceId", params.TraceID},
		})
	}

	// Filter by service name if provided
	if params.ServiceName != "" {
		filters = append(filters, map[string]interface{}{
			"$eq": []interface{}{"ServiceName", params.ServiceName},
		})
	}

	// Add environment filter if provided
	if params.Env != "" {
		filters = append(filters, map[string]interface{}{
			"$eq": []interface{}{"resources['deployment.environment']", params.Env},
		})
	}

	return filters
}

// buildGetTracesRequestURL constructs the API endpoint URL with query parameters
func buildGetTracesRequestURL(cfg models.Config, params *GetTracesQueryParams, startTime, endTime int64) (*url.URL, error) {
	u, err := url.Parse(cfg.APIBaseURL + constants.EndpointTracesQueryRange)
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	q := u.Query()
	q.Set("region", params.Region)
	q.Set("start", strconv.FormatInt(startTime, 10))
	q.Set("end", strconv.FormatInt(endTime, 10))
	q.Set("limit", strconv.Itoa(params.Limit))
	q.Set("order", "Duration")
	q.Set("direction", "backward")
	u.RawQuery = q.Encode()

	return u, nil
}

// buildTraceDetailsRequestURL constructs the dedicated trace details API URL for an exact trace lookup.
func buildTraceDetailsRequestURL(cfg models.Config, params *GetTracesQueryParams, startTime, endTime int64) (*url.URL, error) {
	u, err := url.Parse(cfg.APIBaseURL + fmt.Sprintf(constants.EndpointTraceDetails, url.PathEscape(params.TraceID)))
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	q := u.Query()
	q.Set("region", params.Region)
	q.Set("start", strconv.FormatInt(startTime, 10))
	q.Set("end", strconv.FormatInt(endTime, 10))
	q.Set("limit", strconv.Itoa(params.Limit))
	u.RawQuery = q.Encode()

	return u, nil
}

// GetServiceTracesHandler creates a handler for getting traces by service or ID
func GetServiceTracesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetServiceTracesArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetServiceTracesArgs) (*mcp.CallToolResult, any, error) {
		cfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		// Built per call so estimates go to the region the query will read.
		guard := guardrail.New(client, cfg)
		// Parse and validate parameters
		queryParams, err := parseGetServiceTraceParams(args, cfg)
		if err != nil {
			return nil, nil, err
		}

		// Prepare arguments map for GetTimeRange function
		arguments := make(map[string]interface{})
		if args.StartTimeISO != "" {
			arguments["start_time_iso"] = args.StartTimeISO
		}
		if args.EndTimeISO != "" {
			arguments["end_time_iso"] = args.EndTimeISO
		}

		// Get time range
		startTime, endTime, err := utils.GetTimeRange(arguments, queryParams.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}

		pipeline := []map[string]interface{}{
			{
				"type":  "filter",
				"query": map[string]interface{}{"$and": buildGetTracesFilters(queryParams)},
			},
		}
		// An exact trace lookup reads one trace by id from its own endpoint: no scan to estimate.
		var verdict guardrail.Verdict
		if queryParams.TraceID == "" {
			verdict = guard.Check(ctx, req, guardrail.Query{
				Tool: "get_service_traces", Signal: guardrail.Traces, Pipeline: pipeline,
				StartMs: startTime.UnixMilli(), EndMs: endTime.UnixMilli(),
			})
			if verdict.Blocked {
				return verdict.RejectionResult(), nil, nil
			}
		}

		traceResponse, err := fetchServiceTraceResponse(ctx, client, cfg, queryParams, startTime.Unix(), endTime.Unix())
		if err != nil {
			if isTraceUpstreamError(err) {
				return traceToolErrorResult(err), nil, nil
			}
			return nil, nil, err
		}

		// Add context about the query type
		if queryParams.TraceID != "" {
			if len(traceResponse.Data) == 0 {
				traceResponse.Message = fmt.Sprintf(
					"No trace data found for trace ID: %s in the searched time window. Ask the user for a specific time window and retry with start_time_iso/end_time_iso or an explicit lookback_minutes.",
					queryParams.TraceID,
				)
			} else {
				traceResponse.Message = fmt.Sprintf("Retrieved trace data for trace ID: %s", queryParams.TraceID)
			}
		} else if traceResponse.Success && len(traceResponse.Data) == 0 {
			traceResponse.Message = fmt.Sprintf(
				"Retrieved 0 traces for service: %s. %s",
				queryParams.ServiceName,
				serviceTraceEmptyAdvice(args, queryParams, traceGuidanceWindow{start: startTime, end: endTime}),
			)
		} else if traceResponse.Success {
			// Only set the success summary when the transform succeeded;
			// otherwise keep the diagnostic message it set (e.g.
			// "Invalid API response: missing data field").
			traceResponse.Message = fmt.Sprintf("Retrieved %d traces for service: %s", len(traceResponse.Data), queryParams.ServiceName)
		}

		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		startMs, endMs := startTime.UnixMilli(), endTime.UnixMilli()
		for i := range traceResponse.Data {
			row := &traceResponse.Data[i]
			if row.TraceID != "" {
				row.URL = dlBuilder.BuildTracesLink(startMs, endMs, nil, row.TraceID, row.SpanID)
			}
		}

		jsonData, err := marshalServiceTraceResponse(req, traceResponse)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		dashboardURL := dlBuilder.BuildTracesLink(startMs, endMs, pipeline, queryParams.TraceID, "")

		var env utils.ResultEnvelope
		verdict.AddHints(&env)
		result := utils.EnvelopeToolResult(string(jsonData), env)
		// Escalate soft failures (e.g. malformed 200 body) per the
		// package convention while preserving the structured
		// success:false JSON and the dashboard deep link.
		result.IsError = !traceResponse.Success
		result.Meta = deeplink.ToMeta(dashboardURL)
		return result, nil, nil
	}
}

func fetchServiceTraceResponse(ctx context.Context, client *http.Client, cfg models.Config, params *GetTracesQueryParams, startTime, endTime int64) (TraceQueryResponse, error) {
	if params.TraceID != "" {
		return fetchTraceDetailsResponse(ctx, client, cfg, params, startTime, endTime)
	}
	return fetchServiceQueryRangeResponse(ctx, client, cfg, params, startTime, endTime)
}

func fetchServiceQueryRangeResponse(ctx context.Context, client *http.Client, cfg models.Config, params *GetTracesQueryParams, startTime, endTime int64) (TraceQueryResponse, error) {
	requestURL, err := buildGetTracesRequestURL(cfg, params, startTime, endTime)
	if err != nil {
		return TraceQueryResponse{}, err
	}

	filters := buildGetTracesFilters(params)

	httpReq, err := createTraceRequest(ctx, requestURL, filters, cfg)
	if err != nil {
		return TraceQueryResponse{}, err
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return TraceQueryResponse{}, newTraceTransportError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return TraceQueryResponse{}, newTraceHTTPError(resp)
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return TraceQueryResponse{}, newTraceInvalidResponseError(err)
	}

	return transformToTraceQueryResponse(result), nil
}

func fetchTraceDetailsResponse(ctx context.Context, client *http.Client, cfg models.Config, params *GetTracesQueryParams, startTime, endTime int64) (TraceQueryResponse, error) {
	requestURL, err := buildTraceDetailsRequestURL(cfg, params, startTime, endTime)
	if err != nil {
		return TraceQueryResponse{}, err
	}

	httpReq, err := createTraceDetailsRequest(ctx, requestURL, cfg)
	if err != nil {
		return TraceQueryResponse{}, err
	}

	resp, err := client.Do(httpReq)
	if err != nil {
		return TraceQueryResponse{}, newTraceTransportError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusNotFound {
			return TraceQueryResponse{}, newTraceNotFoundTraceError()
		}
		return TraceQueryResponse{}, newTraceHTTPError(resp)
	}

	var result TraceDetailsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return TraceQueryResponse{}, newTraceInvalidResponseError(err)
	}

	return transformTraceDetailsToTraceQueryResponse(result, params.Env), nil
}

// createTraceRequest builds an HTTP POST request for the trace API with authentication
func createTraceRequest(ctx context.Context, requestURL *url.URL, filters []map[string]interface{}, cfg models.Config) (*http.Request, error) {
	// Build the JSON query pipeline for the API
	queryRequest := TraceQueryRequest{
		Pipeline: []QueryStep{{
			Query: map[string]interface{}{"$and": filters},
			Type:  "filter",
		}},
	}

	// Marshal the request payload
	payloadBytes, err := json.Marshal(queryRequest)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal query payload: %w", err)
	}

	// Create the HTTP POST request
	req, err := http.NewRequestWithContext(ctx, "POST", requestURL.String(), bytes.NewBuffer(payloadBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	// Set required headers
	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)

	// Add authentication - ensure Bearer prefix
	accessToken := cfg.TokenManager.GetAccessToken(ctx)

	if !strings.HasPrefix(accessToken, constants.BearerPrefix) {
		accessToken = constants.BearerPrefix + accessToken
	}
	req.Header.Set(constants.HeaderXLast9APIToken, accessToken)

	return req, nil
}

// createTraceDetailsRequest builds an authenticated GET request for the dedicated trace details API.
func createTraceDetailsRequest(ctx context.Context, requestURL *url.URL, cfg models.Config) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP request: %w", err)
	}

	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)

	accessToken := cfg.TokenManager.GetAccessToken(ctx)
	if !strings.HasPrefix(accessToken, constants.BearerPrefix) {
		accessToken = constants.BearerPrefix + accessToken
	}
	req.Header.Set(constants.HeaderXLast9APIToken, accessToken)

	return req, nil
}

// transformToTraceQueryResponse converts the raw API response into structured trace data
func transformToTraceQueryResponse(rawResult map[string]interface{}) TraceQueryResponse {
	response := TraceQueryResponse{
		Success: true,
		Message: "Traces retrieved successfully",
		Data:    []TraceData{},
	}

	// Navigate through the API response structure
	data, ok := rawResult["data"].(map[string]interface{})
	if !ok {
		response.Success = false
		response.Message = "Invalid API response: missing data field"
		return response
	}

	result, ok := data["result"].([]interface{})
	if !ok {
		response.Success = false
		response.Message = "Invalid API response: missing result array"
		return response
	}

	// Convert each trace item to structured format
	for _, item := range result {
		traceItem, ok := item.(map[string]interface{})
		if !ok {
			continue // Skip malformed items
		}

		traceData := TraceData{
			TraceID:     extractString(traceItem, "TraceId"),
			SpanID:      extractString(traceItem, "SpanId"),
			SpanKind:    extractString(traceItem, "SpanKind"),
			SpanName:    extractString(traceItem, "SpanName"),
			ServiceName: extractString(traceItem, "ServiceName"),
			Duration:    extractInt64(traceItem, "Duration"),
			Timestamp:   parseTimestampToUnix(extractString(traceItem, "Timestamp")),
			TraceState:  extractString(traceItem, "TraceState"),
			StatusCode:  extractString(traceItem, "StatusCode"),
		}

		response.Data = append(response.Data, traceData)
	}

	return response
}

// transformTraceDetailsToTraceQueryResponse flattens dedicated trace details spans into the tool's stable response shape.
func transformTraceDetailsToTraceQueryResponse(rawResult TraceDetailsResponse, env string) TraceQueryResponse {
	response := TraceQueryResponse{
		Success: true,
		Message: "Traces retrieved successfully",
		Data:    []TraceData{},
	}

	for _, span := range rawResult.Traces {
		if !traceDetailsMatchesEnv(span, env) {
			continue
		}

		response.Data = append(response.Data, TraceData{
			TraceID:     span.TraceID,
			SpanID:      span.SpanID,
			SpanKind:    span.SpanKind,
			SpanName:    span.SpanName,
			ServiceName: span.ServiceName,
			Duration:    span.Duration,
			Timestamp:   parseTimestampToUnix(span.Timestamp),
			TraceState:  span.TraceState,
			StatusCode:  span.StatusCode,
		})
	}

	return response
}

func traceDetailsMatchesEnv(span TraceDetailsSpan, env string) bool {
	if env == "" {
		return true
	}

	if span.ResourceAttributes == nil {
		return false
	}

	resourceEnv, ok := span.ResourceAttributes["deployment.environment"]
	if ok {
		return resourceEnv == env
	}

	resourceEnv, ok = span.ResourceAttributes["deployment_environment"]
	if ok {
		return resourceEnv == env
	}

	return false
}

// Helper function to safely extract string values from map
func extractString(m map[string]interface{}, key string) string {
	if val, ok := m[key].(string); ok {
		return val
	}
	return ""
}

// Helper function to safely extract int64 values from map
func extractInt64(m map[string]interface{}, key string) int64 {
	switch val := m[key].(type) {
	case int64:
		return val
	case float64:
		return int64(val)
	case int:
		return int64(val)
	default:
		return 0
	}
}

// Span timestamp forms the trace APIs emit; zone-less layouts are parsed as UTC.
var traceTimestampLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02 15:04:05.999999999 -0700 MST",
	"2006-01-02 15:04:05.999999999 -07:00",
}

// parseTraceTimestampNano parses a span timestamp to Unix nanoseconds. Check the bool,
// not for 0 — the Unix epoch is a valid instant.
func parseTraceTimestampNano(timestamp string) (int64, bool) {
	timestamp = strings.TrimSpace(timestamp)
	if timestamp == "" {
		return 0, false
	}
	for _, layout := range traceTimestampLayouts {
		if t, err := time.ParseInLocation(layout, timestamp, time.UTC); err == nil {
			return t.UnixNano(), true
		}
	}
	return 0, false
}

// Helper function to parse ISO timestamp strings to Unix timestamp (seconds).
func parseTimestampToUnix(timestamp string) int64 {
	nanos, ok := parseTraceTimestampNano(timestamp)
	if !ok {
		return 0
	}
	// time.Unix floors; integer division truncates toward zero (differs pre-epoch).
	return time.Unix(0, nanos).Unix()
}
