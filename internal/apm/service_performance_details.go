package apm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// get_service_performance_details used to reuse the full requested
// window as the inner PromQL range-vector selector on ~9 sub-queries
// (e.g. rate(x[<full window>])), which makes the backend rescan the entire
// window's raw samples per output step. That crashes/OOMs the backend for
// windows wider than ~1-2 weeks. Confirmed via direct backend testing:
//   - the backend hard-caps a single query's outer range at 35 days (HTTP
//     422 "Too many samples queried" just past that).
//   - splitting a wider outer window into <=35-day chunks and querying each
//     with a step-derived inner selector works cleanly.
//
// $__rate_interval resolves to max(step + scrape, 4 x scrape), so a selector
// is never narrower than its step (overlap stays near 1x) and never narrower
// than the scrape interval — the second floor is what keeps a narrow window's
// rate() from returning nothing. Measured against the backend, not assumed.
const (
	// maxServicePerformanceWindowDays is NOT a data-retention cutoff — a
	// chunk entirely outside retention just comes back empty from the
	// backend, which chunking already handles fine. This is purely a
	// call-count/latency guard: each chunk costs up to ~9 backend calls, so
	// this bounds how many chunks (and how long) a single tool call can take.
	maxServicePerformanceWindowDays = 366
	// perfDetailsMaxChunkDays is the backend's confirmed hard per-query range
	// cap. Windows wider than this are split into consecutive chunks of at
	// most this many days.
	perfDetailsMaxChunkDays = 35
	// perfDetailsDefaultTopN is the default number of entries returned for
	// the three top-k fields (top_operations_by_response_time,
	// top_operations_by_error_rate, top_errors) when top_n is unset/zero.
	perfDetailsDefaultTopN = 10
	// perfAvailabilityNoData is the availability query's value for buckets
	// with no server spans; the summary counts it as missing, not as 0%.
	perfAvailabilityNoData = -999
	// perfDetailsMaxTopN caps top_n so a huge requested value can't blow up
	// the backend topk()/over-fetch cost (e.g. topk(2000000, ...) for
	// top_n: 1000000). Clamps down rather than erroring, matching the
	// clamp-not-error precedent in service_summary.go's serviceSummaryMaxLimit.
	perfDetailsMaxTopN = 100
	// perfDetailsMaxConcurrency bounds how many chunks are fanned out to the
	// backend in parallel, matching the small bounded concurrency other
	// chunked callers (get_logs/get_traces) use.
	perfDetailsMaxConcurrency = 5
	// Caps output timestamps per series per chunk. Only safe because every
	// rate() selector is sized from the resulting step via $__rate_interval;
	// the apdex and response-time queries carry no rate() and just resolve as
	// last-value at the wider step. The cap only binds past ~3h20m of window,
	// and applies per chunk - a chunked window merges to ~200 x chunk count.
	perfDetailsMaxDataPoints = 200
)

// TopOperationItem preserves structured operation identity and its deep link
// before flattening into legacy single-key display maps.
type TopOperationItem struct {
	DisplayKey     string  `json:"display_key"`
	Operation      string  `json:"operation"`
	OperationType  string  `json:"operation_type,omitempty"`
	OperationName  string  `json:"operation_name,omitempty"`
	OperationValue string  `json:"operation_value,omitempty"`
	NetPeerName    string  `json:"net_peer_name,omitempty"`
	Value          float64 `json:"value"`
	URL            string  `json:"url,omitempty"`
}

type TopOperationItems struct {
	ByResponseTime []TopOperationItem `json:"by_response_time,omitempty"`
	ByErrorRate    []TopOperationItem `json:"by_error_rate,omitempty"`
}

type ServicePerformanceDetails struct {
	ServiceName   string       `json:"service_name"`
	Env           string       `json:"env"`
	EnvRequested  string       `json:"env_requested,omitempty"`
	Throughput    []TimeSeries `json:"throughput"` // by status code
	ErrorRate     []TimeSeries `json:"error_rate"` // by status code
	ErrorPercent  []TimeSeries `json:"error_percentage"`
	ResponseTimes []TimeSeries `json:"response_times"` // p50, p90, p95, avg, max
	ApdexScore    []TimeSeries `json:"apdex_score"`
	Availability  []TimeSeries `json:"availability"`
	TopOperations struct {
		ByResponseTime []map[string]float64 `json:"by_response_time"`
		ByErrorRate    []map[string]int64   `json:"by_error_rate"`
	} `json:"top_operations"`
	TopOperationItems TopOperationItems  `json:"top_operation_items,omitzero"`
	TopErrors         []map[string]int64 `json:"top_errors"`
	PartialErrors     []string           `json:"partial_errors,omitempty"`
}

type perfDetailsChunk struct {
	start int64
	end   int64
}

// splitIntoPerfDetailsChunks splits [start, end) into as-close-to-equal-width
// consecutive chunks (all within 1 second of each other), each no wider than
// perfDetailsMaxChunkDays. Chunk boundaries are inclusive on both ends (chunk
// N's end equals chunk N+1's start), matching how the range-query results at
// those boundaries overlap.
//
// Equal widths matter beyond just call-count: the backend derives each
// chunk's output step server-side from the `window` param sent with that
// chunk's query (no explicit step is sent), so unequal chunk widths can come
// back on different-resolution time grids, breaking the boundary dedup in
// mergeChunkedSeries. Splitting into "as many full-width chunks as fit, then
// a narrower remainder" (the old behavior) produces exactly that mismatch.
func splitIntoPerfDetailsChunks(start, end int64) []perfDetailsChunk {
	const maxChunkSeconds = int64(perfDetailsMaxChunkDays) * 24 * 3600
	total := end - start
	if total <= maxChunkSeconds {
		return []perfDetailsChunk{{start: start, end: end}}
	}

	numChunks := (total + maxChunkSeconds - 1) / maxChunkSeconds // ceil(total/max)
	baseWidth := total / numChunks
	remainder := total % numChunks

	chunks := make([]perfDetailsChunk, 0, numChunks)
	cur := start
	for i := int64(0); i < numChunks; i++ {
		width := baseWidth
		if i < remainder {
			width++ // distribute the remainder across the first `remainder` chunks
		}
		chunkEnd := cur + width
		chunks = append(chunks, perfDetailsChunk{start: cur, end: chunkEnd})
		cur = chunkEnd
	}
	return chunks
}

func chunkBoundsLabel(c perfDetailsChunk) string {
	return fmt.Sprintf("chunk %s..%s",
		time.Unix(c.start, 0).UTC().Format(time.RFC3339),
		time.Unix(c.end, 0).UTC().Format(time.RFC3339))
}

// seriesLabelKey builds a stable, order-independent key for a metric label
// set so series from different chunks can be matched by label content
// rather than by their position in each chunk's response array.
func seriesLabelKey(m map[string]string) string {
	switch len(m) {
	case 0:
		return ""
	case 1:
		for k, v := range m {
			return k + "=" + v + ";"
		}
	case 2:
		var k1, v1, k2, v2 string
		first := true
		for k, v := range m {
			if first {
				k1, v1 = k, v
				first = false
			} else {
				k2, v2 = k, v
			}
		}
		if k1 > k2 {
			k1, k2 = k2, k1
			v1, v2 = v2, v1
		}
		return k1 + "=" + v1 + ";" + k2 + "=" + v2 + ";"
	}
	var stackKeys [8]string
	keys := stackKeys[:0]
	if len(m) > len(stackKeys) {
		keys = make([]string, 0, len(m))
	}
	size := 0
	for k, v := range m {
		keys = append(keys, k)
		size += len(k) + len(v) + 2
	}
	slices.Sort(keys)
	var b strings.Builder
	b.Grow(size)
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte(';')
	}
	return b.String()
}

// mergeChunkedSeries stitches per-chunk TimeSeries results (in chunk order)
// into one series per unique label set, dropping any incoming point at or
// before the last timestamp already appended. A label set need not appear in
// every chunk.
//
// Adjacent chunks aren't guaranteed to land on the same output time grid
// (the backend derives step from each chunk's own `window` param), so an
// exact-equality check at the boundary can miss a mismatch and let
// near-duplicate/out-of-order points through. A `<=` comparison is robust to
// that regardless of whether the grids happen to align.
func mergeChunkedSeries(chunkResults [][]TimeSeries) []TimeSeries {
	merged := map[string]*TimeSeries{}
	var order []string
	for _, chunkSeries := range chunkResults {
		for _, s := range chunkSeries {
			key := seriesLabelKey(s.Metric)
			existing, ok := merged[key]
			if !ok {
				cp := TimeSeries{Metric: s.Metric, Values: make([]TimeSeriesPoint, 0, len(s.Values))}
				for _, v := range s.Values {
					if len(cp.Values) > 0 && v.Timestamp <= cp.Values[len(cp.Values)-1].Timestamp {
						continue
					}
					cp.Values = append(cp.Values, v)
				}
				merged[key] = &cp
				order = append(order, key)
				continue
			}
			for _, v := range s.Values {
				if len(existing.Values) > 0 && v.Timestamp <= existing.Values[len(existing.Values)-1].Timestamp {
					continue
				}
				existing.Values = append(existing.Values, v)
			}
		}
	}
	result := make([]TimeSeries, 0, len(order))
	for _, key := range order {
		result = append(result, *merged[key])
	}
	return result
}

// chunkWindowSelector renders a chunk's own width as a PromQL range-vector
// selector duration (e.g. "3m"), clamped to a 1-minute minimum. Truncating
// integer minutes on a sub-60s-wide chunk would otherwise render as the
// invalid "[0m]" selector.
func chunkWindowSelector(c perfDetailsChunk) string {
	widthMinutes := (c.end - c.start) / 60
	if widthMinutes < 1 {
		widthMinutes = 1
	}
	return fmt.Sprintf("%dm", widthMinutes)
}

// chunkStatusError marks a sub-query failure as a non-2xx HTTP status
// response (as opposed to a read or parse error) so the single-chunk path
// can treat it as soft.
type chunkStatusError struct{ err error }

func (e *chunkStatusError) Error() string { return e.err.Error() }
func (e *chunkStatusError) Unwrap() error { return e.err }

type perfDetailsMetricKind int

const (
	perfMetricApdex perfDetailsMetricKind = iota
	perfMetricResponseTimes
	perfMetricAvailability
	perfMetricThroughput
	perfMetricErrorRate
	perfMetricErrorPercent
	perfMetricTopRT
	perfMetricTopErr
	perfMetricTopErrors
	perfMetricCount
)

// perfDetailsMetricSpec is what every chunk job of one metric shares.
type perfDetailsMetricSpec struct {
	metric      perfDetailsMetricKind
	label       string
	parseErrMsg string
	keyFn       func(map[string]string) (string, bool)
}

type perfDetailsJob struct {
	perfDetailsMetricSpec
	chunk perfDetailsChunk
	query string
}

// perfDetailsUpstream is the client and config every chunk fetch queries through.
type perfDetailsUpstream struct {
	client *http.Client
	cfg    models.Config
}

type perfDetailsJobOutput struct {
	series    []TimeSeries
	topFloats []map[string]float64
	topInts   []map[string]int64
	topItems  []TopOperationItem
}

var errPerfDetailsSiblingHardFail = errors.New("aborted after sibling query failed")

// perfDetailsHardFailGate cancels only the jobs ordered after the earliest
// hard failure, so the earliest hard error in metric order always completes
// and wins, exactly as when the metrics ran one after another.
type perfDetailsHardFailGate struct {
	mu       sync.Mutex
	earliest int
	cancels  map[int]context.CancelCauseFunc
}

func newPerfDetailsHardFailGate(numJobs int) *perfDetailsHardFailGate {
	return &perfDetailsHardFailGate{earliest: numJobs, cancels: map[int]context.CancelCauseFunc{}}
}

// begin returns job idx's context, already cancelled when an earlier job has
// hard-failed, and a release func the job must call when it finishes.
func (g *perfDetailsHardFailGate) begin(ctx context.Context, idx int) (context.Context, func()) {
	jobCtx, cancel := context.WithCancelCause(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if idx > g.earliest {
		cancel(errPerfDetailsSiblingHardFail)
		return jobCtx, func() {}
	}
	g.cancels[idx] = cancel
	return jobCtx, func() {
		g.mu.Lock()
		delete(g.cancels, idx)
		g.mu.Unlock()
		cancel(nil)
	}
}

func (g *perfDetailsHardFailGate) fail(idx int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if idx >= g.earliest {
		return
	}
	g.earliest = idx
	for j, cancel := range g.cancels {
		if j > idx {
			cancel(errPerfDetailsSiblingHardFail)
		}
	}
}

func fetchPerfDetailsRangeChunk(ctx context.Context, up perfDetailsUpstream, job perfDetailsJob) ([]TimeSeries, error) {
	httpResp, err := utils.MakePromRangeAPIQuery(
		ctx, up.client, job.query, job.chunk.start, job.chunk.end, up.cfg,
		utils.PromResolution{MaxDataPoints: perfDetailsMaxDataPoints},
	)
	if err != nil {
		return nil, err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		return nil, &chunkStatusError{promErr(httpResp, job.label)}
	}
	data, err := utils.ReadResponseBody(httpResp.Body, utils.DefaultMaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	seriesList, err := parsePromTimeSeries(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %s: %w", job.parseErrMsg, err)
	}
	return seriesList, nil
}

func operationTypeFromMetric(m map[string]string) string {
	switch {
	case m["db_system"] != "":
		return "database"
	case m["messaging_system"] != "" && m["span_kind"] == "SPAN_KIND_PRODUCER":
		return "messagingProducer"
	case m["messaging_system"] != "":
		return "messagingConsumer"
	case m["rpc_system"] == "grpc" && m["span_kind"] == "SPAN_KIND_CLIENT":
		return "grpcClient"
	case m["rpc_system"] == "grpc":
		return "grpcServer"
	case m["span_kind"] == "SPAN_KIND_CLIENT":
		return "httpClient"
	case m["span_kind"] == "SPAN_KIND_SERVER":
		return "httpServer"
	default:
		return ""
	}
}

func fetchPerfDetailsTopKChunk[V float64 | int64](
	ctx context.Context,
	up perfDetailsUpstream,
	job perfDetailsJob,
	parseVal func(string) (V, bool),
) ([]map[string]V, []TopOperationItem, error) {
	httpResp, err := utils.MakePromInstantAPIQuery(ctx, up.client, job.query, job.chunk.end, up.cfg)
	if err != nil {
		return nil, nil, err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		return nil, nil, &chunkStatusError{promErr(httpResp, job.label)}
	}
	var resp apiPromInstantResp
	if err := json.NewDecoder(httpResp.Body).Decode(&resp); err != nil {
		return nil, nil, fmt.Errorf("failed to decode %s response: %w", job.label, err)
	}
	items := make([]map[string]V, 0, len(resp))
	structured := make([]TopOperationItem, 0, len(resp))
	for _, r := range resp {
		key, ok := job.keyFn(r.Metric)
		if !ok {
			continue
		}
		if valStr, ok := r.Value[1].(string); ok {
			if val, ok := parseVal(valStr); ok {
				items = append(items, map[string]V{key: val})
				if spanName := r.Metric["span_name"]; spanName != "" {
					structured = append(structured, TopOperationItem{
						DisplayKey:     key,
						Operation:      spanName,
						OperationType:  operationTypeFromMetric(r.Metric),
						OperationName:  spanName,
						OperationValue: operationValueFor(r.Metric["db_system"], r.Metric["messaging_system"], r.Metric["rpc_system"]),
						NetPeerName:    r.Metric["net_peer_name"],
						Value:          float64(val),
					})
				}
			}
		}
	}
	return items, structured, nil
}

// mergeTopItems merges same-identity items across chunks and rows, combining
// values like the matching legacy list: math.Max for latencies (mergeTopFloat),
// addition for counts (mergeTopInt64).
func mergeTopItems(chunkResults [][]TopOperationItem, limit int, combine func(cur, next float64) float64) []TopOperationItem {
	best := map[string]TopOperationItem{}
	var order []string
	for _, items := range chunkResults {
		for _, item := range items {
			idKey := strings.Join([]string{item.Operation, item.OperationType, item.OperationValue, item.NetPeerName}, "\x00")
			cur, ok := best[idKey]
			if !ok {
				order = append(order, idKey)
				best[idKey] = item
				continue
			}
			cur.Value = combine(cur.Value, item.Value)
			best[idKey] = cur
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return best[order[i]].Value > best[order[j]].Value })
	if len(order) > limit {
		order = order[:limit]
	}
	out := make([]TopOperationItem, 0, len(order))
	for _, k := range order {
		out = append(out, best[k])
	}
	return out
}

// mergeTopFloat merges topk-style instant-query results (one single-key map
// per operation) across chunks, keeping the max value seen per key, then
// re-sorts descending and truncates to limit.
func mergeTopFloat(chunkResults [][]map[string]float64, limit int) []map[string]float64 {
	best := map[string]float64{}
	var order []string
	for _, items := range chunkResults {
		for _, m := range items {
			for k, v := range m {
				if cur, ok := best[k]; !ok || v > cur {
					if !ok {
						order = append(order, k)
					}
					best[k] = v
				}
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return best[order[i]] > best[order[j]] })
	if len(order) > limit {
		order = order[:limit]
	}
	result := make([]map[string]float64, 0, len(order))
	for _, k := range order {
		result = append(result, map[string]float64{k: best[k]})
	}
	return result
}

// mergeTopInt64 merges topk-style instant-query results for count-style
// metrics (sum_over_time occurrence counts, e.g. topErrQuery/topErrorsQuery)
// across chunks. Unlike mergeTopFloat (max-merge, correct for percentile/
// worst-case-style values like topRTQuery's p95 latency), counts must be
// SUMMED per key across chunks — a key's total count is the sum of its
// per-chunk counts, not the max of them. Re-sorts descending and truncates
// to limit.
func mergeTopInt64(chunkResults [][]map[string]int64, limit int) []map[string]int64 {
	total := map[string]int64{}
	var order []string
	for _, items := range chunkResults {
		for _, m := range items {
			for k, v := range m {
				if _, ok := total[k]; !ok {
					order = append(order, k)
				}
				total[k] += v
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return total[order[i]] > total[order[j]] })
	if len(order) > limit {
		order = order[:limit]
	}
	result := make([]map[string]int64, 0, len(order))
	for _, k := range order {
		result = append(result, map[string]int64{k: total[k]})
	}
	return result
}

type ServicePerformanceDetailsArgs struct {
	ServiceName     string  `json:"service_name" jsonschema:"(Required) Service name"`
	StartTimeISO    string  `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start, default end minus lookback"`
	EndTimeISO      string  `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end, default start plus lookback or now"`
	LookbackMinutes float64 `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, max 527040, default 60). Still checked with both bounds."`
	Env             string  `json:"env,omitempty" jsonschema:"Exact env or ^name$. Empty or .* means all. No other regex."`
	TopN            int     `json:"top_n,omitempty" jsonschema:"Max entries per top_operations list (by_response_time, by_error_rate) and in top_errors (default: 5, or 10 with include_series=true; 0 or less uses the default). Values above 100 clamp to 100."`
	IncludeSeries   bool    `json:"include_series,omitempty" jsonschema:"(Optional) true returns every point of every time series (hundreds of KB to MBs). Default false: per-series percentiles, baseline delta and change points."`
}

type servicePerformanceScope struct {
	start, end                         int64
	envPattern, literalEnv, envDisplay string
}

func resolveServicePerformanceScope(args ServicePerformanceDetailsArgs) (servicePerformanceScope, error) {
	start, end, err := resolveTimeRange(args.StartTimeISO, args.EndTimeISO, args.LookbackMinutes)
	if err != nil {
		return servicePerformanceScope{}, err
	}
	envPattern, literalEnv, envDisplay, err := literalEnvPattern(args.Env)
	if err != nil {
		return servicePerformanceScope{}, err
	}
	if args.ServiceName == "" {
		return servicePerformanceScope{}, fmt.Errorf("service_name is required")
	}
	windowSeconds := end - start
	if windowSeconds > int64(maxServicePerformanceWindowDays)*24*3600 {
		// Ceiling-divide so the reported "got X days" is always strictly
		// greater than the max at the rejection boundary (e.g. exactly
		// 366 days + 1 second must report 367 days, not 366 — otherwise
		// the message says "got 366 days, max is 366 days" with no
		// visible reason for the rejection).
		gotDays := (windowSeconds + 24*3600 - 1) / (24 * 3600)
		return servicePerformanceScope{}, fmt.Errorf(
			"time range too wide for get_service_performance_details: got %d days, max is %d days (this call fans out to multiple sub-queries per %d-day chunk; this bound limits call count/latency, not data availability)",
			gotDays, maxServicePerformanceWindowDays, perfDetailsMaxChunkDays,
		)
	}
	return servicePerformanceScope{start: start, end: end, envPattern: envPattern, literalEnv: literalEnv, envDisplay: envDisplay}, nil
}

func NewServicePerformanceDetailsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, ServicePerformanceDetailsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args ServicePerformanceDetailsArgs) (*mcp.CallToolResult, any, error) {
		scope, err := resolveServicePerformanceScope(args)
		if err != nil {
			return nil, nil, err
		}
		startTimeParam, endTimeParam := scope.start, scope.end
		envPattern, literalEnv, envDisplay := scope.envPattern, scope.literalEnv, scope.envDisplay
		serviceName := args.ServiceName
		// Escape once per handler: every PromQL label matcher below must use
		// escSvc/escEnv, never the raw values, to prevent label-matcher injection.
		escSvc, escEnv := utils.EscapePromQLLabel(serviceName), utils.EscapePromQLLabel(envPattern)

		chunks := splitIntoPerfDetailsChunks(startTimeParam, endTimeParam)
		multiChunk := len(chunks) > 1

		topN := args.TopN
		if topN <= 0 {
			topN = perfDetailsDefaultTopN
			if !args.IncludeSeries {
				topN = perfSummaryDefaultTopN
			}
		}
		if topN > perfDetailsMaxTopN {
			topN = perfDetailsMaxTopN
		}

		details := ServicePerformanceDetails{
			ServiceName:  serviceName,
			Env:          envDisplay,
			EnvRequested: envRequested(args.Env, envDisplay),
		}

		// spanKindKeyFn builds the unique key topRTQuery/topErrQuery use
		// (span_name plus its co-selected label fields); every row from
		// those queries carries all of them, so it never skips a row.
		spanKindKeyFn := func(m map[string]string) (string, bool) {
			return fmt.Sprintf("%s-%s-%s-%s-%s-%s-%s",
				m["span_name"], m["span_kind"], m["net_peer_name"],
				m["db_system"], m["rpc_system"], m["messaging_system"],
				m["process_runtime_name"],
			), true
		}
		topErrorsKeyFn := func(m map[string]string) (string, bool) {
			if exceptionType := m["exception_type"]; exceptionType != "" {
				return exceptionType, true
			}
			if httpStatusCode := m["http_status_code"]; httpStatusCode != "" {
				return httpStatusCode, true
			}
			return "", false // skip if neither is present
		}
		parseFloatOK := func(s string) (float64, bool) {
			v, err := strconv.ParseFloat(s, 64)
			return v, err == nil
		}
		parseIntOK := func(s string) (int64, bool) {
			v, err := strconv.ParseInt(s, 10, 64)
			return v, err == nil
		}

		topRTLimit := topN
		if multiChunk {
			topRTLimit = 2 * topN // over-fetch per chunk so the cross-chunk merge still has topN real candidates
		}

		// Run all (metric, chunk) requests through one bounded pool so slow chunks
		// in one metric do not idle concurrency slots behind sequential barriers.
		apdexQuery := fmt.Sprintf(`sum(trace_service_apdex_score{service_name="%s", env=~"%s"})`, escSvc, escEnv)
		rtQuery := fmt.Sprintf(`sum by (quantile) (trace_service_response_time{service_name="%s", env=~"%s"}[$__rate_interval])`, escSvc, escEnv)
		availabilityQuery := fmt.Sprintf(
			`(1 - (sum(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER', http_status_code=~'4.*|5.*'}[$__rate_interval])) or 0) / (sum(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER'}[$__rate_interval])) + 0.0000001)) * 100 default %d`,
			escSvc, escEnv, escSvc, escEnv, perfAvailabilityNoData,
		)
		throughputQuery := fmt.Sprintf(`sum by (http_status_code)(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER'}[$__rate_interval])) * 60 default 0`, escSvc, escEnv)
		errorRateQuery := fmt.Sprintf(`sum by (service_name, http_status_code)(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER', http_status_code=~'4.*|5.*'}[$__rate_interval])) * 60 default 0`, escSvc, escEnv)
		errorPercentQuery := fmt.Sprintf(
			`(sum(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER', http_status_code=~'4.*|5.*'}[$__rate_interval])) / sum(rate(trace_endpoint_count{service_name="%s", env=~"%s", span_kind='SPAN_KIND_SERVER'}[$__rate_interval])) * 100) default 0`,
			escSvc, escEnv, escSvc, escEnv,
		)

		numChunks := len(chunks)
		jobs := make([]perfDetailsJob, 0, int(perfMetricCount)*numChunks)
		addJobs := func(spec perfDetailsMetricSpec, build func(perfDetailsChunk) string) {
			for _, c := range chunks {
				jobs = append(jobs, perfDetailsJob{perfDetailsMetricSpec: spec, chunk: c, query: build(c)})
			}
		}
		addJobs(perfDetailsMetricSpec{metric: perfMetricApdex, label: "service performance details apdex", parseErrMsg: "apdex score"}, func(perfDetailsChunk) string { return apdexQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricResponseTimes, label: "service performance details response_times", parseErrMsg: "response times"}, func(perfDetailsChunk) string { return rtQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricAvailability, label: "service performance details availability", parseErrMsg: "availability response"}, func(perfDetailsChunk) string { return availabilityQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricThroughput, label: "service performance details throughput", parseErrMsg: "throughput response"}, func(perfDetailsChunk) string { return throughputQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricErrorRate, label: "service performance details error_rate", parseErrMsg: "error rate response"}, func(perfDetailsChunk) string { return errorRateQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricErrorPercent, label: "service performance details error_percent", parseErrMsg: "error percent response"}, func(perfDetailsChunk) string { return errorPercentQuery })
		addJobs(perfDetailsMetricSpec{metric: perfMetricTopRT, label: "service performance details top_operations_by_response_time", keyFn: spanKindKeyFn}, func(c perfDetailsChunk) string {
			return fmt.Sprintf(
				`topk(%d, quantile_over_time(0.95, (sum by (span_name, messaging_system, rpc_system, span_kind,net_peer_name,process_runtime_name,db_system)(trace_endpoint_duration{service_name="%s", span_kind!='SPAN_KIND_INTERNAL', env=~"%s", quantile='p95'}))[%s:1m]))`,
				topRTLimit, escSvc, escEnv, chunkWindowSelector(c),
			)
		})
		addJobs(perfDetailsMetricSpec{metric: perfMetricTopErr, label: "service performance details top_operations_by_error_rate", keyFn: spanKindKeyFn}, func(c perfDetailsChunk) string {
			windowSelector := chunkWindowSelector(c)
			return fmt.Sprintf(
				`sum by (span_name, span_kind, net_peer_name, db_system, rpc_system, messaging_system, process_runtime_name, exception_type)(sum_over_time(trace_client_count{service_name="%s", env=~"%s", exception_type!=''}[%s])) or
					 sum by (span_name, span_kind, net_peer_name, db_system, rpc_system, messaging_system, process_runtime_name, exception_type)(sum_over_time(trace_endpoint_count{service_name="%s", env=~"%s", exception_type!=''}[%s])) or
					 sum by (span_name, span_kind, net_peer_name, db_system, rpc_system, messaging_system, process_runtime_name, http_status_code)(sum_over_time(trace_client_count{service_name="%s", env=~"%s", http_status_code=~"^[45].*"}[%s])) or
					 sum by (span_name, span_kind, net_peer_name, db_system, rpc_system, messaging_system, process_runtime_name, http_status_code)(sum_over_time(trace_endpoint_count{service_name="%s", env=~"%s", http_status_code=~"^[45].*"}[%s]))`,
				escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector,
			)
		})
		addJobs(perfDetailsMetricSpec{metric: perfMetricTopErrors, label: "service performance details top_errors", keyFn: topErrorsKeyFn}, func(c perfDetailsChunk) string {
			windowSelector := chunkWindowSelector(c)
			return fmt.Sprintf(
				`sum by (exception_type)(sum by (exception_type, span_kind)(sum_over_time(trace_client_count{service_name="%s", env=~"%s", exception_type!=''}[%s])) or
					 sum by (exception_type, span_kind)(sum_over_time(trace_endpoint_count{service_name="%s", env=~"%s", exception_type!=''}[%s]))) or
					 sum by (http_status_code)(sum by (http_status_code, span_kind)(sum_over_time(trace_client_count{service_name="%s", env=~"%s", http_status_code=~"^[45].*"}[%s])) or
					 sum by (http_status_code, span_kind)(sum_over_time(trace_endpoint_count{service_name="%s", env=~"%s", http_status_code=~"^[45].*"}[%s])))`,
				escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector, escSvc, escEnv, windowSelector,
			)
		})

		singleChunk := !multiChunk
		up := perfDetailsUpstream{client: client, cfg: cfg}
		gate := newPerfDetailsHardFailGate(len(jobs))
		results := utils.RunChunksParallel(ctx, make([]utils.TimeChunk, len(jobs)), perfDetailsMaxConcurrency,
			func(cctx context.Context, idx int, _ utils.TimeChunk) (perfDetailsJobOutput, error) {
				job := jobs[idx]
				var chunkCtx context.Context
				if singleChunk {
					var release func()
					chunkCtx, release = gate.begin(cctx, idx)
					defer release()
					if chunkCtx.Err() != nil {
						return perfDetailsJobOutput{}, context.Cause(chunkCtx)
					}
				} else {
					var cancel context.CancelFunc
					chunkCtx, cancel = context.WithTimeout(cctx, constants.PerChunkHTTPTimeout)
					defer cancel()
				}
				var out perfDetailsJobOutput
				var jobErr error
				switch job.metric {
				case perfMetricTopRT:
					out.topFloats, out.topItems, jobErr = fetchPerfDetailsTopKChunk(chunkCtx, up, job, parseFloatOK)
				case perfMetricTopErr, perfMetricTopErrors:
					out.topInts, out.topItems, jobErr = fetchPerfDetailsTopKChunk(chunkCtx, up, job, parseIntOK)
				default:
					out.series, jobErr = fetchPerfDetailsRangeChunk(chunkCtx, up, job)
				}
				if singleChunk && jobErr != nil {
					var statusErr *chunkStatusError
					if !errors.As(jobErr, &statusErr) {
						gate.fail(idx)
					}
				}
				return out, jobErr
			})

		if singleChunk {
			// The gate only cancels jobs after the earliest hard failure, so the
			// first hard error in metric order is that genuine failure.
			for metric := perfDetailsMetricKind(0); metric < perfMetricCount; metric++ {
				r := results[int(metric)]
				if r.Err == nil {
					continue
				}
				var statusErr *chunkStatusError
				if errors.As(r.Err, &statusErr) {
					continue
				}
				return nil, nil, r.Err
			}
		}

		collectSeries := func(metric perfDetailsMetricKind) []TimeSeries {
			base := int(metric) * numChunks
			var chunkResults [][]TimeSeries
			for i := range numChunks {
				r := results[base+i]
				if r.Err != nil {
					if singleChunk {
						details.PartialErrors = append(details.PartialErrors, r.Err.Error())
					} else {
						details.PartialErrors = append(details.PartialErrors, fmt.Sprintf("%s: %s", chunkBoundsLabel(jobs[base+i].chunk), r.Err.Error()))
					}
					continue
				}
				chunkResults = append(chunkResults, r.Value.series)
			}
			return mergeChunkedSeries(chunkResults)
		}
		collectTopFloat := func(metric perfDetailsMetricKind) [][]map[string]float64 {
			base := int(metric) * numChunks
			var chunkItems [][]map[string]float64
			for i := range numChunks {
				r := results[base+i]
				if r.Err != nil {
					if singleChunk {
						details.PartialErrors = append(details.PartialErrors, r.Err.Error())
					} else {
						details.PartialErrors = append(details.PartialErrors, fmt.Sprintf("%s: %s", chunkBoundsLabel(jobs[base+i].chunk), r.Err.Error()))
					}
					continue
				}
				chunkItems = append(chunkItems, r.Value.topFloats)
			}
			return chunkItems
		}
		collectTopInt := func(metric perfDetailsMetricKind) [][]map[string]int64 {
			base := int(metric) * numChunks
			var chunkItems [][]map[string]int64
			for i := range numChunks {
				r := results[base+i]
				if r.Err != nil {
					if singleChunk {
						details.PartialErrors = append(details.PartialErrors, r.Err.Error())
					} else {
						details.PartialErrors = append(details.PartialErrors, fmt.Sprintf("%s: %s", chunkBoundsLabel(jobs[base+i].chunk), r.Err.Error()))
					}
					continue
				}
				chunkItems = append(chunkItems, r.Value.topInts)
			}
			return chunkItems
		}

		collectTopItems := func(metric perfDetailsMetricKind) [][]TopOperationItem {
			base := int(metric) * numChunks
			var chunkItems [][]TopOperationItem
			for i := range numChunks {
				r := results[base+i]
				if r.Err != nil {
					continue
				}
				chunkItems = append(chunkItems, r.Value.topItems)
			}
			return chunkItems
		}

		details.ApdexScore = collectSeries(perfMetricApdex)
		details.ResponseTimes = collectSeries(perfMetricResponseTimes)
		details.Availability = collectSeries(perfMetricAvailability)
		details.Throughput = collectSeries(perfMetricThroughput)
		details.ErrorRate = collectSeries(perfMetricErrorRate)
		details.ErrorPercent = collectSeries(perfMetricErrorPercent)
		if topRTChunks := collectTopFloat(perfMetricTopRT); len(topRTChunks) > 0 {
			details.TopOperations.ByResponseTime = mergeTopFloat(topRTChunks, topN)
		}
		if topRTItems := collectTopItems(perfMetricTopRT); len(topRTItems) > 0 {
			details.TopOperationItems.ByResponseTime = mergeTopItems(topRTItems, topN, math.Max)
		}
		if topErrChunks := collectTopInt(perfMetricTopErr); len(topErrChunks) > 0 {
			details.TopOperations.ByErrorRate = mergeTopInt64(topErrChunks, topN)
		}
		if topErrItems := collectTopItems(perfMetricTopErr); len(topErrItems) > 0 {
			details.TopOperationItems.ByErrorRate = mergeTopItems(topErrItems, topN, func(cur, next float64) float64 { return cur + next })
		}
		if topErrorsChunks := collectTopInt(perfMetricTopErrors); len(topErrorsChunks) > 0 {
			details.TopErrors = mergeTopInt64(topErrorsChunks, topN)
		}

		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		catalogEnv := deeplink.APMCatalogEnvExact(literalEnv)
		overviewURL := dlBuilder.BuildServiceOverviewLink(startTimeParam*1000, endTimeParam*1000, serviceName, catalogEnv)
		responseTimeURL := dlBuilder.BuildServiceChartLink(startTimeParam*1000, endTimeParam*1000, serviceName, catalogEnv, "response_time", "response_time_p95")
		// ToMetaWithLinks drops blank and duplicate URLs, then caps the list.
		links := make([]deeplink.LinkEntry, 0, 1+len(details.TopOperationItems.ByResponseTime)+len(details.TopOperationItems.ByErrorRate))
		if responseTimeURL != "" {
			links = append(links, deeplink.LinkEntry{
				Label:  serviceName + " p95 response time",
				URL:    responseTimeURL,
				Target: "service.chart",
			})
		}
		attachItemLinks := func(items []TopOperationItem) {
			for i := range items {
				item := &items[i]
				opURL := dlBuilder.BuildOperationDetailLink(startTimeParam*1000, endTimeParam*1000, deeplink.OperationIdentity{
					Service:        serviceName,
					Env:            catalogEnv,
					Operation:      item.Operation,
					OperationType:  item.OperationType,
					OperationName:  item.OperationName,
					OperationValue: item.OperationValue,
					NetPeerName:    item.NetPeerName,
				})
				item.URL = opURL
				links = append(links, deeplink.LinkEntry{
					Label:  item.Operation,
					URL:    opURL,
					Target: "operation.detail",
				})
			}
		}
		attachItemLinks(details.TopOperationItems.ByResponseTime)
		attachItemLinks(details.TopOperationItems.ByErrorRate)

		var payload any = details
		if !args.IncludeSeries {
			payload = summarizePerformanceDetails(details)
		}
		resultJSON, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal response: %w", err)
		}

		return &mcp.CallToolResult{
			Meta: deeplink.ToMetaWithLinks(overviewURL, links),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(resultJSON),
				},
			},
		}, nil, nil
	}
}
