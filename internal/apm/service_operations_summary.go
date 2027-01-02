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
	Limit           *int    `json:"limit,omitempty" jsonschema:"Top N by throughput (requests/min); omit for latency/p95. Default all."`
	ServiceName     string  `json:"service_name" jsonschema:"(Required) Service name"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start, default end minus lookback"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end, default start plus lookback or now"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, max 527040, default 60). Still checked with both bounds."`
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
	OperationType   string             `json:"operation_type,omitempty"`
	DBSystem        string             `json:"db_system,omitempty"`
	MessagingSystem string             `json:"messaging_system,omitempty"`
	NetPeerName     string             `json:"net_peer_name,omitempty"`
	RPCSystem       string             `json:"rpc_system,omitempty"`
	Throughput      float64            `json:"throughput" jsonschema:"Requests per minute in the query window"`
	ErrorRate       float64            `json:"error_rate" jsonschema:"Errors as a percentage of requests"`
	ResponseTime    map[string]float64 `json:"response_time" jsonschema:"Latency values in milliseconds, keyed by percentile"`
	ErrorPercent    float64            `json:"error_percent" jsonschema:"Errors as a percentage of requests"`
	URL             string             `json:"url,omitempty"`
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
		queries := []string{
			fmt.Sprintf(
				`sum by (span_name, rpc_system, span_kind)(sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}[%s])) / %d`,
				escSvc, escEnv, timeRange, windowMin,
			),
			fmt.Sprintf(
				`quantile_over_time(0.95, (sum by (quantile, span_name, rpc_system, span_kind) (trace_endpoint_duration{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}))[%s:1m])`,
				escSvc, escEnv, timeRange,
			),
			fmt.Sprintf(
				`100 * (sum by (span_name, rpc_system, span_kind) (sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s", http_status_code=~'4.*|5.*'}[%s])) / %d) / (sum by (span_name, rpc_system, span_kind) (sum_over_time(trace_endpoint_count{service_name="%s", span_kind='SPAN_KIND_SERVER', env=~"%s"}[%s])) / %d)`,
				escSvc, escEnv, timeRange, windowMin,
				escSvc, escEnv, timeRange, windowMin,
			),
			fmt.Sprintf(
				`sum by (span_name, db_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", span_kind='SPAN_KIND_CLIENT', db_system!='', env=~"%s"}[%s])) / %d`,
				escSvc, escEnv, timeRange, windowMin,
			),
			fmt.Sprintf(
				`quantile_over_time(0.95, (sum by (quantile, span_name, db_system, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", span_kind='SPAN_KIND_CLIENT', db_system!='', env=~"%s"}))[%s:1m])`,
				escSvc, escEnv, timeRange,
			),
			fmt.Sprintf(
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
			fmt.Sprintf(
				`sum by(span_name, db_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", span_kind='SPAN_KIND_CLIENT', env=~"%s"}[%s])) / %d`,
				escSvc, escEnv, timeRange, windowMin,
			),
			fmt.Sprintf(
				`quantile_over_time(0.95, (sum by (quantile, span_name, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", span_kind='SPAN_KIND_CLIENT', env=~"%s"}))[%s:1m])`,
				escSvc, escEnv, timeRange,
			),
			fmt.Sprintf(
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
			fmt.Sprintf(
				`sum by(span_name, messaging_system, net_peer_name, rpc_system, span_kind)(sum_over_time(trace_client_count{service_name="%s", messaging_system!='', span_kind='SPAN_KIND_PRODUCER', env=~"%s"}[%s])) / %d`,
				escSvc, escEnv, timeRange, windowMin,
			),
			fmt.Sprintf(
				`quantile_over_time(0.95, (sum by (quantile, span_name, messaging_system, net_peer_name, rpc_system, span_kind) (trace_client_duration{service_name="%s", messaging_system!='', span_kind='SPAN_KIND_PRODUCER', env=~"%s"}))[%s:1m])`,
				escSvc, escEnv, timeRange,
			),
			fmt.Sprintf(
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
		}
		fetcher := promInstantFetcher{client: client, cfg: cfg, op: "service operations summary", endTime: endTimeParam}
		results, err := fetcher.fetchAll(ctx, queries)
		if err != nil {
			return nil, nil, err
		}
		promResp, respTimeRaw, errorRateRaw := results[0], results[1], results[2]
		dbThroughputRaw, dbRespTimeRaw, dbErrorRateRaw := results[3], results[4], results[5]
		httpThroughputRaw, httpRespTimeRaw, httpErrorRateRaw := results[6], results[7], results[8]
		messagingThroughputRaw, messagingRespTimeRaw, messagingErrorRateRaw := results[9], results[10], results[11]

		totalCap := len(promResp) + len(dbThroughputRaw) + len(httpThroughputRaw) + len(messagingThroughputRaw)
		operationsSummary := make([]ServiceOperationSummary, 0, totalCap)
		operationsSummary = append(operationsSummary, buildCategoryOperations(opCategoryInput{
			serviceName:   serviceName,
			envDisplay:    envDisplay,
			operationType: "httpServer",
			throughput:    promResp,
			respTimes:     respTimeRaw,
			errorRates:    errorRateRaw,
			keyFn: func(m map[string]string) opJoinKey {
				return opJoinKey{spanName: m["span_name"], rpcSystem: m["rpc_system"]}
			},
			applyLabels: func(op *ServiceOperationSummary, m map[string]string) {
				op.RPCSystem = m["rpc_system"]
				if opType := operationTypeFromMetric(m); opType != "" {
					op.OperationType = opType
				}
			},
		})...)
		operationsSummary = append(operationsSummary, buildCategoryOperations(opCategoryInput{
			serviceName:   serviceName,
			envDisplay:    envDisplay,
			operationType: "database",
			throughput:    dbThroughputRaw,
			respTimes:     dbRespTimeRaw,
			errorRates:    dbErrorRateRaw,
			keyFn: func(m map[string]string) opJoinKey {
				return opJoinKey{spanName: m["span_name"], dbSystem: m["db_system"], netPeerName: m["net_peer_name"]}
			},
			applyLabels: func(op *ServiceOperationSummary, m map[string]string) {
				op.DBSystem = m["db_system"]
				op.NetPeerName = m["net_peer_name"]
			},
		})...)
		operationsSummary = append(operationsSummary, buildCategoryOperations(opCategoryInput{
			serviceName:   serviceName,
			envDisplay:    envDisplay,
			operationType: "httpClient",
			throughput:    httpThroughputRaw,
			respTimes:     httpRespTimeRaw,
			errorRates:    httpErrorRateRaw,
			keyFn: func(m map[string]string) opJoinKey {
				return opJoinKey{spanName: m["span_name"], netPeerName: m["net_peer_name"], rpcSystem: m["rpc_system"]}
			},
			// This query filters only on span kind, so it also returns
			// database and gRPC spans: classify each row by its labels.
			applyLabels: func(op *ServiceOperationSummary, m map[string]string) {
				op.DBSystem = m["db_system"]
				op.NetPeerName = m["net_peer_name"]
				op.RPCSystem = m["rpc_system"]
				op.OperationType = cmp.Or(operationTypeFromMetric(m), op.OperationType)
			},
		})...)
		operationsSummary = append(operationsSummary, buildCategoryOperations(opCategoryInput{
			serviceName:   serviceName,
			envDisplay:    envDisplay,
			operationType: "messagingProducer",
			throughput:    messagingThroughputRaw,
			respTimes:     messagingRespTimeRaw,
			errorRates:    messagingErrorRateRaw,
			keyFn: func(m map[string]string) opJoinKey {
				return opJoinKey{
					spanName:        m["span_name"],
					messagingSystem: m["messaging_system"],
					netPeerName:     m["net_peer_name"],
					rpcSystem:       m["rpc_system"],
				}
			},
			applyLabels: func(op *ServiceOperationSummary, m map[string]string) {
				op.MessagingSystem = m["messaging_system"]
				op.NetPeerName = m["net_peer_name"]
				op.RPCSystem = m["rpc_system"]
			},
		})...)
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
			if *args.Limit < total {
				details.Hint = "limit kept the busiest operations by requests per minute; to rank by latency or errors, omit limit and sort all operations"
			}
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
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		catalogEnv := deeplink.APMCatalogEnvExact(literalEnv)
		dashboardURL := dlBuilder.BuildServiceOperationsLink(startTimeParam*1000, endTimeParam*1000, serviceName, catalogEnv)
		opLinks := attachOperationDetailLinks(dlBuilder, startTimeParam*1000, endTimeParam*1000, serviceName, catalogEnv, details.Operations)

		// Marshal after attaching per-item URLs for the top linked operations so Code Mode and Supervisor both see them.
		resultJSON, err := json.Marshal(details)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		return &mcp.CallToolResult{
			Meta: deeplink.ToMetaWithLinks(dashboardURL, opLinks),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(resultJSON),
				},
			},
		}, nil, nil
	}
}

type opJoinKey struct {
	spanName        string
	dbSystem        string
	messagingSystem string
	netPeerName     string
	rpcSystem       string
}

type opCategoryInput struct {
	serviceName   string
	envDisplay    string
	operationType string
	throughput    apiPromInstantResp
	respTimes     apiPromInstantResp
	errorRates    apiPromInstantResp
	keyFn         func(map[string]string) opJoinKey
	applyLabels   func(*ServiceOperationSummary, map[string]string)
}

func attachOperationDetailLinks(
	dlBuilder *deeplink.Builder,
	fromMs, toMs int64,
	serviceName, catalogEnv string,
	operations []ServiceOperationSummary,
) []deeplink.LinkEntry {
	opLinks := make([]deeplink.LinkEntry, 0, min(len(operations), deeplink.MaxAttachedLinks))
	seenURLs := make(map[string]struct{}, deeplink.MaxAttachedLinks)
	for i := range operations {
		op := &operations[i]
		opURL := dlBuilder.BuildOperationDetailLink(fromMs, toMs, deeplink.OperationIdentity{
			Service:        serviceName,
			Env:            catalogEnv,
			Operation:      op.Name,
			OperationType:  op.OperationType,
			OperationName:  op.Name,
			OperationValue: operationValueFor(op.DBSystem, op.MessagingSystem, op.RPCSystem),
			NetPeerName:    op.NetPeerName,
		})
		if opURL == "" {
			continue
		}
		if _, exists := seenURLs[opURL]; exists {
			op.URL = opURL
			continue
		}
		if len(opLinks) >= deeplink.MaxAttachedLinks {
			break
		}
		seenURLs[opURL] = struct{}{}
		op.URL = opURL
		opLinks = append(opLinks, deeplink.LinkEntry{
			Label:  op.Name,
			URL:    opURL,
			Target: "operation.detail",
		})
	}
	return opLinks
}

func operationValueFor(dbSystem, messagingSystem, rpcSystem string) string {
	switch {
	case dbSystem != "":
		return dbSystem
	case messagingSystem != "":
		return messagingSystem
	case rpcSystem != "":
		return rpcSystem
	default:
		return ""
	}
}

func indexOpRespTimes(raw apiPromInstantResp, keyFn func(map[string]string) opJoinKey) map[opJoinKey]map[string]float64 {
	indexed := make(map[opJoinKey]map[string]float64, len(raw)/5)
	for _, rt := range raw {
		quantile, ok := rt.Metric["quantile"]
		if !ok {
			continue
		}
		valStr, ok := rt.Value[1].(string)
		if !ok {
			continue
		}
		val, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			continue
		}
		k := keyFn(rt.Metric)
		qs := indexed[k]
		if qs == nil {
			qs = make(map[string]float64, 5)
			indexed[k] = qs
		}
		qs[quantile] = val
	}
	return indexed
}

func indexOpErrorRates(raw apiPromInstantResp, keyFn func(map[string]string) opJoinKey) map[opJoinKey]float64 {
	indexed := make(map[opJoinKey]float64, len(raw))
	for _, er := range raw {
		valStr, ok := er.Value[1].(string)
		if !ok {
			continue
		}
		val, err := strconv.ParseFloat(valStr, 64)
		if err != nil {
			continue
		}
		indexed[keyFn(er.Metric)] = val
	}
	return indexed
}

func buildCategoryOperations(in opCategoryInput) []ServiceOperationSummary {
	respTimeByKey := indexOpRespTimes(in.respTimes, in.keyFn)
	errorRateByKey := indexOpErrorRates(in.errorRates, in.keyFn)
	ops := make([]ServiceOperationSummary, 0, len(in.throughput))
	for _, r := range in.throughput {
		k := in.keyFn(r.Metric)
		rt := map[string]float64{
			"p95": 0,
			"p90": 0,
			"p50": 0,
			"avg": 0,
			"max": 0,
		}
		for q, val := range respTimeByKey[k] {
			rt[q] = val
		}
		op := ServiceOperationSummary{
			Name:          k.spanName,
			ServiceName:   in.serviceName,
			Env:           in.envDisplay,
			OperationType: in.operationType,
			ResponseTime:  rt,
		}
		if in.applyLabels != nil {
			in.applyLabels(&op, r.Metric)
		}
		if valStr, ok := r.Value[1].(string); ok {
			if throughputVal, err := strconv.ParseFloat(valStr, 64); err == nil {
				op.Throughput = throughputVal
			}
		}
		if errorRateVal, ok := errorRateByKey[k]; ok {
			op.ErrorRate = errorRateVal
			op.ErrorPercent = errorRateVal
		}
		ops = append(ops, op)
	}
	return ops
}
