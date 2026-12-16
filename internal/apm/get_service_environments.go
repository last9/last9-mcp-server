package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/prom"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ServiceEnvironmentsArgs struct {
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339/ISO8601 format (e.g. 2024-06-01T12:00:00Z). Optional when lookback_minutes is provided."`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339/ISO8601 format (e.g. 2024-06-01T13:00:00Z). Defaults to now when omitted."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from now (default: 60, minimum: 1). Use for relative windows like last 30 minutes."`
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Optional service name to filter environments for (e.g. my-api). When omitted, returns environments across all services."`
}

// NewServiceEnvironmentsHandler returns deployment environments for APM services,
// and directs callers to RUM tools when a requested service_name only emits RUM spans.
func NewServiceEnvironmentsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ServiceEnvironmentsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ServiceEnvironmentsArgs) (*mcp.CallToolResult, any, error) {
		startTimeParam, endTimeParam, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}

		apiClient := last9api.NewClient(client, cfg)
		ds := prom.Datasource{
			ReadURL:  cfg.PrometheusReadURL,
			Username: cfg.PrometheusUsername,
			Password: cfg.PrometheusPassword,
		}
		matchQuery := "domain_attributes_count{span_kind='SPAN_KIND_SERVER'}"
		if args.ServiceName != "" {
			matchQuery = fmt.Sprintf("domain_attributes_count{span_kind='SPAN_KIND_SERVER',service_name=%q}", args.ServiceName)
		}
		envs, err := prom.GetLabelValues(ctx, apiClient, prom.GetLabelValuesInput{
			Datasource: ds,
			Label:      "env",
			Matches:    []string{matchQuery},
			Timestamp:  endTimeParam,
			Window:     max(endTimeParam-startTimeParam, 60),
		})
		if err != nil {
			return nil, nil, err
		}

		if args.ServiceName != "" && len(envs) == 0 {
			rumMatch := fmt.Sprintf("domain_attributes_count{domain='rum',service_name=%q}", args.ServiceName)
			rumEnvs, rumErr := prom.GetLabelValues(ctx, apiClient, prom.GetLabelValuesInput{
				Datasource: ds,
				Label:      "env",
				Matches:    []string{rumMatch},
				Timestamp:  endTimeParam,
				Window:     max(endTimeParam-startTimeParam, 60),
			})
			if rumErr == nil && len(rumEnvs) > 0 {
				links := deeplink.NewBuilderForConfig(cfg)
				rumURL := links.BuildRUMLink(startTimeParam*1000, endTimeParam*1000, deeplink.RUMLinkParams{App: args.ServiceName})
				payload, marshalErr := json.Marshal(map[string]any{
					"service_name": args.ServiceName,
					"type":         "rum",
					"environments": rumEnvs,
					"note":         fmt.Sprintf("%q is a RUM frontend application, not an APM backend service. Use list_rum_applications or get_rum_summary instead.", args.ServiceName),
					"url":          rumURL,
				})
				if marshalErr != nil {
					return nil, nil, marshalErr
				}
				return &mcp.CallToolResult{
					Meta:    deeplink.ToMeta(rumURL),
					Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}},
				}, nil, nil
			}
		}

		body, err := json.Marshal(envs)
		if err != nil {
			return nil, nil, err
		}
		dashboardURL := deeplink.NewBuilderForConfig(cfg).BuildAPMServiceLink(startTimeParam*1000, endTimeParam*1000, "", "", "")
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		}, nil, nil
	}
}
