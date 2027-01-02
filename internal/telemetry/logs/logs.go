package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/nameresolution"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultGetLogsLookbackMinutes = 5
	defaultGetLogsAggregateLimit  = 1000
	maxGetLogsChunks              = 24
)

// GetLogsArgs represents the input arguments for the get_logs tool
type GetLogsArgs struct {
	LogjsonQuery    []map[string]interface{} `json:"logjson_query,omitempty" jsonschema:"(Required) JSON pipeline query for logs"`
	StartTimeISO    string                   `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start"`
	EndTimeISO      string                   `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end"`
	LookbackMinutes int                      `json:"lookback_minutes,omitempty" jsonschema:"Number of minutes to look back from now (default: 5, minimum: 1)"`
	Limit           int                      `json:"limit,omitempty" jsonschema:"Maximum rows to return (optional; default: 1000 for aggregate/dataframe queries, 5000 for chunked raw queries)"`
	Index           string                   `json:"index,omitempty" jsonschema:"physical_index:<name> or rehydration_index:<block_name> from user or get_service_profile. Omit if unknown."`
	ResponseMode    string                   `json:"response_mode,omitempty" jsonschema:"summary (default) or raw"`
	Region          string                   `json:"region,omitempty" jsonschema:"Omit for configured datasource region"`
	MessageField    string                   `json:"message_field,omitempty" jsonschema:"Attribute used as summary message text; empty values fall back to Body"`
}

// NewGetLogsHandler creates a handler for getting logs using logjson_query parameter
func NewGetLogsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetLogsArgs) (*mcp.CallToolResult, any, error) {
	attributeCache := newAttributeDiscoveryCache()
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetLogsArgs) (*mcp.CallToolResult, any, error) {
		requestCfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		// Check if logjson_query is provided
		if len(args.LogjsonQuery) == 0 {
			return nil, nil, fmt.Errorf("logjson_query parameter is required. logjson_query is a JSON array of stages (filter/parse/aggregate/window_aggregate) — see last9://reference/logjson")
		}
		if err := validateLogResponseMode(args.ResponseMode); err != nil {
			return nil, nil, err
		}
		if _, err := compileLogProjection(args.MessageField, nil); err != nil {
			return nil, nil, err
		}

		sanitizedQuery, err := prepareLogJSONQuery(args.LogjsonQuery, "logjson_query")
		if err != nil {
			return nil, nil, err
		}
		if err := utils.NormalizeWindowAggregateDays(sanitizedQuery); err != nil {
			return nil, nil, err
		}
		args.LogjsonQuery = sanitizedQuery
		if err := logindex.Validate(args.Index); err != nil {
			return nil, nil, err
		}
		if args.LookbackMinutes < 0 {
			return nil, nil, fmt.Errorf("lookback_minutes must be at least 1")
		}
		if pipelineHasBodySearch(sanitizedQuery) && !hasExplicitLogWindow(args.StartTimeISO, args.LookbackMinutes) {
			return nil, nil, fmt.Errorf("body searches require an explicit window: set lookback_minutes or start_time_iso")
		}

		// Handle logjson_query directly
		result, err := handleLogJSONQuery(ctx, logJSONRequest{req: req, client: client, cfg: requestCfg, query: sanitizedQuery, args: args, attributeCache: attributeCache})
		if err != nil {
			return nil, nil, err
		}
		return result, nil, nil
	}
}

func hasExplicitLogWindow(startTimeISO string, lookbackMinutes int) bool {
	return startTimeISO != "" || lookbackMinutes != 0
}

func pipelineHasBodySearch(stages []map[string]interface{}) bool {
	for _, stage := range stages {
		if stage["type"] == "filter" && conditionHasFieldOperator(stage["query"], "Body", map[string]struct{}{
			"$contains": {}, "$containsWords": {}, "$icontains": {}, "$icontainsWords": {},
			"$notcontains": {}, "$notcontainsWords": {}, "$inotcontains": {}, "$inotcontainsWords": {},
		}) {
			return true
		}
	}
	return false
}

func conditionHasFieldOperator(value any, field string, operators map[string]struct{}) bool {
	switch typed := value.(type) {
	case map[string]interface{}:
		for key, child := range typed {
			if _, ok := operators[key]; ok {
				args, ok := child.([]interface{})
				if ok && len(args) > 0 && args[0] == field {
					return true
				}
			}
			if conditionHasFieldOperator(child, field, operators) {
				return true
			}
		}
	case []interface{}:
		for _, child := range typed {
			if conditionHasFieldOperator(child, field, operators) {
				return true
			}
		}
	}
	return false
}

// validateQueryWindow rejects windows whose bounds fall in the same second,
// so callers are told to widen the window instead of reading "no logs found".
func validateQueryWindow(startMs, endMs int64) error {
	if endMs/1000 <= startMs/1000 {
		return fmt.Errorf("start_time_iso must be before end_time_iso (at least 1 second apart); widen the time window before retrying")
	}
	return nil
}

type logJSONRequest struct {
	req            *mcp.CallToolRequest
	client         *http.Client
	cfg            models.Config
	query          interface{}
	args           GetLogsArgs
	attributeCache *attributeDiscoveryCache
}

func handleLogJSONQuery(ctx context.Context, input logJSONRequest) (*mcp.CallToolResult, error) {
	req, client, cfg, logjsonQuery, args := input.req, input.client, input.cfg, input.query, input.args
	// Determine time range from parameters
	startTime, endTime, err := parseTimeRangeFromArgs(args)
	if err != nil {
		return nil, fmt.Errorf("failed to parse time range: %v", err)
	}
	if err := validateQueryWindow(startTime, endTime); err != nil {
		return nil, err
	}
	resolvedIndex, err := logindex.Resolve(ctx, client, cfg, args.Index)
	if err != nil {
		return nil, err
	}
	args.Index = resolvedIndex.QueryParam
	if stages, ok := logjsonQuery.([]map[string]interface{}); ok {
		check := unparsedAttributeCheck{client: client, cfg: cfg, stages: stages, startMs: startTime, endMs: endTime, index: resolvedIndex.QueryParam}
		if rejection := input.attributeCache.check(ctx, check); rejection != nil {
			return rejection, nil
		}
	}

	hasExplicitIndex := resolvedIndex.QueryParam != ""
	dashboardIndex := resolvedIndex.DashboardParam
	var cancelLink context.CancelFunc
	var resolvedIndexCh chan string
	if hasExplicitIndex && dashboardIndex == "" {
		var linkCtx context.Context
		linkCtx, cancelLink = context.WithCancel(ctx)
		defer cancelLink()
		resolvedIndexCh = make(chan string, 1)
		go func() {
			resolved, _ := logindex.ResolveDashboardParam(linkCtx, client, cfg, resolvedIndex.QueryParam)
			resolvedIndexCh <- resolved
		}()
	}

	endFetch := utils.StartToolPhase(ctx, "get_logs", "fetch")
	result, err := fetchLogJSONQuery(ctx, client, cfg, logjsonQuery, startTime, endTime, args)
	endFetch(err)
	if err != nil {
		if cancelLink != nil {
			cancelLink()
			<-resolvedIndexCh
		}
		if stages, ok := logjsonQuery.([]map[string]interface{}); ok {
			if rangeResult := rangeLimitResult(err, stages, utils.TimeChunk{StartMs: startTime, EndMs: endTime}); rangeResult != nil {
				return rangeResult, nil
			}
		}
		if scanResult := scanErrorResult(err, getLogsScanSteps, cfg.Region); scanResult != nil {
			return scanResult, nil
		}
		return nil, err
	}
	note := ""
	if cfg.PrometheusReadURL != "" && nameresolution.VerifiedEmpty(result) && serviceDiscoveryIndex(args.Index) {
		prepared, eligible := nameresolution.PrepareServicePipeline(args.LogjsonQuery)
		if eligible {
			if matchers, scoped := prepared.EnvironmentMatchers(); scoped {
				resolution, resolveErr := nameresolution.ResolveService(ctx, client, cfg, nameresolution.ServiceLookup{Requested: prepared.Requested, Telemetry: "logs", Start: startTime / 1000, End: endTime / 1000, Matchers: matchers, Index: args.Index})
				if resolveErr != nil {
					return nil, resolveErr
				}
				if refusal := resolution.Result(); refusal != nil {
					return refusal, nil
				}
				if resolution.Status == "closest" {
					args.LogjsonQuery = prepared.WithName(resolution.Canonical)
					logjsonQuery = args.LogjsonQuery
					result, err = fetchLogJSONQuery(ctx, client, cfg, logjsonQuery, startTime, endTime, args)
					if err != nil {
						return nil, err
					}
					note = resolution.Note()
				}
			}
		}
	}
	if stages, ok := logjsonQuery.([]map[string]interface{}); ok {
		endParseCheck := utils.StartToolPhase(ctx, "get_logs", "parse_check")
		scope := parseCheckScope{client: client, cfg: cfg, startMs: startTime, endMs: endTime, index: args.Index}
		appendParseCheck(ctx, scope, stages, result)
		endParseCheck(nil)
	}
	if args.ResponseMode == logResponseModeRaw {
		if stages, ok := logjsonQuery.([]map[string]interface{}); ok {
			if !utils.PipelineHasAggregateStage(stages) {
				appendOutcomeSummary(ctx, client, cfg, outcomeSummaryRequest{query: stages, index: args.Index, startMs: startTime, endMs: endTime, result: result})
			}
		}
	}
	endProcess := utils.StartToolPhase(ctx, "get_logs", "post_process")
	defaultWindow := args.StartTimeISO == "" && args.EndTimeISO == "" && args.LookbackMinutes == 0
	if defaultWindow {
		result["window_source"] = "default"
		result["window_minutes"] = defaultGetLogsLookbackMinutes
	}
	truncated := addGetLogsGuidance(result, args, getLogsGuidanceContext{
		startMs:        startTime,
		endMs:          endTime,
		effectiveLimit: effectiveGetLogsResultLimit(cfg, args.Limit),
		maxLimit:       effectiveGetLogsResultLimit(cfg, 0),
	})
	if defaultWindow {
		setDefaultWindowEmptyGuidance(result, "logs", defaultGetLogsLookbackMinutes)
	}
	endLink := utils.StartToolPhase(ctx, "get_logs", "deep_link")
	dlBuilder := deeplink.NewBuilderForConfig(cfg)
	if resolvedIndexCh != nil {
		dashboardIndex = <-resolvedIndexCh
	}
	dashboardURL := dlBuilder.BuildLogsLink(startTime, endTime, logjsonQuery, dashboardIndex)
	var meta mcp.Meta
	if !hasExplicitIndex || dashboardIndex != "" {
		meta = deeplink.ToMeta(dashboardURL)
	}
	endLink(nil)

	serialized := result
	summarized := false
	var text string
	if args.ResponseMode != logResponseModeRaw {
		kind, items, extractErr := extractResultItems(result)
		rawResultOverBudget := false
		var rawSerialized map[string]interface{}
		var rawText string
		if extractErr == nil && summaryModeNeedsRawSize(kind, countLogEntriesInResultItems(items)) {
			rawSerialized = mapsClone(result)
			projectLogTimes(req, rawSerialized)
			rawText = formatJSON(rawSerialized)
			rawFull := &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: rawText}}}
			rawSize, sizeErr := rawResultSize(rawFull, cfg.MCPServerInfo)
			rawResultOverBudget = sizeErr != nil || rawSize > maxRawResultBytes
		}
		processed := summarizeLogResultForWire(result, logSummaryScope{
			startMs: startTime, endMs: endTime, truncated: truncated, rawResultOverBudget: rawResultOverBudget, messageField: args.MessageField,
		})
		if _, ok := processed["summary"]; ok {
			result, serialized = processed, processed
			projectSummaryTimes(req, serialized)
			summarized = true
		} else if rawSerialized != nil {
			serialized = rawSerialized
			text = rawText
		} else {
			serialized = mapsClone(result)
			projectLogTimes(req, serialized)
		}
	} else {
		serialized = mapsClone(result)
		projectLogTimes(req, serialized)
	}
	if text == "" {
		text = formatJSON(serialized)
	}
	endProcess(nil)

	// Return the result in MCP format with deep link
	full := &mcp.CallToolResult{
		Meta: meta,
		Content: []mcp.Content{
			&mcp.TextContent{
				Text: text,
			},
		},
	}
	if summarized {
		return withResolutionNote(boundResult(full, cfg.MCPServerInfo))(note)
	}
	kind, items, err := extractResultItems(result)
	if err != nil || kind != "streams" {
		return withResolutionNote(full, nil)(note)
	}
	count := countLogEntriesInResultItems(items)
	budget := rawResultBudget{count: count, responseMode: args.ResponseMode}
	return withResolutionNote(boundRawResult(full, budget, cfg.MCPServerInfo, func(n int) (*mcp.CallToolResult, error) {
		limited := mapsClone(result)
		data := mapsClone(result["data"].(map[string]interface{}))
		data["result"] = truncateResultItemsByEntryLimit(items, n)
		limited["data"] = data
		limited["logs_truncated"] = true
		limited["l9_raw_limit"] = map[string]any{"returned_entries": n, "fetched_entries": count, "max_bytes": maxRawResultBytes}
		limited["l9_guidance"] = map[string]any{"message": rawLimitHint(n, count, effectiveGetLogsResultLimit(cfg, args.Limit))}
		projectLogTimes(req, limited)
		return &mcp.CallToolResult{Meta: meta, Content: []mcp.Content{&mcp.TextContent{Text: formatJSON(limited)}}}, nil
	}))(note)
}

// serviceDiscoveryIndex reports whether service-name discovery can scope
// itself to index: the default index or a physical index by name.
func serviceDiscoveryIndex(index string) bool {
	return index == "" || strings.HasPrefix(index, "physical_index:")
}

// withResolutionNote appends the closest-match disclosure, if any, after the
// bounded payload so size limits never cut it.
func withResolutionNote(res *mcp.CallToolResult, err error) func(note string) (*mcp.CallToolResult, error) {
	return func(note string) (*mcp.CallToolResult, error) {
		if err == nil && res != nil && note != "" {
			res.Content = append(res.Content, &mcp.TextContent{Text: note})
		}
		return res, err
	}
}

func fetchLogJSONQuery(ctx context.Context, client *http.Client, cfg models.Config, logjsonQuery interface{}, startTime, endTime int64, args GetLogsArgs) (map[string]interface{}, error) {
	if cfg.UseLogSearchAPI {
		return fetchViaLogSearchAPI(ctx, client, cfg, logjsonQuery, startTime, endTime, args)
	}
	utils.TagLogSearchPath(ctx, utils.LogSearchPathChunked)

	chunkingDebug := chunkingDebugEnabled()

	if !shouldChunkGetLogsQuery(logjsonQuery) {
		queryLimit := args.Limit
		aggregateLimit := 0
		if stages, ok := logjsonQuery.([]map[string]interface{}); ok && utils.PipelineHasAggregateStage(stages) {
			aggregateLimit = effectiveGetLogsAggregateLimit(cfg, args.Limit)
			queryLimit = aggregateLimit + 1
		}
		if chunkingDebug {
			log.Printf(
				"[chunking] get_logs chunking disabled start_ms=%d end_ms=%d limit=%d index=%q",
				startTime,
				endTime,
				queryLimit,
				args.Index,
			)
		}
		result, err := executeLogJSONQuery(ctx, client, cfg, logjsonQuery, startTime, endTime, queryLimit, args.Index)
		if err != nil {
			return nil, err
		}
		partial := false
		if aggregateLimit > 0 {
			partial = applyGetLogsAggregateRowLimit(result, aggregateLimit)
			if partial {
				addGetLogsAggregateGuidance(result, utils.TruncatedResultOptions{
					Subject:  "log rows",
					Returned: aggregateLimit,
					MaxLimit: configuredMaxGetLogsEntries(cfg),
				})
			}
		}
		if stages, ok := logjsonQuery.([]map[string]interface{}); ok && !partial {
			endSanity := utils.StartToolPhase(ctx, "get_logs", "count_sanity")
			result = utils.AppendCountSanity(ctx, client, cfg, stages, startTime, endTime, result)
			endSanity(nil)
		}
		return result, nil
	}

	// ShouldOptimizeLineFilterQuery is intentionally left at the zero value
	// (false). The frontend toggles it via a feature flag to engage Rule 0
	// (1–2 parallel chunks for expensive body searches with line-filter
	// optimization). MCP has no equivalent flag today, so Rule 0 is dormant
	// and expensive body-search queries fall through to the time-range rules.
	// If we ever want to match the frontend's most aggressive throttle, wire
	// a config / env var into this field and the adaptive cascade picks it up
	// without further changes.
	adaptiveCfg := utils.GetAdaptiveLoadingConfig(utils.AdaptiveLoadingInput{
		StartMs:  startTime,
		EndMs:    endTime,
		Pipeline: args.LogjsonQuery,
	})
	// Bound total work before allocating chunks; parallelism alone only bounds in-flight requests.
	if endTime > startTime {
		chunkCount := 1 + (endTime-startTime-1)/adaptiveCfg.ChunkSizeMs
		if chunkCount > maxGetLogsChunks {
			return nil, fmt.Errorf("get_logs requires %d chunks (maximum %d); no log queries were sent. Reduce lookback_minutes to 1440 or less, or narrow start_time_iso/end_time_iso to at most 24 hours. Do not retry unchanged", chunkCount, maxGetLogsChunks)
		}
	}
	chunks := utils.GetAdaptiveChunks(startTime, endTime, adaptiveCfg)
	if len(chunks) == 0 {
		if chunkingDebug {
			log.Printf(
				"[chunking] get_logs produced no chunks start_ms=%d end_ms=%d limit=%d index=%q",
				startTime,
				endTime,
				args.Limit,
				args.Index,
			)
		}
		return emptyStreamsResponse(), nil
	}

	effectiveLimit := effectiveGetLogsChunkLimit(cfg, args.Limit)

	if chunkingDebug {
		log.Printf(
			"[chunking] get_logs chunking enabled chunks=%d max_parallel=%d chunk_size_ms=%d start_ms=%d end_ms=%d requested_limit=%d effective_limit=%d index=%q reason=%q",
			len(chunks),
			adaptiveCfg.MaxParallelChunks,
			adaptiveCfg.ChunkSizeMs,
			startTime,
			endTime,
			args.Limit,
			effectiveLimit,
			args.Index,
			adaptiveCfg.Reason,
		)
		// Preserved from the pre-refactor format so existing log greps
		// matching `requested limit capped` keep working.
		if args.Limit > 0 && args.Limit > effectiveLimit {
			log.Printf(
				"[chunking] get_logs requested limit capped requested_limit=%d configured_max=%d",
				args.Limit,
				effectiveLimit,
			)
		}
	}

	// Known over-fetch: each chunk asks the upstream for effectiveLimit rows,
	// not the remaining budget. With parallel execution we can't know
	// "remaining" until every chunk is back, so the pre-PR serial trick of
	// decrementing a remaining counter per chunk doesn't translate. The merge
	// loop below truncates to effectiveLimit post-merge. Trade-off: upstream
	// may scan extra rows in later chunks that an earlier chunk's data has
	// already covered, in exchange for honest coverage of the full time range
	// and consistent wall-clock regardless of where the data sits in the
	// window.
	results := utils.RunChunksParallel(ctx, chunks, adaptiveCfg.MaxParallelChunks,
		func(ctx context.Context, _ int, chunk utils.TimeChunk) (map[string]interface{}, error) {
			chunkCtx, cancel := context.WithTimeout(ctx, constants.PerChunkHTTPTimeout)
			defer cancel()
			return executeLogJSONQuery(chunkCtx, client, cfg, logjsonQuery, chunk.StartMs, chunk.EndMs, effectiveLimit, args.Index)
		}, utils.StopOnClientError())

	var (
		baseResponse  map[string]interface{}
		mergedItems   []interface{}
		remaining     = effectiveLimit
		emptyVerified = true
		// partialErr carries chunk context (e.g. "chunk 3/6 failed: ...") and
		// is used both for the all-chunks-failed hard error and for the
		// partial-result annotation when some chunks succeeded. Wrapping the
		// underlying error via %w preserves errors.Is/As behaviour.
		partialErr error
	)

	for _, r := range results {
		chunkNum := r.Index + 1

		if errors.Is(r.Err, utils.ErrSiblingChunkFailed) {
			continue
		}
		if r.Err != nil {
			slog.Error("chunked log query failed",
				"tool", "get_logs",
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"start_ms", r.Chunk.StartMs,
				"end_ms", r.Chunk.EndMs,
				"err", r.Err,
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d failed: %w", chunkNum, len(chunks), r.Err)
			}
			continue
		}

		emptyVerified = emptyVerified && nameresolution.VerifiedEmpty(r.Value)
		resultType, items, err := extractResultItems(r.Value)
		if err != nil {
			slog.Error("chunked log query parse failed",
				"tool", "get_logs",
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"err", err,
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d failed to parse: %w", chunkNum, len(chunks), err)
			}
			continue
		}

		if resultType != "streams" {
			slog.Error("chunked log query unexpected result_type",
				"tool", "get_logs",
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"result_type", resultType,
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d returned unexpected result_type=%q", chunkNum, len(chunks), resultType)
			}
			continue
		}

		if baseResponse == nil {
			baseResponse = r.Value
		}

		// Track whether this chunk's results were fully truncated away so the
		// debug log records every successful chunk, not just the ones that
		// fit inside the limit.
		truncatedAtLimit := remaining <= 0
		var kept int
		if !truncatedAtLimit && len(items) > 0 {
			items = truncateResultItemsByEntryLimit(items, remaining)
			kept = countLogEntriesInResultItems(items)
			remaining -= kept
			mergedItems = append(mergedItems, items...)
		}

		if chunkingDebug {
			log.Printf(
				"[chunking] get_logs chunk result chunk=%d/%d kept_entries=%d remaining_limit=%d truncated_at_limit=%t",
				chunkNum,
				len(chunks),
				kept,
				remaining,
				truncatedAtLimit,
			)
		}
	}

	if baseResponse == nil {
		if partialErr != nil {
			return nil, partialErr
		}
		return emptyStreamsResponse(), nil
	}

	data, ok := baseResponse["data"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("logs API response missing data object")
	}

	if mergedItems == nil && emptyVerified {
		mergedItems = make([]interface{}, 0)
	}
	data["result"] = mergedItems
	data["resultType"] = "streams"
	if partialErr != nil {
		return nil, fmt.Errorf("%w (window start_ms=%d end_ms=%d)", partialErr, startTime, endTime)
	}
	if chunkingDebug {
		log.Printf(
			"[chunking] get_logs chunking complete chunks=%d returned_entries=%d start_ms=%d end_ms=%d",
			len(chunks),
			countLogEntriesInResultItems(mergedItems),
			startTime,
			endTime,
		)
	}

	return baseResponse, nil
}

// fetchViaLogSearchAPI answers the whole search in one call, letting the API
// plan, probe and fetch server-side. No fallback to the chunked path: a failure
// here is returned, so the two paths stay separable and the chunked one can
// later be deleted rather than untangled.
func fetchViaLogSearchAPI(
	ctx context.Context, client *http.Client, cfg models.Config,
	logjsonQuery interface{}, startTime, endTime int64, args GetLogsArgs,
) (map[string]interface{}, error) {
	req := utils.LogSearchRequest{
		Op:       "logs query",
		Pipeline: logjsonQuery,
		StartMs:  startTime,
		EndMs:    endTime,
		Index:    args.Index,
	}

	// The endpoint 400s on a limit for either aggregate shape and picks its own
	// (no LIMIT for a timesliced aggregate, 10000 for a dataframe), so the row
	// cap is applied to the decoded result rather than requested upfront.
	stages, hasStages := logjsonQuery.([]map[string]interface{})
	aggregateLimit := 0
	if hasStages && utils.PipelineHasAggregateStage(stages) {
		aggregateLimit = effectiveGetLogsAggregateLimit(cfg, args.Limit)
	} else {
		req.Limit = effectiveGetLogsChunkLimit(cfg, args.Limit)
	}

	result, err := searchLogsByWindow(ctx, client, cfg, req)
	if err != nil {
		return nil, err
	}
	partial := false
	if aggregateLimit > 0 {
		partial = applyGetLogsAggregateRowLimit(result, aggregateLimit)
		if partial {
			addGetLogsAggregateGuidance(result, utils.TruncatedResultOptions{
				Subject:  "log rows",
				Returned: aggregateLimit,
				MaxLimit: configuredMaxGetLogsEntries(cfg),
			})
		}
	}
	if hasStages && !partial {
		endSanity := utils.StartToolPhase(ctx, "get_logs", "count_sanity")
		result = utils.AppendCountSanity(ctx, client, cfg, stages, startTime, endTime, result)
		endSanity(nil)
	}
	return result, nil
}

func effectiveGetLogsAggregateLimit(cfg models.Config, requestedLimit int) int {
	maxEntries := configuredMaxGetLogsEntries(cfg)
	if requestedLimit <= 0 {
		requestedLimit = defaultGetLogsAggregateLimit
	}
	if requestedLimit > maxEntries {
		return maxEntries
	}
	return requestedLimit
}

func applyGetLogsAggregateRowLimit(result map[string]interface{}, rowLimit int) bool {
	if rowLimit <= 0 {
		return false
	}
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		return false
	}
	rows, ok := data["result"].([]interface{})
	if !ok || len(rows) <= rowLimit {
		return false
	}

	data["result"] = slices.Clone(rows[:rowLimit])
	result["l9_result"] = map[string]interface{}{
		"partial":       true,
		"reason":        "row_limit_reached",
		"returned_rows": rowLimit,
		"row_limit":     rowLimit,
	}
	return true
}

func effectiveGetLogsChunkLimit(cfg models.Config, requestedLimit int) int {
	maxEntries := configuredMaxGetLogsEntries(cfg)
	if requestedLimit <= 0 {
		return maxEntries
	}
	if requestedLimit > maxEntries {
		return maxEntries
	}
	return requestedLimit
}

func effectiveGetLogsResultLimit(cfg models.Config, requestedLimit int) int {
	limit := effectiveGetLogsChunkLimit(cfg, requestedLimit)
	if cfg.UseLogSearchAPI && limit > utils.LogSearchMaxSampleSize {
		return utils.LogSearchMaxSampleSize
	}
	return limit
}

func configuredMaxGetLogsEntries(cfg models.Config) int {
	if cfg.MaxGetLogsEntries > 0 {
		return cfg.MaxGetLogsEntries
	}
	return models.DefaultMaxGetLogsEntries
}

// shouldChunkGetLogsQuery returns false for pipelines containing an
// "aggregate" or "window_aggregate" stage: chunking those and concatenating
// per-chunk results would produce duplicate group-by keys and mathematically
// wrong aggregates, so they must run as a single, unchunked request.
func shouldChunkGetLogsQuery(logjsonQuery interface{}) bool {
	stages, ok := logjsonQuery.([]map[string]interface{})
	if !ok {
		return false
	}

	return !utils.PipelineHasAggregateStage(stages)
}

var logQueryRetryDelay = 200 * time.Millisecond

func retryableLogQueryStatus(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable
}

func queryRangeWithRetry(ctx context.Context, client *http.Client, cfg models.Config, in apilogs.QueryRangeInput) (*http.Response, error) {
	apiClient := last9api.NewClient(client, cfg)
	resp, err := apilogs.QueryRange(ctx, apiClient, in, apilogs.WithDeadlinePropagation())
	if err != nil || !retryableLogQueryStatus(resp.StatusCode) {
		return resp, err
	}
	utils.DrainResponseBody(resp.Body)
	resp.Body.Close()

	timer := time.NewTimer(logQueryRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return apilogs.QueryRange(ctx, apiClient, in, apilogs.WithDeadlinePropagation())
}

func executeLogJSONQuery(ctx context.Context, client *http.Client, cfg models.Config, logjsonQuery interface{}, startTime, endTime int64, limit int, index string) (map[string]interface{}, error) {
	in := apilogs.QueryRangeInput{Pipeline: logjsonQuery, StartMs: startTime, EndMs: endTime, Limit: limit, Index: index}
	resp, err := queryRangeWithRetry(ctx, client, cfg, in)
	if err != nil {
		return nil, fmt.Errorf("failed to call log JSON query API: %w", err)
	}
	defer resp.Body.Close()

	utils.TagLogUpstreamStatus(ctx, resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "logs query", utils.LogsPipelineSchemaHint)
	}

	var result map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return result, nil
}

func extractResultItems(result map[string]interface{}) (string, []interface{}, error) {
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		return "", nil, fmt.Errorf("logs API response missing data object")
	}

	resultType, ok := data["resultType"].(string)
	if !ok {
		return "", nil, fmt.Errorf("logs API response missing resultType")
	}

	rawItems, exists := data["result"]
	if !exists || rawItems == nil {
		return resultType, []interface{}{}, nil
	}

	items, ok := rawItems.([]interface{})
	if !ok {
		return resultType, nil, fmt.Errorf("logs API response missing result array")
	}

	return resultType, items, nil
}

func countLogEntriesInResultItems(items []interface{}) int {
	total := 0

	for _, item := range items {
		streamData, ok := item.(map[string]interface{})
		if !ok {
			total++
			continue
		}

		values, ok := streamData["values"].([]interface{})
		if !ok {
			total++
			continue
		}

		total += len(values)
	}

	return total
}

func truncateResultItemsByEntryLimit(items []interface{}, limit int) []interface{} {
	if limit <= 0 {
		return nil
	}

	truncated := make([]interface{}, 0, len(items))
	remaining := limit

	for _, item := range items {
		if remaining <= 0 {
			break
		}

		streamData, ok := item.(map[string]interface{})
		if !ok {
			truncated = append(truncated, item)
			remaining--
			continue
		}

		values, ok := streamData["values"].([]interface{})
		if !ok || len(values) <= remaining {
			truncated = append(truncated, item)
			if ok {
				remaining -= len(values)
			} else {
				remaining--
			}
			continue
		}

		cloned := mapsClone(streamData)
		cloned["values"] = slices.Clone(values[:remaining])
		truncated = append(truncated, cloned)
		break
	}

	return truncated
}

func mapsClone(source map[string]interface{}) map[string]interface{} {
	cloned := make(map[string]interface{}, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

func emptyStreamsResponse() map[string]interface{} {
	return map[string]interface{}{
		"data": map[string]interface{}{
			"resultType": "streams",
			"result":     []interface{}{},
		},
	}
}

// parseTimeRangeFromArgs extracts start and end times from GetLogsArgs
func parseTimeRangeFromArgs(args GetLogsArgs) (int64, int64, error) {
	return parseTimeRangeFromArgsAt(args, utils.Now().UTC())
}

func parseTimeRangeFromArgsAt(args GetLogsArgs, now time.Time) (int64, int64, error) {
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

	startTime, endTime, err := utils.GetTimeRangeAt(params, defaultGetLogsLookbackMinutes, now)
	if err != nil {
		return 0, 0, err
	}
	return startTime.UnixMilli(), endTime.UnixMilli(), nil
}

// marshalJSON is a test seam: tests wrap it to count how often a payload is serialized.
var marshalJSON = json.Marshal

// formatJSON formats JSON for display
func formatJSON(data interface{}) string {
	bytes, err := marshalJSON(data)
	if err != nil {
		return fmt.Sprintf("%v", data)
	}
	return string(bytes)
}
