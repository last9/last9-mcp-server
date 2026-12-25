package apm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

const apmPromQueryMaxConcurrency = 6

const (
	serviceSummaryDefaultEnv     = ".*"
	serviceSummaryDefaultLimit   = 10
	serviceSummaryMaxLimit       = 100
	serviceSummarySpanKind       = `span_kind="SPAN_KIND_SERVER"`
	serviceSummaryGRPCMatcher    = `grpc_status_code!="",grpc_status_code!~"^(0|OK)$"`
	serviceSummaryCoverage       = "Ranking covers APM server-span metrics only. Log-only services are absent from rows, not listed as zero. Dual-instrumented services (multiple l9_source series for the same service and env) are summed together, so request_count and class counts can be inflated versus a single instrumentation source."
	serviceSummarySortRequest    = "request_count"
	serviceSummarySortRPM        = "throughput_rpm"
	serviceSummarySort4xx        = "http_4xx_count"
	serviceSummarySort5xx        = "http_5xx_count"
	serviceSummarySortGRPC       = "grpc_error_count"
	serviceSummaryFingerprintEnv = "<env>"
	serviceSummaryMetric         = "trace_endpoint_count"
	serviceSummaryScopedHint     = "These are counts for one service. For its latency, apdex and error rate, call get_service_performance_details with the same service_name."
)

// ServiceSummarySeries selects the server-span series get_service_summary
// ranks, across every env.
const ServiceSummarySeries = serviceSummaryMetric + "{" + serviceSummarySpanKind + "}"

type ServiceSummaryRow struct {
	Rank           int     `json:"rank"`
	Service        string  `json:"service"`
	Env            string  `json:"env"`
	RequestCount   float64 `json:"request_count" jsonschema:"Requests in the query window"`
	ThroughputRPM  float64 `json:"throughput_rpm" jsonschema:"Requests per minute in the query window"`
	HTTP4xxCount   float64 `json:"http_4xx_count" jsonschema:"HTTP 4xx responses in the query window"`
	HTTP5xxCount   float64 `json:"http_5xx_count" jsonschema:"HTTP 5xx responses in the query window"`
	GRPCErrorCount float64 `json:"grpc_error_count" jsonschema:"gRPC error responses in the query window"`
	URL            string  `json:"url,omitempty" jsonschema:"Deep link to this service in the Last9 APM catalog"`
}

type ServiceSummaryResult struct {
	Rows             []ServiceSummaryRow `json:"rows"`
	SortBy           string              `json:"sort_by"`
	Limit            int                 `json:"limit"`
	RowCount         int                 `json:"row_count"`
	MatchedCount     int                 `json:"matched_count"`
	Truncated        bool                `json:"truncated"`
	StartTime        string              `json:"start_time"`
	EndTime          string              `json:"end_time"`
	WindowMinutes    int                 `json:"window_minutes" jsonschema:"Query window duration in minutes"`
	EnvScope         string              `json:"env_scope"`
	SortKeyUnit      string              `json:"sort_key_unit"`
	QueryFingerprint string              `json:"query_fingerprint"`
	Coverage         string              `json:"coverage"`
	Hint             string              `json:"hint,omitempty"`
}

type ServiceSummaryArgs struct {
	ServiceName     string  `json:"service_name,omitempty" jsonschema:"Exact service. Omit for all."`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start. Both bounds override lookback."`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end. A single bound uses lookback for the other."`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Relative minutes (min 1, default 60)"`
	Env             string  `json:"env,omitempty" jsonschema:"Environment PromQL regex (default: .*). Exact one-env match needs anchors (e.g. ^prod$). Invalid regex is rejected before querying."`
	SortBy          string  `json:"sort_by,omitempty" jsonschema:"Sort key. Allowed: request_count (default), throughput_rpm, http_4xx_count, http_5xx_count, grpc_error_count. throughput_rpm ranks identically to request_count. Unknown values including errors, error_rate, and 5xx are rejected."`
	Limit           int     `json:"limit,omitempty" jsonschema:"Max rows (default 10 for omitted or 0, negative invalid, clamps to 100)"`
}

type serviceSummaryClass struct {
	key          string
	extraMatcher string
	set          func(*ServiceSummaryRow, float64)
}

type serviceSummarySortSpec struct {
	key   string
	unit  string
	value func(ServiceSummaryRow) float64
}

var serviceSummaryQueried = []serviceSummaryClass{
	{serviceSummarySortRequest, "", func(r *ServiceSummaryRow, v float64) { r.RequestCount += v }},
	{serviceSummarySort4xx, `http_status_code=~"4.*"`, func(r *ServiceSummaryRow, v float64) { r.HTTP4xxCount += v }},
	{serviceSummarySort5xx, `http_status_code=~"5.*"`, func(r *ServiceSummaryRow, v float64) { r.HTTP5xxCount += v }},
	{serviceSummarySortGRPC, serviceSummaryGRPCMatcher, func(r *ServiceSummaryRow, v float64) { r.GRPCErrorCount += v }},
}

var serviceSummarySortSpecs = []serviceSummarySortSpec{
	{serviceSummarySortRequest, "count", func(r ServiceSummaryRow) float64 { return r.RequestCount }},
	{serviceSummarySortRPM, "rpm", func(r ServiceSummaryRow) float64 { return r.ThroughputRPM }},
	{serviceSummarySort4xx, "count", func(r ServiceSummaryRow) float64 { return r.HTTP4xxCount }},
	{serviceSummarySort5xx, "count", func(r ServiceSummaryRow) float64 { return r.HTTP5xxCount }},
	{serviceSummarySortGRPC, "count", func(r ServiceSummaryRow) float64 { return r.GRPCErrorCount }},
}

func NewServiceSummaryHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ServiceSummaryArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args ServiceSummaryArgs) (*mcp.CallToolResult, any, error) {
		serviceName, err := resolveServiceSummaryServiceName(args.ServiceName)
		if err != nil {
			return nil, nil, err
		}
		args.ServiceName = serviceName
		sortSpec, err := resolveServiceSummarySortBy(args.SortBy)
		if err != nil {
			return nil, nil, err
		}
		limit, err := resolveServiceSummaryLimit(args.Limit)
		if err != nil {
			return nil, nil, err
		}

		startTimeParam, endTimeParam, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
		if err != nil {
			return nil, nil, err
		}

		envScope, envMatcher, err := serviceSummaryEnvMatcher(args.Env)
		if err != nil {
			return nil, nil, err
		}
		matcher, fingerprintMatcher := envMatcher, fmt.Sprintf(`env=~"%s"`, serviceSummaryFingerprintEnv)
		if args.ServiceName != "" {
			matcher += fmt.Sprintf(`,service_name="%s"`, utils.EscapePromQLLabel(args.ServiceName))
			fingerprintMatcher += `,service_name="<service>"`
		}
		windowMin := intervalMinutes(startTimeParam, endTimeParam)
		// Stamp the interval that was actually summed (PromQL [Nm] rounds up),
		// not only the caller-requested bounds.
		queriedStart := endTimeParam - int64(windowMin)*60

		joined, err := summarizeServiceCounts(ctx, client, cfg, serviceCountScope{matcher: matcher, windowMin: windowMin, end: endTimeParam})
		if err != nil {
			return nil, nil, err
		}

		rows := make([]ServiceSummaryRow, 0, len(joined))
		for _, row := range joined {
			row.ThroughputRPM = row.RequestCount / float64(windowMin)
			rows = append(rows, *row)
		}

		sort.SliceStable(rows, func(i, j int) bool {
			vi := sortSpec.value(rows[i])
			vj := sortSpec.value(rows[j])
			if vi != vj {
				return vi > vj
			}
			return identityLess(rows[i].Service, rows[i].Env, rows[j].Service, rows[j].Env)
		})

		matchedCount := len(rows)
		truncated := matchedCount > limit
		if truncated {
			rows = rows[:limit]
		}
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		for i := range rows {
			rows[i].Rank = i + 1
			rows[i].URL = dlBuilder.BuildAPMServiceLink(
				queriedStart*1000, endTimeParam*1000, rows[i].Service, deeplink.APMCatalogEnvExact(rows[i].Env), "",
			)
		}

		result := ServiceSummaryResult{
			Rows:             rows,
			SortBy:           sortSpec.key,
			Limit:            limit,
			RowCount:         len(rows),
			MatchedCount:     matchedCount,
			Truncated:        truncated,
			StartTime:        time.Unix(queriedStart, 0).UTC().Format(time.RFC3339),
			EndTime:          time.Unix(endTimeParam, 0).UTC().Format(time.RFC3339),
			WindowMinutes:    windowMin,
			EnvScope:         envScope,
			SortKeyUnit:      sortSpec.unit,
			QueryFingerprint: serviceSummaryFingerprint(fingerprintMatcher, windowMin),
			Coverage:         serviceSummaryCoverage,
		}
		if len(rows) == 0 {
			// envScope is never empty, so the shared advice already asks to verify env.
			result.Hint = apmEmptyAdvice(
				"APM services",
				apmGuidanceArgs{serviceName: args.ServiceName, env: envScope, startUnix: queriedStart, endUnix: endTimeParam},
				"confirm services emit APM server spans",
			)
		} else if truncated {
			result.Hint = utils.TruncatedResultAdvice(utils.TruncatedResultOptions{
				Subject:  "services",
				Returned: len(rows),
				Total:    matchedCount,
				MaxLimit: serviceSummaryMaxLimit,
			})
		} else if args.ServiceName != "" {
			result.Hint = serviceSummaryScopedHint
		}

		returnText, err := json.Marshal(result)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		// Regex env → literal only for ^name$; BuildAPMServiceLink treats env as exact.
		dashboardURL := dlBuilder.BuildAPMServiceLink(queriedStart*1000, endTimeParam*1000, args.ServiceName, deeplink.APMCatalogEnvFromRegex(envScope), "")

		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(returnText),
				},
			},
		}, nil, nil
	}
}

type serviceCountScope struct {
	matcher   string
	windowMin int
	end       int64
}

// summarizeServiceCounts runs every serviceSummaryQueried class over scope and
// joins the results per (service, env).
func summarizeServiceCounts(ctx context.Context, client *http.Client, cfg models.Config, scope serviceCountScope) (map[string]*ServiceSummaryRow, error) {
	queries := make([]promInstantQuery, len(serviceSummaryQueried))
	for i, class := range serviceSummaryQueried {
		queries[i] = promInstantQuery{
			op:    "service summary " + class.key,
			query: class.query(scope.matcher, scope.windowMin),
		}
	}
	seriesList, err := fetchPromInstantBatch(ctx, client, promInstantBatchInput{
		cfg:     cfg,
		endTime: scope.end,
		queries: queries,
	})
	if err != nil {
		return nil, err
	}
	joined := map[string]*ServiceSummaryRow{}
	for i, class := range serviceSummaryQueried {
		if err := mergeServiceSummarySeries(joined, seriesList[i], class.set); err != nil {
			return nil, err
		}
	}
	return joined, nil
}

type promInstantQuery struct {
	op    string
	query string
}

type promInstantBatchInput struct {
	cfg     models.Config
	endTime int64
	queries []promInstantQuery
}

func fetchPromInstantBatch(ctx context.Context, client *http.Client, in promInstantBatchInput) ([]apiPromInstantResp, error) {
	results := make([]apiPromInstantResp, len(in.queries))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(apmPromQueryMaxConcurrency)
	for i, q := range in.queries {
		g.Go(func() error {
			series, err := fetchPromInstantSeries(gctx, client, in.cfg, q.op, q.query, in.endTime)
			if err != nil {
				return err
			}
			results[i] = series
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return results, nil
}

func (c serviceSummaryClass) query(envMatcher string, windowMin int) string {
	return serviceSummaryCountQuery(envMatcher, windowMin, c.extraMatcher)
}

// resolveServiceSummaryServiceName trims a pasted service name. A blank one is
// refused rather than read as "all services", so a scoped call never ranks the fleet.
func resolveServiceSummaryServiceName(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" && name != "" {
		return "", fmt.Errorf("service_name is blank; omit it to rank all services")
	}
	return trimmed, nil
}

func resolveServiceSummarySortBy(sortBy string) (serviceSummarySortSpec, error) {
	if sortBy == "" {
		sortBy = serviceSummarySortRequest
	}
	for _, spec := range serviceSummarySortSpecs {
		if spec.key == sortBy {
			return spec, nil
		}
	}
	return serviceSummarySortSpec{}, fmt.Errorf("sort_by %q is not allowed; use one of: %s", sortBy, serviceSummaryAllowedSortBy())
}

func serviceSummaryAllowedSortBy() string {
	keys := make([]string, 0, len(serviceSummarySortSpecs))
	for _, spec := range serviceSummarySortSpecs {
		keys = append(keys, spec.key)
	}
	return strings.Join(keys, ", ")
}

func resolveServiceSummaryLimit(limit int) (int, error) {
	if limit == 0 {
		return serviceSummaryDefaultLimit, nil
	}
	if limit < 1 {
		return 0, fmt.Errorf("limit must be omitted, 0 (default %d), or >= 1; got %d", serviceSummaryDefaultLimit, limit)
	}
	if limit > serviceSummaryMaxLimit {
		return serviceSummaryMaxLimit, nil
	}
	return limit, nil
}

func serviceSummaryEnvMatcher(env string) (scope, matcher string, err error) {
	if env == "" {
		env = serviceSummaryDefaultEnv
	}
	if _, err := regexp.Compile(env); err != nil {
		return "", "", fmt.Errorf("env %q is not a valid regular expression: %w", env, err)
	}
	return env, fmt.Sprintf(`env=~"%s"`, utils.EscapePromQLLabel(env)), nil
}

func serviceSummaryCountQuery(envMatcher string, windowMin int, extraMatcher string) string {
	matchers := envMatcher + "," + serviceSummarySpanKind
	if extraMatcher != "" {
		matchers += "," + extraMatcher
	}
	return fmt.Sprintf("sum by (service_name, env)(sum_over_time(%s{%s}[%dm]))", serviceSummaryMetric, matchers, windowMin)
}

func serviceSummaryFingerprint(matcher string, windowMin int) string {
	parts := make([]string, 0, len(serviceSummaryQueried))
	for _, class := range serviceSummaryQueried {
		parts = append(parts, class.query(matcher, windowMin))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])
}

func intervalMinutes(startUnix, endUnix int64) int {
	start := time.Unix(startUnix, 0).UTC()
	end := time.Unix(endUnix, 0).UTC()
	d := end.Sub(start)
	minutes := int(d.Minutes())
	if d%time.Minute != 0 {
		minutes++
	}
	if minutes <= 0 {
		minutes = 1
	}
	return minutes
}

func fetchPromInstantSeries(ctx context.Context, client *http.Client, cfg models.Config, op, query string, endTime int64) (apiPromInstantResp, error) {
	httpResp, err := utils.MakePromInstantAPIQuery(ctx, client, query, endTime, cfg)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		return nil, promErr(httpResp, op)
	}
	var parsed apiPromInstantResp
	if err := json.NewDecoder(httpResp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("failed to decode %s: %w", op, err)
	}
	return parsed, nil
}

func mergeServiceSummarySeries(joined map[string]*ServiceSummaryRow, series apiPromInstantResp, set func(*ServiceSummaryRow, float64)) error {
	for _, r := range series {
		serviceName := r.Metric["service_name"]
		if serviceName == "" {
			continue
		}
		val, err := parsePromInstantValue(r.Value)
		if err != nil {
			return err
		}
		if math.IsNaN(val) || math.IsInf(val, 0) {
			// Non-finite samples are not rankable; skip rather than failing the
			// whole fleet response or poisoning sort order.
			continue
		}
		env := r.Metric["env"]
		key := identityKey(serviceName, env)
		row, ok := joined[key]
		if !ok {
			row = &ServiceSummaryRow{Service: serviceName, Env: env}
			joined[key] = row
		}
		set(row, val)
	}
	return nil
}

func parsePromInstantValue(value []any) (float64, error) {
	if len(value) < 2 {
		return 0, fmt.Errorf("prometheus instant sample is missing a value")
	}
	switch v := value[1].(type) {
	case string:
		val, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, fmt.Errorf("prometheus instant sample value %q is not a number: %w", v, err)
		}
		return val, nil
	case float64:
		return v, nil
	default:
		return 0, fmt.Errorf("prometheus instant sample value is not a string or number")
	}
}
