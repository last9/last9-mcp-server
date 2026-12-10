package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetTraceAttributeValuesArgs is the input for get_trace_attribute_values.
type GetTraceAttributeValuesArgs struct {
	TagName         string                   `json:"tag_name" jsonschema:"(Required) Attribute name from get_trace_attributes (e.g. resource_department or attributes['http.method'])"`
	Region          string                   `json:"region,omitempty" jsonschema:"Region to query (optional). Defaults to configured region."`
	Pipeline        []map[string]interface{} `json:"pipeline,omitempty" jsonschema:"Optional pipeline of prior filter stages to scope values to a slice, e.g. [{\"type\":\"filter\",\"query\":{\"$and\":[{\"$eq\":[\"ServiceName\",\"<service>\"]}]}}]. Omit for global values."`
	LookbackMinutes int                      `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from now (default: 15, minimum: 1)"`
	StartTimeISO    string                   `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339/ISO8601 format (e.g. 2026-02-09T15:04:05Z)"`
	EndTimeISO      string                   `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339/ISO8601 format (e.g. 2026-02-09T16:04:05Z)"`
}

// traceTagValuesAPIResponse is the raw API shape.
type traceTagValuesAPIResponse struct {
	Data   []string `json:"data"`
	Status string   `json:"status"`
}

// NewGetTraceAttributeValuesHandler creates a handler for fetching distinct values of a trace tag.
func NewGetTraceAttributeValuesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTraceAttributeValuesArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetTraceAttributeValuesArgs) (*mcp.CallToolResult, any, error) {
		if args.TagName == "" {
			return nil, nil, fmt.Errorf("tag_name is required")
		}

		rawTagName := normalizeTagName(args.TagName)
		if rawTagName == "" {
			return nil, nil, fmt.Errorf("tag_name cannot be blank")
		}

		timeParams := map[string]interface{}{}
		if args.LookbackMinutes != 0 {
			timeParams["lookback_minutes"] = args.LookbackMinutes
		}
		if args.StartTimeISO != "" {
			timeParams["start_time_iso"] = args.StartTimeISO
		}
		if args.EndTimeISO != "" {
			timeParams["end_time_iso"] = args.EndTimeISO
		}
		startTime, endTime, err := utils.GetTimeRange(timeParams, 15)
		if err != nil {
			return nil, nil, err
		}

		region := cfg.Region
		if args.Region != "" {
			region = args.Region
		}

		q := url.Values{}
		q.Set("region", region)
		q.Set("start", fmt.Sprintf("%d", startTime.Unix()))
		q.Set("end", fmt.Sprintf("%d", endTime.Unix()))
		apiURL := cfg.APIBaseURL + fmt.Sprintf(constants.EndpointTraceTagValues, url.PathEscape(rawTagName)) + "?" + q.Encode()

		// The label-values endpoint requires a POST with a pipeline body (same as series).
		// Scope to the caller's pipeline when provided; otherwise discover globally.
		if err := SanitizeTraceJSONQuery(args.Pipeline); err != nil {
			return nil, nil, err
		}

		stages := args.Pipeline
		if len(stages) == 0 {
			stages = []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{}},
			}
		}
		pipeline := map[string]interface{}{"pipeline": stages}
		bodyBytes, err := json.Marshal(pipeline)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal request body: %v", err)
		}

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewBuffer(bodyBytes))
		if err != nil {
			return nil, nil, fmt.Errorf("failed to create request: %v", err)
		}
		httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
		httpReq.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
		httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))
		httpReq.Header.Set(constants.HeaderUserAgent, constants.UserAgentLast9MCP)

		resp, err := client.Do(httpReq)
		if err != nil {
			return traceToolErrorResult(newTraceTransportError(err)), nil, nil
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			if len(args.Pipeline) > 0 {
				return traceToolErrorResult(newTracePipelineHTTPErrorForRegion(resp, region)), nil, nil
			}
			return traceToolErrorResult(newTraceHTTPErrorForRegion(resp, region)), nil, nil
		}

		var apiResp traceTagValuesAPIResponse
		if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
			return traceToolErrorResult(newTraceInvalidResponseError(err)), nil, nil
		}
		if apiResp.Status != "success" {
			return traceToolErrorResult(newTraceAPIStatusError(apiResp.Status)), nil, nil
		}

		attr := enrichAttribute(rawTagName)

		type result struct {
			TagName     string   `json:"tag_name"`
			FilterField string   `json:"filter_field"`
			Values      []string `json:"values"`
			Hint        string   `json:"hint"`
		}

		values := apiResp.Data
		if values == nil {
			values = []string{}
		}

		out, err := json.Marshal(result{
			TagName:     rawTagName,
			FilterField: attr.FilterField,
			Values:      values,
			Hint:        "Use filter_field in a tracejson condition. Example: " + utils.EQExample(attr.FilterField, firstOrPlaceholder(values)),
		})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal result: %v", err)
		}

		// A nil slice in an interface is non-nil, so pass untyped nil when the
		// caller gave no pipeline.
		var linkPipeline any
		if len(args.Pipeline) > 0 {
			linkPipeline = args.Pipeline
		}
		dashboardURL := deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildTracesLink(startTime.UnixMilli(), endTime.UnixMilli(), linkPipeline, "", "")

		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(out)}},
		}, nil, nil
	}
}

func firstOrPlaceholder(values []string) string {
	if len(values) > 0 {
		return values[0]
	}
	return "value"
}
