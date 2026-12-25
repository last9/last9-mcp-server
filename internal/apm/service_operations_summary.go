package apm

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ServiceOperationsSummaryArgs struct {
	Limit           *int    `json:"limit,omitempty" jsonschema:"Top operations by descending requests/minute. Positive, default all."`
	ServiceName     string  `json:"service_name" jsonschema:"(Required) Service name"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start, default end minus lookback"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end, default start plus lookback or now"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, default 60). Ignored with both bounds."`
	Env             string  `json:"env,omitempty" jsonschema:"Exact env or ^name$. Empty or .* means all. No other regex."`
}

type ServiceOperationsSummaryResponse struct {
	ServiceName     string                    `json:"service_name"`
	Env             string                    `json:"env"`
	EnvRequested    string                    `json:"env_requested,omitempty"`
	TotalOperations *int                      `json:"total_operations,omitempty"`
	Operations      []ServiceOperationSummary `json:"operations"`
	Hint            string                    `json:"hint,omitempty"`
}

type ServiceOperationSummary struct {
	Name            string             `json:"name"`
	ServiceName     string             `json:"service_name"`
	Env             string             `json:"env"`
	DBSystem        string             `json:"db_system,omitempty"`
	MessagingSystem string             `json:"messaging_system,omitempty"`
	NetPeerName     string             `json:"net_peer_name,omitempty"`
	RPCSystem       string             `json:"rpc_system,omitempty"`
	Throughput      float64            `json:"throughput" jsonschema:"Requests per minute in the query window"`
	ErrorRate       float64            `json:"error_rate" jsonschema:"Errors as a percentage of requests"`
	ResponseTime    map[string]float64 `json:"response_time" jsonschema:"Latency values in milliseconds, keyed by percentile"`
	ErrorPercent    float64            `json:"error_percent" jsonschema:"Errors as a percentage of requests"`
}

func NewServiceOperationsSummaryHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ServiceOperationsSummaryArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args ServiceOperationsSummaryArgs) (*mcp.CallToolResult, any, error) {
		if args.Limit != nil && *args.Limit < 1 {
			return nil, nil, fmt.Errorf("limit must be a positive integer")
		}
		startTimeParam, endTimeParam, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}

		env := args.Env
		envForQuery, literalEnv, envDisplay, err := literalEnvPattern(env)
		if err != nil {
			return nil, nil, err
		}
		serviceName := args.ServiceName
		if serviceName == "" {
			return nil, nil, fmt.Errorf("service_name is required")
		}
		// Escape once per handler: every PromQL label matcher below must use
		// escSvc/escEnv, never the raw values, to prevent label-matcher injection.
		escSvc, escEnv := utils.EscapePromQLLabel(serviceName), utils.EscapePromQLLabel(envForQuery)
		windowMin := int((endTimeParam - startTimeParam) / 60)
		timeRange := fmt.Sprintf("%dm", windowMin)
		const opName = "service operations summary"
		queries := []promInstantQuery{
			{
				op: opName,
				query: fmt.Sprintf(
					`sum by (span_name, span_kind)(sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}[%s])) / %d`,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`quantile_over_time(0.95, sum by (quantile, span_name, span_kind) (trace_endpoint_duration{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}[%s]))`,
					escSvc, escEnv, timeRange,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`100 * (sum by (span_name, span_kind) (sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s", http_status_code=~'4.*|5.*'}[%s])) / %d) / (sum by (span_name, span_kind) (sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}[%s])) / %d)`,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`sum by (span_name, db_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", span_kind='SPAN_KIND_CLIENT', db_system!='', env=~"%s"}[%s])) / %d`,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`quantile_over_time(0.95, sum by (quantile, span_name, db_system, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", span_kind='SPAN_KIND_CLIENT', db_system!='', env=~"%s"}[%s]))`,
					escSvc, escEnv, timeRange,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`
			    100 * 
    			(
					sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
						(sum_over_time(trace_client_count{service_name="%s", db_system!="",env=~"%s", status_code=~"STATUS_CODE_ERROR"} [%s]) / %d)
					or
					sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
						(sum_over_time(trace_client_count{service_name="%s", db_system!="",env=~"%s", http_status_code=~"4.*|5.*"} [%s]) / %d)
				)  
				/ 
				(
					sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
						(sum_over_time(trace_client_count{service_name="%s", db_system!="",env=~"%s"} [%s]) / %d)
				)
			`,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`sum by(span_name, db_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", span_kind='SPAN_KIND_CLIENT', env=~"%s"}[%s])) / %d`,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`quantile_over_time(0.95, sum by (quantile, span_name, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", span_kind='SPAN_KIND_CLIENT', env=~"%s"}[%s]))`,
					escSvc, escEnv, timeRange,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`			100 * 
			(
				sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", env=~"%s", status_code=~"STATUS_CODE_ERROR"} [%s]) / %d)
				or
				sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", env=~"%s", http_status_code=~"4.*|5.*"} [%s]) / %d)
			)
			/
			(
				sum by(span_name, db_system, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", env=~"%s"} [%s]) / %d)
			)`,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`sum by(span_name, messaging_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", messaging_system!='', span_kind='SPAN_KIND_PRODUCER', env=~"%s"}[%s])) / %d`,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`quantile_over_time(0.95, sum by (quantile, span_name, messaging_system, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", messaging_system!='', span_kind='SPAN_KIND_PRODUCER', env=~"%s"}[%s]))`,
					escSvc, escEnv, timeRange,
				),
			},
			{
				op: opName,
				query: fmt.Sprintf(
					`			100 * 
			(
				sum by(span_name, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", messaging_system!="", env=~"%s", status_code=~"STATUS_CODE_ERROR", span_kind='SPAN_KIND_PRODUCER'} [%s]) / %d)
				or
				sum by(span_name, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", messaging_system!="", env=~"%s", http_status_code=~"4.*|5.*", span_kind='SPAN_KIND_PRODUCER'} [%s]) / %d)
			)
			/
			(
				sum by(span_name, messaging_system, net_peer_name, rpc_system, span_kind)
					(sum_over_time(trace_client_count{service_name="%s", messaging_system!="", env=~"%s", span_kind='SPAN_KIND_PRODUCER'} [%s]) / %d)
			)`,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
					escSvc, escEnv, timeRange, windowMin,
				),
			},
		}
		results, err := fetchPromInstantBatch(ctx, client, promInstantBatchInput{
			cfg:     cfg,
			endTime: endTimeParam,
			queries: queries,
		})
		if err != nil {
			return nil, nil, err
		}
		promResp, respTimeRaw, errorRateRaw := results[0], results[1], results[2]
		dbThroughputRaw, dbRespTimeRaw, dbErrorRateRaw := results[3], results[4], results[5]
		httpThroughputRaw, httpRespTimeRaw, httpErrorRateRaw := results[6], results[7], results[8]
		messagingThroughputRaw, messagingRespTimeRaw, messagingErrorRateRaw := results[9], results[10], results[11]
		// Prepare the response structure
		operationsSummary := make([]ServiceOperationSummary, 0)
		for _, r := range promResp {
			// Extract operation details
			operation := ServiceOperationSummary{
				Name:        r.Metric["span_name"],
				ServiceName: serviceName,
				Env:         envDisplay,
				Throughput:  0, // default to 0, will be updated later
				ErrorRate:   0, // default to 0, will be updated later
				ResponseTime: map[string]float64{
					"p95": 0, // default to 0, will be updated later
					"p90": 0,
					"p50": 0,
					"avg": 0,
					"max": 0,
				},
				ErrorPercent: 0, // default to 0, will be updated later
			}
			if valStr, ok := r.Value[1].(string); ok {
				if throughputVal, err := strconv.ParseFloat(valStr, 64); err == nil {
					operation.Throughput = throughputVal
				}
			}
			// Find matching response time data
			for _, rt := range respTimeRaw {
				if rt.Metric["span_name"] == operation.Name {
					quantile, ok := rt.Metric["quantile"]
					if !ok {
						continue // skip if quantile is not present
					}
					if valStr, ok := rt.Value[1].(string); ok {
						if val, err := strconv.ParseFloat(valStr, 64); err == nil {
							// Update the response time for the corresponding quantile
							operation.ResponseTime[quantile] = val
						}
					}
				}
			}

			// Find matching error rate data
			for _, er := range errorRateRaw {
				if er.Metric["span_name"] == operation.Name {
					if valStr, ok := er.Value[1].(string); ok {
						if errorRateVal, err := strconv.ParseFloat(valStr, 64); err == nil {
							operation.ErrorRate = errorRateVal
							operation.ErrorPercent = errorRateVal
						}
					}
				}
			}
			operationsSummary = append(operationsSummary, operation)
		}
		// Add database operations
		for _, r := range dbThroughputRaw {
			// Extract operation details
			operation := ServiceOperationSummary{
				Name:        r.Metric["span_name"],
				ServiceName: serviceName,
				Env:         envDisplay,
				DBSystem:    r.Metric["db_system"],
				NetPeerName: r.Metric["net_peer_name"],
				Throughput:  0, // default to 0, will be updated later
				ErrorRate:   0, // default to 0, will be updated later
				ResponseTime: map[string]float64{
					"p95": 0, // default to 0, will be updated later
					"p90": 0,
					"p50": 0,
					"avg": 0,
					"max": 0,
				},
				ErrorPercent: 0, // default to 0, will be updated later
			}
			if valStr, ok := r.Value[1].(string); ok {
				if throughputVal, err := strconv.ParseFloat(valStr, 64); err == nil {
					operation.Throughput = throughputVal
				}
			}
			// Find matching response time data
			for _, rt := range dbRespTimeRaw {
				if rt.Metric["span_name"] == operation.Name &&
					rt.Metric["db_system"] == operation.DBSystem &&
					rt.Metric["net_peer_name"] == operation.NetPeerName {
					quantile, ok := rt.Metric["quantile"]
					if !ok {
						continue // skip if quantile is not present
					}
					if valStr, ok := rt.Value[1].(string); ok {
						if val, err := strconv.ParseFloat(valStr, 64); err == nil {
							// Update the response time for the corresponding quantile
							operation.ResponseTime[quantile] = val
						}
					}
				}
			}
			// Find matching error rate data
			for _, er := range dbErrorRateRaw {
				if er.Metric["span_name"] == operation.Name &&
					er.Metric["db_system"] == operation.DBSystem &&
					er.Metric["net_peer_name"] == operation.NetPeerName {
					if valStr, ok := er.Value[1].(string); ok {
						if errorRateVal, err := strconv.ParseFloat(valStr, 64); err == nil {
							operation.ErrorRate = errorRateVal
							operation.ErrorPercent = errorRateVal
						}
					}
				}
			}
			operationsSummary = append(operationsSummary, operation)
		}
		// add http operations
		for _, r := range httpThroughputRaw {
			// Extract operation details
			operation := ServiceOperationSummary{
				Name:        r.Metric["span_name"],
				ServiceName: serviceName,
				Env:         envDisplay,
				NetPeerName: r.Metric["net_peer_name"],
				RPCSystem:   r.Metric["rpc_system"],
				Throughput:  0, // default to 0, will be updated later
				ErrorRate:   0, // default to 0, will be updated later
				ResponseTime: map[string]float64{
					"p95": 0, // default to 0, will be updated later
					"p90": 0,
					"p50": 0,
					"avg": 0,
					"max": 0,
				},
				ErrorPercent: 0, // default to 0, will be updated later
			}
			if valStr, ok := r.Value[1].(string); ok {
				if throughputVal, err := strconv.ParseFloat(valStr, 64); err == nil {
					operation.Throughput = throughputVal
				}
			}
			// Find matching response time data
			for _, rt := range httpRespTimeRaw {
				if rt.Metric["span_name"] == operation.Name &&
					rt.Metric["net_peer_name"] == operation.NetPeerName &&
					rt.Metric["rpc_system"] == operation.RPCSystem {
					quantile, ok := rt.Metric["quantile"]
					if !ok {
						continue // skip if quantile is not present
					}
					if valStr, ok := rt.Value[1].(string); ok {
						if val, err := strconv.ParseFloat(valStr, 64); err == nil {
							// Update the response time for the corresponding quantile
							operation.ResponseTime[quantile] = val
						}
					}
				}
			}
			// Find matching error rate data
			for _, er := range httpErrorRateRaw {
				if er.Metric["span_name"] == operation.Name &&
					er.Metric["net_peer_name"] == operation.NetPeerName &&
					er.Metric["rpc_system"] == operation.RPCSystem {
					if valStr, ok := er.Value[1].(string); ok {
						if errorRateVal, err := strconv.ParseFloat(valStr, 64); err == nil {
							operation.ErrorRate = errorRateVal
							operation.ErrorPercent = errorRateVal
						}
					}
				}
			}
			operationsSummary = append(operationsSummary, operation)
		}
		// add messaging operations
		for _, r := range messagingThroughputRaw {
			// Extract operation details
			operation := ServiceOperationSummary{
				Name:            r.Metric["span_name"],
				ServiceName:     serviceName,
				Env:             envDisplay,
				MessagingSystem: r.Metric["messaging_system"],
				NetPeerName:     r.Metric["net_peer_name"],
				RPCSystem:       r.Metric["rpc_system"],
				Throughput:      0, // default to 0, will be updated later
				ErrorRate:       0, // default to 0, will be updated later
				ResponseTime: map[string]float64{
					"p95": 0, // default to 0, will be updated later
					"p90": 0,
					"p50": 0,
					"avg": 0,
					"max": 0,
				},
				ErrorPercent: 0, // default to 0, will be updated later
			}
			if valStr, ok := r.Value[1].(string); ok {
				if throughputVal, err := strconv.ParseFloat(valStr, 64); err == nil {
					operation.Throughput = throughputVal
				}
			}
			// Find matching response time data
			for _, rt := range messagingRespTimeRaw {
				if rt.Metric["span_name"] == operation.Name &&
					rt.Metric["messaging_system"] == operation.MessagingSystem &&
					rt.Metric["net_peer_name"] == operation.NetPeerName &&
					rt.Metric["rpc_system"] == operation.RPCSystem {
					quantile, ok := rt.Metric["quantile"]
					if !ok {
						continue // skip if quantile is not present
					}
					if valStr, ok := rt.Value[1].(string); ok {
						if val, err := strconv.ParseFloat(valStr, 64); err == nil {
							// Update the response time for the corresponding quantile
							operation.ResponseTime[quantile] = val
						}
					}
				}
			}
			// Find matching error rate data
			for _, er := range messagingErrorRateRaw {
				if er.Metric["span_name"] == operation.Name &&
					er.Metric["messaging_system"] == operation.MessagingSystem &&
					er.Metric["net_peer_name"] == operation.NetPeerName &&
					er.Metric["rpc_system"] == operation.RPCSystem {
					if valStr, ok := er.Value[1].(string); ok {
						if errorRateVal, err := strconv.ParseFloat(valStr, 64); err == nil {
							operation.ErrorRate = errorRateVal
							operation.ErrorPercent = errorRateVal
						}
					}
				}
			}
			operationsSummary = append(operationsSummary, operation)
		}
		// Prepare the final response structure
		details := ServiceOperationsSummaryResponse{
			ServiceName:  serviceName,
			Env:          envDisplay,
			EnvRequested: envRequested(env, envDisplay),
			Operations:   operationsSummary,
		}
		if args.Limit != nil {
			total := len(details.Operations)
			details.TotalOperations = &total
			slices.SortStableFunc(details.Operations, func(a, b ServiceOperationSummary) int {
				return cmp.Or(cmp.Compare(b.Throughput, a.Throughput), cmp.Compare(a.Name, b.Name), cmp.Compare(a.DBSystem, b.DBSystem), cmp.Compare(a.MessagingSystem, b.MessagingSystem), cmp.Compare(a.RPCSystem, b.RPCSystem), cmp.Compare(a.NetPeerName, b.NetPeerName))
			})
			details.Operations = details.Operations[:min(*args.Limit, total)]
		}
		if len(operationsSummary) == 0 {
			details.Hint = apmEmptyAdvice(
				"operations",
				apmGuidanceArgs{
					serviceName: serviceName,
					env:         literalEnv,
					startUnix:   startTimeParam,
					endUnix:     endTimeParam,
				},
				"confirm the service emits APM server spans",
				"try get_service_profile for the service before choosing log or trace tools",
			)
		}
		// Return the response
		resultJSON, err := json.Marshal(details)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		// Build deep link URL
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		dashboardURL := dlBuilder.BuildAPMServiceLink(startTimeParam*1000, endTimeParam*1000, serviceName, deeplink.APMCatalogEnvExact(literalEnv), "operations")

		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(resultJSON),
				},
			},
		}, nil, nil
	}
}
