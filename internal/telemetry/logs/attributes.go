package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetLogAttributesArgs represents the input arguments for the get_log_attributes tool
type GetLogAttributesArgs struct {
	LookbackMinutes int    `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, max 527040, default 15)"`
	StartTimeISO    string `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start"`
	EndTimeISO      string `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end"`
	Region          string `json:"region,omitempty" jsonschema:"Region override, default configured region"`
	Index           string `json:"index,omitempty" jsonschema:"physical_index:<name>, rehydration_index:<block>, physical:<id>, or rehydration:<id> (UUID=ID). Omit default/unknown."`
}

// fetchLogLabels calls GET /logs/api/v1/labels and returns the attribute names.
//
// This endpoint is the source of truth for log attribute discovery and matches
// the dashboard's first-stage (empty-pipeline) discovery path. It returns the
// full label set — log attributes and resource_-prefixed resource attributes —
// for the requested window. The POST /v2/series/json endpoint with an empty
// pipeline returns only a subset and is intentionally not used here.
func fetchLogLabels(ctx context.Context, client *http.Client, cfg models.Config, queryParams url.Values) ([]string, error) {
	apiURL := fmt.Sprintf("%s/logs/api/v1/labels?%s", cfg.APIBaseURL, queryParams.Encode())
	httpReq, err := http.NewRequestWithContext(ctx, "GET", apiURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}

	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("X-LAST9-API-TOKEN", "Bearer "+cfg.TokenManager.GetAccessToken(ctx))
	httpReq.Header.Set("User-Agent", "Last9-MCP-Server/1.0")
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "log labels API")
	}

	var result struct {
		Data   []string `json:"data"`
		Status string   `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response for labels api: %+v", err)
	}

	if result.Status != "success" {
		return nil, fmt.Errorf("API returned non-success status: %s", result.Status)
	}

	return result.Data, nil
}

type requestedIndexContext struct {
	client *http.Client
	cfg    models.Config
	index  string
}

// withRequestedIndex names an explicitly requested index in a discovery
// failure. A missing index can surface upstream as a 5xx or a parse error, which
// otherwise reads as an outage and invites a retry against another index.
func withRequestedIndex(index string, err error) error {
	if strings.TrimSpace(index) == "" {
		return err
	}
	return fmt.Errorf("%w\n\nRequested index %q: if the name may be wrong, confirm it with the user; do not query another index without their authorization.", err, index)
}

func diagnoseRequestedIndexError(ctx context.Context, req requestedIndexContext, err error) error {
	if strings.TrimSpace(req.index) == "" {
		return err
	}
	// A missing named index surfaces upstream as a 5xx or as a 400 parse error.
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusBadRequest || upstream.StatusCode >= http.StatusInternalServerError) {
		if verifyErr := logindex.VerifyNamed(ctx, req.client, req.cfg, req.index); verifyErr != nil {
			return fmt.Errorf("%w. Confirm the index name with the user; do not query another index without their authorization.", verifyErr)
		}
	}
	return withRequestedIndex(req.index, err)
}

// NewGetLogAttributesHandler creates a handler for fetching log attributes
func NewGetLogAttributesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetLogAttributesArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetLogAttributesArgs) (*mcp.CallToolResult, any, error) {
		if err := logindex.Validate(args.Index); err != nil {
			return nil, nil, fmt.Errorf("invalid index: %w", err)
		}

		params := make(map[string]interface{})
		if args.LookbackMinutes > 0 {
			params["lookback_minutes"] = args.LookbackMinutes
		}
		if args.StartTimeISO != "" {
			params["start_time_iso"] = args.StartTimeISO
		}
		if args.EndTimeISO != "" {
			params["end_time_iso"] = args.EndTimeISO
		}

		const defaultLogAttributesLookback = 15
		startTimeParsed, endTimeParsed, err := utils.GetTimeRange(params, defaultLogAttributesLookback)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to parse time range: %w", err)
		}
		requestedStart := startTimeParsed.Unix()
		requestedEnd := endTimeParsed.Unix()

		region := cfg.Region
		if r := strings.TrimSpace(args.Region); r != "" {
			region = r
		}

		requestCfg := cfg
		requestCfg.Region = region
		resolvedIndex, err := logindex.Resolve(ctx, client, requestCfg, args.Index)
		if err != nil {
			return nil, nil, err
		}

		queryParams := url.Values{}
		queryParams.Set("region", region)
		if resolvedIndex.QueryParam != "" {
			queryParams.Set("index", resolvedIndex.QueryParam)
		}

		data, startTime, endTime, err := scanLogLabels(ctx, logScanRequest{
			Client: client, Config: requestCfg, BaseQuery: queryParams, RequestedStart: requestedStart, RequestedEnd: requestedEnd,
		})
		if err != nil {
			return nil, nil, diagnoseRequestedIndexError(ctx, requestedIndexContext{
				client: client, cfg: requestCfg, index: args.Index,
			}, err)
		}

		summary := formatLogAttributes(data, startTime, endTime)
		if len(data) == 0 {
			summary += fmt.Sprintf("No attributes matched in %s to %s. Discovery scans at most %d minutes per slice and %d slices.\n",
				time.Unix(startTime, 0).UTC().Format(time.RFC3339), time.Unix(requestedEnd, 0).UTC().Format(time.RFC3339),
				utils.MaxLogAttributeLookbackMinutes, maxLogAttributeScanSlices)
		}

		dashboardURL := deeplink.NewBuilderForConfig(cfg).BuildLogsLink(startTime*1000, endTime*1000, nil, resolvedIndex.DashboardParam)
		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: summary,
				},
			},
		}, nil, nil
	}
}

func formatLogAttributes(data []string, startTime, endTime int64) string {
	var logAttributes, resourceAttributes []string
	totalAttrBytes := 0
	for _, attr := range data {
		totalAttrBytes += len(attr) + len("  • \n")
		if len(attr) > 9 && attr[:9] == "resource_" {
			resourceAttributes = append(resourceAttributes, attr)
		} else {
			logAttributes = append(logAttributes, attr)
		}
	}

	var b strings.Builder
	b.Grow(160 + totalAttrBytes)
	fmt.Fprintf(&b, "Found %d attributes in the time window (%s to %s):\n\n",
		len(data),
		time.Unix(startTime, 0).Format("2006-01-02 15:04:05"),
		time.Unix(endTime, 0).Format("2006-01-02 15:04:05"))
	if len(logAttributes) > 0 {
		fmt.Fprintf(&b, "Log Attributes (%d):\n", len(logAttributes))
		for _, attr := range logAttributes {
			b.WriteString("  • ")
			b.WriteString(attr)
			b.WriteByte('\n')
		}
	}
	if len(resourceAttributes) > 0 {
		fmt.Fprintf(&b, "\nResource Attributes (%d):\n", len(resourceAttributes))
		for _, attr := range resourceAttributes {
			b.WriteString("  • ")
			b.WriteString(attr)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
