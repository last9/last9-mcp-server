package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxConcurrentGetTraces caps get_traces calls running at once across the
// process: each can hold several 5000-trace chunk bodies, so a burst of calls
// otherwise multiplies peak heap.
const maxConcurrentGetTraces = 3

var getTracesSlots = make(chan struct{}, maxConcurrentGetTraces)

// GetTracesArgs represents the input arguments for the traces query tool
type GetTracesArgs struct {
	TracejsonQuery  []map[string]interface{} `json:"tracejson_query,omitempty" jsonschema:"(Required) JSON pipeline query for traces"`
	StartTimeISO    string                   `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start"`
	EndTimeISO      string                   `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end"`
	LookbackMinutes int                      `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, default 60)"`
	Limit           int                      `json:"limit,omitempty" jsonschema:"Maximum number of traces to return (optional, default: 5000)"`
	Region          string                   `json:"region,omitempty" jsonschema:"Omit for configured datasource region"`
}

// NewGetTracesHandler creates a handler for getting traces using tracejson_query parameter
func NewGetTracesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTracesArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetTracesArgs) (*mcp.CallToolResult, any, error) {
		requestCfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		// Built per call so estimates go to the region the query will read.
		guard := guardrail.New(client, requestCfg)
		// Check if tracejson_query is provided
		if len(args.TracejsonQuery) == 0 {
			return nil, nil, fmt.Errorf("tracejson_query parameter is required. tracejson_query is a JSON array of stages (filter/parse/aggregate/window_aggregate) — see last9://reference/tracejson")
		}

		// Validate the pipeline before forwarding to the API
		if err := SanitizeTraceJSONQuery(args.TracejsonQuery); err != nil {
			return nil, nil, err
		}
		if err := utils.NormalizeWindowAggregateDays(args.TracejsonQuery); err != nil {
			return nil, nil, err
		}
		if args.LookbackMinutes < 0 {
			return nil, nil, fmt.Errorf("lookback_minutes must be at least 1")
		}
		if pipelineHasTraceIDFilter(args.TracejsonQuery) && args.StartTimeISO == "" && args.LookbackMinutes == 0 {
			return nil, nil, fmt.Errorf("TraceId filters require an explicit window: set lookback_minutes or start_time_iso")
		}
		boundFinalSelectLimit(args.TracejsonQuery, effectiveGetTracesLimit(requestCfg, args.Limit))
		startTime, endTime, err := parseTimeRangeFromArgs(args)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to parse time range: %v", err)
		}
		// The estimate and every executed request share this pipeline, so the
		// cost check prices exactly what runs.
		wireQuery := escapeTraceRegexpBackslashes(args.TracejsonQuery).([]map[string]interface{})

		select {
		case getTracesSlots <- struct{}{}:
			defer func() { <-getTracesSlots }()
		case <-ctx.Done():
			return nil, nil, fmt.Errorf(
				"get_traces is busy: %d concurrent get_traces calls were already running on this server and none finished before this call's deadline. Retry shortly; a narrower time window or lower limit makes calls finish sooner: %w",
				maxConcurrentGetTraces, ctx.Err(),
			)
		}

		verdict := guard.Check(ctx, req, guardrail.Query{
			Tool: "get_traces", Signal: guardrail.Traces, Pipeline: wireQuery,
			StartMs: startTime, EndMs: endTime,
		})
		if verdict.Blocked {
			return verdict.RejectionResult(), nil, nil
		}

		result, err := handleTraceJSONQuery(ctx, client, traceJSONQueryInput{
			req:              req,
			cfg:              requestCfg,
			query:            wireQuery,
			args:             args,
			startTime:        startTime,
			endTime:          endTime,
			guardrailVerdict: verdict,
		})
		if err != nil {
			if isTraceUpstreamError(err) {
				return traceToolErrorResult(err), nil, nil
			}
			return nil, nil, err
		}
		return result, nil, nil
	}
}

func pipelineHasTraceIDFilter(stages []map[string]interface{}) bool {
	for _, stage := range stages {
		if stage["type"] == "filter" && conditionReferencesTraceID(stage["query"]) {
			return true
		}
	}
	return false
}

func conditionReferencesTraceID(value any) bool {
	switch typed := value.(type) {
	case map[string]interface{}:
		for _, child := range typed {
			if conditionReferencesTraceID(child) {
				return true
			}
		}
	case []interface{}:
		if len(typed) > 0 && typed[0] == "TraceId" {
			return true
		}
		for _, child := range typed {
			if conditionReferencesTraceID(child) {
				return true
			}
		}
	}
	return false
}

// traceJSONQueryInput is a validated get_traces call: request, region-resolved
// config, the regexp-escaped pipeline sent upstream, args, resolved window and
// the guardrail verdict whose hints the result carries.
type traceJSONQueryInput struct {
	req              *mcp.CallToolRequest
	cfg              models.Config
	query            any
	args             GetTracesArgs
	startTime        int64
	endTime          int64
	guardrailVerdict guardrail.Verdict
}

func handleTraceJSONQuery(ctx context.Context, client *http.Client, input traceJSONQueryInput) (*mcp.CallToolResult, error) {
	args, startTime, endTime := input.args, input.startTime, input.endTime

	result, env, err := fetchTraceJSONQuery(ctx, client, input.cfg, input.query, startTime, endTime, args)
	if err != nil {
		return nil, err
	}
	input.guardrailVerdict.AddHints(&env)
	addGetTracesHints(input.cfg, args, result, &env)
	effectiveLimit := effectiveGetTracesLimit(input.cfg, args.Limit)
	maxLimit := configuredMaxGetTracesEntries(input.cfg)
	if selectLimit, ok := finalSelectLimit(args.TracejsonQuery); ok {
		effectiveLimit = min(effectiveLimit, selectLimit)
		maxLimit = min(maxLimit, maxSelectLimit)
	}
	if utils.PipelineHasSelectStage(args.TracejsonQuery) {
		if err := capTraceResultItems(result, effectiveLimit); err != nil {
			return nil, err
		}
	}
	addTraceJSONGuidance(result, args, traceGuidanceContext{
		startMs:        startTime,
		endMs:          endTime,
		effectiveLimit: effectiveLimit,
		maxLimit:       maxLimit,
	})
	addDefaultTraceWindowMetadata(result, args)
	projectTraceTimes(input.req, result)

	linker := traceResultLinker{builder: deeplink.NewBuilderForConfig(input.cfg), startMs: startTime, endMs: endTime}
	traceLinks, singleTraceID := linker.resultLinks(args.TracejsonQuery, result)
	if len(traceLinks) > 0 {
		result["trace_links"] = traceLinks
	}
	// Compact JSON normally; only an oversized payload goes through the
	// envelope-aware trimmer, which records what it cut.
	text := formatJSON(result)
	if len(text) > utils.MaxResultTextBytes {
		text = utils.FormatQueryResponse(result, &env)
	}
	dashboardURL := linker.builder.BuildTracesLink(startTime, endTime, args.TracejsonQuery, singleTraceID, "")

	toolResult := utils.EnvelopeToolResult(text, env)
	toolResult.Meta = deeplink.ToMeta(dashboardURL)
	return toolResult, nil
}

const maxTraceLinksPerResponse = 10

type traceResultLinker struct {
	builder        *deeplink.Builder
	startMs, endMs int64
}

func (l traceResultLinker) resultLinks(query any, result map[string]interface{}) (map[string]string, string) {
	ids := extractUniqueTraceIDs(result, maxTraceLinksPerResponse)
	links := make(map[string]string, len(ids))
	for _, id := range ids {
		links[id] = l.builder.BuildTracesLink(l.startMs, l.endMs, nil, id, "")
	}
	// Only a filter that pins one TraceId opens in trace mode: a broad filter
	// that matched one trace in this window should still link to the query.
	singleID := ""
	if pipeline, ok := query.([]map[string]interface{}); ok && len(pipeline) == 1 && pipeline[0]["type"] == "filter" {
		if condition, ok := pipeline[0]["query"].(map[string]interface{}); ok {
			singleID, _ = pinnedTraceID(condition)
		}
	}
	return links, singleID
}

// pinnedTraceID returns the TraceId a condition restricts results to. Unlike
// findExactTraceIDInCondition, which is a fetch fast path, it rejects an $or
// unless every branch pins the same TraceId.
func pinnedTraceID(condition map[string]interface{}) (string, bool) {
	if traceID, ok := exactTraceIDEquality(condition["$eq"]); ok {
		return traceID, true
	}
	if conditions, ok := condition["$and"].([]interface{}); ok {
		for _, raw := range conditions {
			if nested, ok := raw.(map[string]interface{}); ok {
				if traceID, ok := pinnedTraceID(nested); ok {
					return traceID, true
				}
			}
		}
	}
	conditions, ok := condition["$or"].([]interface{})
	if !ok || len(conditions) == 0 {
		return "", false
	}
	pinned := ""
	for _, raw := range conditions {
		nested, ok := raw.(map[string]interface{})
		if !ok {
			return "", false
		}
		traceID, ok := pinnedTraceID(nested)
		if !ok || (pinned != "" && traceID != pinned) {
			return "", false
		}
		pinned = traceID
	}
	return pinned, true
}

var (
	traceIDKeyBytes      = []byte("TraceId")
	traceIDSnakeKeyBytes = []byte("trace_id")
	jsonUnicodeEscape    = []byte(`\u`)
)

func extractUniqueTraceIDs(result map[string]interface{}, limit int) []string {
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		return nil
	}
	var (
		seen map[string]struct{}
		ids  []string
	)
	addIDBytes := func(raw []byte) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			return
		}
		if seen != nil {
			if _, exists := seen[string(raw)]; exists {
				return
			}
		} else {
			seen = make(map[string]struct{}, min(limit, 16))
		}
		id := string(raw)
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	addID := func(raw any) {
		id, _ := raw.(string)
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if seen == nil {
			seen = make(map[string]struct{}, min(limit, 16))
		} else if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	inspectItem := func(row map[string]any) {
		if v, ok := row["TraceId"]; ok {
			addID(v)
		} else if v, ok := row["trace_id"]; ok {
			addID(v)
		}
	}
	switch items := data["result"].(type) {
	case []json.RawMessage:
		for _, raw := range items {
			if len(ids) >= limit {
				break
			}
			if id, ok := extractTraceIDBytesFromRaw(raw); ok {
				addIDBytes(id)
			}
		}
	case []any:
		for _, item := range items {
			if len(ids) >= limit {
				break
			}
			switch row := item.(type) {
			case map[string]any:
				inspectItem(row)
			case json.RawMessage:
				if id, ok := extractTraceIDBytesFromRaw(row); ok {
					addIDBytes(id)
				}
			}
		}
	}
	return ids
}

func extractTraceIDBytesFromRaw(raw json.RawMessage) ([]byte, bool) {
	if !bytes.Contains(raw, traceIDKeyBytes) &&
		!bytes.Contains(raw, traceIDSnakeKeyBytes) &&
		!bytes.Contains(raw, jsonUnicodeEscape) {
		return nil, false
	}
	i := skipJSONWS(raw, 0)
	if i >= len(raw) || raw[i] != '{' {
		return nil, false
	}
	i = skipJSONWS(raw, i+1)
	if i >= len(raw) || raw[i] == '}' {
		return nil, false
	}
	var (
		hasPrimary  bool
		primaryVal  []byte
		primaryEsc  bool
		hasFallback bool
		fallbackVal []byte
		fallbackEsc bool
	)
	for {
		keyEnd, keyEsc, ok := scanJSONString(raw, i)
		if !ok {
			return nil, false
		}
		if keyEsc {
			return extractTraceIDViaMap(raw)
		}
		key := raw[i+1 : keyEnd-1]
		i = skipJSONWS(raw, keyEnd)
		if i >= len(raw) || raw[i] != ':' {
			return nil, false
		}
		valStart := skipJSONWS(raw, i+1)
		if valStart >= len(raw) {
			return nil, false
		}
		var (
			valEnd int
			valEsc bool
		)
		if raw[valStart] == '"' {
			valEnd, valEsc, ok = scanJSONString(raw, valStart)
		} else {
			valEnd, ok = scanJSONValue(raw, valStart, 1)
		}
		if !ok {
			return nil, false
		}
		if bytes.Equal(key, traceIDKeyBytes) {
			hasPrimary, primaryVal, primaryEsc = true, raw[valStart:valEnd], valEsc
		} else if bytes.Equal(key, traceIDSnakeKeyBytes) {
			hasFallback, fallbackVal, fallbackEsc = true, raw[valStart:valEnd], valEsc
		}
		i = skipJSONWS(raw, valEnd)
		if i >= len(raw) {
			return nil, false
		}
		if raw[i] == '}' {
			break
		}
		if raw[i] != ',' {
			return nil, false
		}
		i = skipJSONWS(raw, i+1)
	}
	var val []byte
	var valEsc bool
	if hasPrimary {
		val, valEsc = primaryVal, primaryEsc
	} else if hasFallback {
		val, valEsc = fallbackVal, fallbackEsc
	} else {
		return nil, false
	}
	if len(val) < 2 || val[0] != '"' {
		return nil, false
	}
	if !valEsc {
		return val[1 : len(val)-1], true
	}
	var id string
	if json.Unmarshal(val, &id) != nil {
		return nil, false
	}
	return []byte(id), true
}

func extractTraceIDViaMap(raw json.RawMessage) ([]byte, bool) {
	var row map[string]any
	if json.Unmarshal(raw, &row) != nil {
		return nil, false
	}
	if v, ok := row["TraceId"]; ok {
		id, ok := v.(string)
		return []byte(id), ok
	}
	if v, ok := row["trace_id"]; ok {
		id, ok := v.(string)
		return []byte(id), ok
	}
	return nil, false
}

func addDefaultTraceWindowMetadata(result map[string]interface{}, args GetTracesArgs) {
	if args.StartTimeISO == "" && args.LookbackMinutes == 0 {
		result["window_source"] = "default"
		result["window_minutes"] = utils.DefaultLookbackMinutes
	}
}

func addGetTracesHints(cfg models.Config, args GetTracesArgs, result map[string]interface{}, env *utils.ResultEnvelope) {
	if maxEntries := configuredMaxGetTracesEntries(cfg); args.Limit > maxEntries {
		env.Hint(fmt.Sprintf("limit %d exceeds the configured maximum of %d rows; at most %d were requested.", args.Limit, maxEntries, maxEntries))
	}
	// An empty aggregate is the answer; only an empty span search suggests a wrong field or scope.
	if utils.PipelineHasAggregateStage(args.TracejsonQuery) || utils.PipelineHasSelectStage(args.TracejsonQuery) {
		return
	}
	if items, err := extractTraceResultItems(result); err == nil && len(items) == 0 {
		env.Hint("No spans matched. Before concluding there are none, confirm field names and values with get_trace_attributes_for_pipeline and get_trace_attribute_values, or widen the time range.")
	}
}

// fetchTraceJSONQuery executes the trace query by resolving an
// AdaptiveLoadingConfig (parallelism + chunk size) for the requested window,
// splitting via utils.GetAdaptiveChunks, and fetching the chunks newest-first
// until the effective limit is filled. An exact trace_id lookup short-
// circuits chunking entirely (see extractExactTraceIDLookup).
func fetchTraceJSONQuery(ctx context.Context, client *http.Client, cfg models.Config, tracejsonQuery interface{}, startMs, endMs int64, args GetTracesArgs) (map[string]interface{}, utils.ResultEnvelope, error) {
	var env utils.ResultEnvelope
	chunkingDebug := chunkingDebugEnabled()
	effectiveLimit := effectiveGetTracesLimit(cfg, args.Limit)

	if traceID, ok := extractExactTraceIDLookup(args.TracejsonQuery); ok {
		if chunkingDebug {
			log.Printf(
				"[chunking] get_traces exact trace_id lookup detected trace_id=%s using single request start_ms=%d end_ms=%d effective_limit=%d",
				traceID,
				startMs,
				endMs,
				effectiveLimit,
			)
		}
		return executeTraceJSONQueryWithinLimit(ctx, client, cfg, tracejsonQuery, startMs, endMs, effectiveLimit)
	}

	// Chunking changes aggregate results and turns select's global top-N into
	// per-chunk top-N, so both pipeline shapes run over the full window.
	if utils.PipelineHasAggregateStage(args.TracejsonQuery) || utils.PipelineHasSelectStage(args.TracejsonQuery) {
		if chunkingDebug {
			log.Printf(
				"[chunking] get_traces aggregate stage detected, using single request start_ms=%d end_ms=%d effective_limit=%d",
				startMs,
				endMs,
				effectiveLimit,
			)
		}
		return executeTraceJSONQueryWithinLimit(ctx, client, cfg, tracejsonQuery, startMs, endMs, effectiveLimit)
	}

	// Trace pipelines never reference the Body field, so HasExpensiveBodyParsing
	// is always false here — adaptive config falls through to the time-range
	// rules, exactly as the frontend would treat a non-body-search query.
	//
	// ShouldOptimizeLineFilterQuery is intentionally left at the zero value
	// (false). The frontend toggles it via a feature flag to engage Rule 0
	// (1–2 parallel chunks for expensive body searches with line-filter
	// optimization). MCP has no equivalent flag today, so Rule 0 is dormant.
	// For traces this is doubly moot — there's no Body field — but the
	// comment is kept for parity with the logs call sites.
	adaptiveCfg := utils.GetAdaptiveLoadingConfig(utils.AdaptiveLoadingInput{
		StartMs:  startMs,
		EndMs:    endMs,
		Pipeline: args.TracejsonQuery,
	})
	chunks := utils.GetAdaptiveChunks(startMs, endMs, adaptiveCfg)
	if len(chunks) == 0 {
		if chunkingDebug {
			log.Printf("[chunking] get_traces produced no chunks start_ms=%d end_ms=%d limit=%d", startMs, endMs, args.Limit)
		}
		return emptyTracesResponse(), env, nil
	}

	if chunkingDebug {
		log.Printf(
			"[chunking] get_traces chunking enabled chunks=%d max_parallel=%d chunk_size_ms=%d start_ms=%d end_ms=%d requested_limit=%d effective_limit=%d reason=%q",
			len(chunks), adaptiveCfg.MaxParallelChunks, adaptiveCfg.ChunkSizeMs, startMs, endMs, args.Limit, effectiveLimit, adaptiveCfg.Reason,
		)
		// Preserved from the pre-refactor format so existing log greps
		// matching `requested limit capped` keep working.
		if args.Limit > 0 && args.Limit > effectiveLimit {
			log.Printf(
				"[chunking] get_traces requested limit capped requested_limit=%d configured_max=%d",
				args.Limit,
				effectiveLimit,
			)
		}
	}

	var (
		baseResponse map[string]interface{}
		mergedItems  = make([]json.RawMessage, 0)
		matched      int
		completed    int
		remaining    = effectiveLimit
		// partialErr carries chunk context (e.g. "chunk 3/6 failed: ...") and
		// is used both for the all-chunks-failed hard error and for the
		// partial-result annotation when some chunks succeeded. Wrapping the
		// underlying error via %w preserves errors.Is/As behaviour.
		partialErr error
	)

	// Chunks are merged newest-first as they arrive, with at most
	// MaxParallelChunks fetched or held at once. Each chunk asks only for the
	// budget still unfilled when it starts, and none starts once it is filled.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	clientErr := make(chan utils.ChunkResult[map[string]interface{}], 1)
	inFlight := make([]chan utils.ChunkResult[map[string]interface{}], 0, adaptiveCfg.MaxParallelChunks)
	next := 0
	startNextChunk := func() {
		idx, chunk, limit := next, chunks[next], remaining+1
		done := make(chan utils.ChunkResult[map[string]interface{}], 1)
		go func() {
			chunkCtx, cancelChunk := context.WithTimeout(ctx, constants.PerChunkHTTPTimeout)
			defer cancelChunk()
			value, err := executeTraceJSONQuery(chunkCtx, client, cfg, tracejsonQuery, chunk.StartMs, chunk.EndMs, limit)
			result := utils.ChunkResult[map[string]interface{}]{Index: idx, Chunk: chunk, Value: value, Err: err}
			// Every chunk sends the same query, so a 400/422 answers them all. Cancel
			// here: waiting for the in-order merge would refill a slot per success.
			if isTraceClientRequestError(err) {
				select {
				case clientErr <- result:
					cancel()
				default:
				}
			}
			done <- result
		}()
		inFlight = append(inFlight, done)
		next++
	}

	for remaining > 0 {
		for next < len(chunks) && len(inFlight) < adaptiveCfg.MaxParallelChunks && ctx.Err() == nil {
			startNextChunk()
		}
		if len(inFlight) == 0 {
			break
		}
		r := <-inFlight[0]
		inFlight = inFlight[1:]

		if r.Err != nil {
			// Report the client error, not the cancellation it caused here.
			select {
			case r = <-clientErr:
			default:
			}
		}
		chunkNum := r.Index + 1
		completed = chunkNum

		if r.Err != nil {
			slog.Error("chunked trace query failed",
				"tool", "get_traces",
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"start_ms", r.Chunk.StartMs,
				"end_ms", r.Chunk.EndMs,
				"err", traceLogCause(r.Err),
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d failed: %w", chunkNum, len(chunks), r.Err)
			}
			if isTraceClientRequestError(r.Err) {
				break
			}
			continue
		}

		items, err := extractTraceResultItems(r.Value)
		if err != nil {
			slog.Error("chunked trace query parse failed",
				"tool", "get_traces",
				"chunk_index", chunkNum,
				"total_chunks", len(chunks),
				"err", err,
			)
			if partialErr == nil {
				partialErr = fmt.Errorf("chunk %d/%d failed to parse: %w", chunkNum, len(chunks), err)
			}
			continue
		}

		if baseResponse == nil {
			baseResponse = r.Value
		}
		matched += len(items)

		kept := min(len(items), remaining)
		mergedItems = append(mergedItems, items[:kept]...)
		remaining -= kept

		if chunkingDebug {
			log.Printf(
				"[chunking] get_traces chunk result chunk=%d/%d kept_traces=%d remaining_limit=%d",
				chunkNum,
				len(chunks),
				kept,
				remaining,
			)
		}
	}

	if baseResponse == nil {
		if partialErr != nil {
			return nil, env, partialErr
		}
		return emptyTracesResponse(), env, nil
	}

	data, ok := baseResponse["data"].(map[string]interface{})
	if !ok {
		return nil, env, fmt.Errorf("traces API response missing data object")
	}
	data["result"] = mergedItems

	if partialErr != nil {
		return nil, env, fmt.Errorf("%w (window start_ms=%d end_ms=%d)", partialErr, startMs, endMs)
	}
	if matched > effectiveLimit {
		env.Truncate(effectiveLimit)
	} else if completed < len(chunks) {
		env.Skip(fmt.Sprintf("%d older trace chunks after reaching limit", len(chunks)-completed))
	}
	if chunkingDebug {
		log.Printf(
			"[chunking] get_traces chunking complete chunks=%d returned_traces=%d start_ms=%d end_ms=%d",
			len(chunks), len(mergedItems), startMs, endMs,
		)
	}

	return baseResponse, env, nil
}

// executeTraceJSONQueryWithinLimit runs one unchunked request for limit+1 rows
// and trims to limit, recording in the envelope whether more matched.
func executeTraceJSONQueryWithinLimit(ctx context.Context, client *http.Client, cfg models.Config, tracejsonQuery interface{}, startMs, endMs int64, limit int) (map[string]interface{}, utils.ResultEnvelope, error) {
	var env utils.ResultEnvelope
	result, err := executeTraceJSONQuery(ctx, client, cfg, tracejsonQuery, startMs, endMs, limit+1)
	if err != nil {
		return nil, env, err
	}
	items, err := extractTraceResultItems(result)
	if err == nil && len(items) > limit {
		result["data"].(map[string]interface{})["result"] = items[:limit]
		env.Truncate(limit)
	}
	return result, env, nil
}

// executeTraceJSONQuery performs a single API call for a given time window.
func executeTraceJSONQuery(ctx context.Context, client *http.Client, cfg models.Config, tracejsonQuery interface{}, startMs, endMs int64, limit int) (map[string]interface{}, error) {
	resp, err := utils.MakeTracesJSONQueryAPI(ctx, client, cfg, tracejsonQuery, startMs, endMs, limit)
	if err != nil {
		var transportErr *utils.HTTPTransportError
		if errors.As(err, &transportErr) {
			return nil, newTraceTransportError(transportErr)
		}
		return nil, fmt.Errorf("failed to prepare trace data request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, newTracePipelineHTTPErrorForRegion(resp, cfg.Region)
	}

	result, err := decodeTraceQueryResponse(resp.Body)
	if err != nil {
		return nil, newTraceInvalidResponseError(err)
	}
	return result, nil
}

func escapeTraceRegexpBackslashes(value any) any {
	switch typed := value.(type) {
	case []map[string]interface{}:
		items := make([]map[string]interface{}, len(typed))
		for i, item := range typed {
			items[i] = escapeTraceRegexpBackslashes(item).(map[string]interface{})
		}
		return items
	case []interface{}:
		items := make([]interface{}, len(typed))
		for i, item := range typed {
			items[i] = escapeTraceRegexpBackslashes(item)
		}
		return items
	case map[string]interface{}:
		item := make(map[string]interface{}, len(typed))
		for key, child := range typed {
			item[key] = escapeTraceRegexpBackslashes(child)
		}
		if parser, _ := typed["parser"].(string); parser == "regexp" {
			if pattern, ok := typed["pattern"].(string); ok {
				item["pattern"] = escapeTraceRegexpPattern(pattern)
			}
		}
		for _, operator := range []string{"$regex", "$notregex", "$iregex", "$inotregex"} {
			args, ok := item[operator].([]interface{})
			if !ok || len(args) != 2 {
				continue
			}
			if pattern, ok := args[1].(string); ok {
				args[1] = escapeTraceRegexpPattern(pattern)
			}
		}
		return item
	default:
		return value
	}
}

func escapeTraceRegexpPattern(pattern string) string {
	var escaped strings.Builder
	escaped.Grow(len(pattern) * 2)
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '\\' {
			escaped.WriteByte(pattern[i])
			continue
		}
		if i+1 < len(pattern) && pattern[i+1] == '\\' {
			escaped.WriteString(`\\\\`)
			i++
			continue
		}
		if i+3 < len(pattern) && pattern[i+1] == 'x' && isHexByte(pattern[i+2]) && isHexByte(pattern[i+3]) {
			escaped.WriteString(`\\x{`)
			escaped.WriteString(pattern[i+2 : i+4])
			escaped.WriteByte('}')
			i += 3
			continue
		}
		escaped.WriteString(`\\`)
	}
	return escaped.String()
}

func isHexByte(value byte) bool {
	return value >= '0' && value <= '9' || value >= 'a' && value <= 'f' || value >= 'A' && value <= 'F'
}

// decodeTraceQueryResponse slices fields and data.result items out of one
// buffer: copying through intermediate RawMessage maps multiplies peak heap
// and rounds integers past 2^53 if decoded into generic maps.
func decodeTraceQueryResponse(body io.Reader) (map[string]interface{}, error) {
	buf, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	if cap(buf)-len(buf) > len(buf)/4 {
		trimmed := make([]byte, len(buf))
		copy(trimmed, buf)
		buf = trimmed
	}
	i := skipJSONWS(buf, 0)
	if i >= len(buf) {
		return nil, io.EOF
	}
	if buf[i] != '{' {
		return nil, fmt.Errorf("traces API response is not a JSON object")
	}
	result := make(map[string]interface{})
	i = skipJSONWS(buf, i+1)
	if i >= len(buf) {
		return nil, io.ErrUnexpectedEOF
	}
	if buf[i] == '}' {
		return result, nil
	}
	for {
		keyEnd, keyEsc, ok := scanJSONString(buf, i)
		if !ok {
			return nil, fmt.Errorf("invalid traces API JSON key")
		}
		key, ok := decodeJSONStringToken(buf[i:keyEnd], keyEsc)
		if !ok {
			return nil, fmt.Errorf("invalid traces API JSON key")
		}
		i = skipJSONWS(buf, keyEnd)
		if i >= len(buf) || buf[i] != ':' {
			return nil, fmt.Errorf("invalid traces API JSON object")
		}
		valStart := skipJSONWS(buf, i+1)
		if valStart >= len(buf) {
			return nil, io.ErrUnexpectedEOF
		}
		var valEnd int
		if key == "data" && buf[valStart] == '{' {
			var data map[string]interface{}
			data, valEnd, ok = decodeTraceDataObject(buf, valStart)
			if !ok {
				return nil, fmt.Errorf("invalid traces API data object")
			}
			result[key] = data
		} else {
			valEnd, ok = scanJSONValue(buf, valStart, 1)
			if !ok {
				return nil, fmt.Errorf("invalid traces API JSON value")
			}
			result[key] = json.RawMessage(buf[valStart:valEnd:valEnd])
		}
		i = skipJSONWS(buf, valEnd)
		if i >= len(buf) {
			return nil, io.ErrUnexpectedEOF
		}
		if buf[i] == '}' {
			return result, nil
		}
		if buf[i] != ',' {
			return nil, fmt.Errorf("invalid traces API JSON object")
		}
		i = skipJSONWS(buf, i+1)
	}
}

func decodeTraceDataObject(buf []byte, start int) (map[string]interface{}, int, bool) {
	data := make(map[string]interface{})
	i := skipJSONWS(buf, start+1)
	if i >= len(buf) {
		return nil, 0, false
	}
	if buf[i] == '}' {
		return data, i + 1, true
	}
	for {
		keyEnd, keyEsc, ok := scanJSONString(buf, i)
		if !ok {
			return nil, 0, false
		}
		key, ok := decodeJSONStringToken(buf[i:keyEnd], keyEsc)
		if !ok {
			return nil, 0, false
		}
		i = skipJSONWS(buf, keyEnd)
		if i >= len(buf) || buf[i] != ':' {
			return nil, 0, false
		}
		valStart := skipJSONWS(buf, i+1)
		if valStart >= len(buf) {
			return nil, 0, false
		}
		var valEnd int
		if key == "result" && buf[valStart] == '[' {
			var items []json.RawMessage
			items, valEnd, ok = decodeTraceResultArray(buf, valStart)
			if !ok {
				return nil, 0, false
			}
			data[key] = items
		} else if key == "result" && bytes.HasPrefix(buf[valStart:], []byte("null")) {
			valEnd = valStart + 4
			data[key] = ([]json.RawMessage)(nil)
		} else {
			valEnd, ok = scanJSONValue(buf, valStart, 2)
			if !ok {
				return nil, 0, false
			}
			data[key] = json.RawMessage(buf[valStart:valEnd:valEnd])
		}
		i = skipJSONWS(buf, valEnd)
		if i >= len(buf) {
			return nil, 0, false
		}
		if buf[i] == '}' {
			return data, i + 1, true
		}
		if buf[i] != ',' {
			return nil, 0, false
		}
		i = skipJSONWS(buf, i+1)
	}
}

func decodeTraceResultArray(buf []byte, start int) ([]json.RawMessage, int, bool) {
	items := make([]json.RawMessage, 0)
	i := skipJSONWS(buf, start+1)
	if i >= len(buf) {
		return nil, 0, false
	}
	if buf[i] == ']' {
		return items, i + 1, true
	}
	for {
		valEnd, ok := scanJSONValue(buf, i, 3)
		if !ok {
			return nil, 0, false
		}
		items = append(items, json.RawMessage(buf[i:valEnd:valEnd]))
		i = skipJSONWS(buf, valEnd)
		if i >= len(buf) {
			return nil, 0, false
		}
		if buf[i] == ']' {
			return items, i + 1, true
		}
		if buf[i] != ',' {
			return nil, 0, false
		}
		i = skipJSONWS(buf, i+1)
	}
}

// extractTraceResultItems pulls the result array from a traces API response.
func extractTraceResultItems(result map[string]interface{}) ([]json.RawMessage, error) {
	data, ok := result["data"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("traces API response missing data object")
	}

	switch items := data["result"].(type) {
	case nil:
		return []json.RawMessage{}, nil
	case []json.RawMessage:
		return items, nil
	default:
		return nil, fmt.Errorf("traces API response result is not an array")
	}
}

func capTraceResultItems(result map[string]interface{}, limit int) error {
	items, err := extractTraceResultItems(result)
	if err != nil {
		return err
	}
	if len(items) <= limit {
		return nil
	}
	result["data"].(map[string]interface{})["result"] = items[:limit]
	return nil
}

// effectiveGetTracesLimit returns the capped limit to use across all chunks.
func effectiveGetTracesLimit(cfg models.Config, requestedLimit int) int {
	maxEntries := configuredMaxGetTracesEntries(cfg)
	if requestedLimit <= 0 {
		return maxEntries
	}
	if requestedLimit > maxEntries {
		return maxEntries
	}
	return requestedLimit
}

func configuredMaxGetTracesEntries(cfg models.Config) int {
	if cfg.MaxGetTracesEntries > 0 {
		return cfg.MaxGetTracesEntries
	}
	return models.DefaultMaxGetTracesEntries
}

// emptyTracesResponse returns a minimal valid empty traces response.
func emptyTracesResponse() map[string]interface{} {
	return map[string]interface{}{
		"data": map[string]interface{}{
			"result": []json.RawMessage{},
		},
	}
}

// parseTimeRangeFromArgs extracts start and end times from GetTracesArgs
func parseTimeRangeFromArgs(args GetTracesArgs) (int64, int64, error) {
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

	startTime, endTime, err := utils.GetTimeRange(params, utils.DefaultLookbackMinutes)
	if err != nil {
		return 0, 0, err
	}
	return startTime.UnixMilli(), endTime.UnixMilli(), nil
}

// formatJSON formats JSON for display
func formatJSON(data interface{}) string {
	bytes, err := json.Marshal(data)
	if err != nil {
		return fmt.Sprintf("%v", data)
	}
	return string(bytes)
}

func extractExactTraceIDLookup(pipeline []map[string]interface{}) (string, bool) {
	if len(pipeline) != 1 {
		return "", false
	}

	filterStep := pipeline[0]
	stepType, _ := filterStep["type"].(string)
	if stepType != "filter" {
		return "", false
	}

	query, ok := filterStep["query"].(map[string]interface{})
	if !ok {
		return "", false
	}

	return findExactTraceIDInCondition(query)
}

// findExactTraceIDInCondition returns a trace ID fast-path when an exact
// TraceId equality appears anywhere in the condition tree. The helper walks
// both "$and" and "$or" groups via findExactTraceIDInConditionGroup; while
// "$or" can semantically mean "this TraceId OR other conditions" and therefore
// still match multiple traces, we intentionally treat any TraceId equality as a
// signal to avoid chunking and favor performance.
func findExactTraceIDInCondition(condition map[string]interface{}) (string, bool) {
	if traceID, ok := exactTraceIDEquality(condition["$eq"]); ok {
		return traceID, true
	}

	if traceID, ok := findExactTraceIDInConditionGroup(condition["$and"]); ok {
		return traceID, true
	}

	if traceID, ok := findExactTraceIDInConditionGroup(condition["$or"]); ok {
		return traceID, true
	}

	return "", false
}

func findExactTraceIDInConditionGroup(rawConditions interface{}) (string, bool) {
	conditions, ok := rawConditions.([]interface{})
	if !ok {
		return "", false
	}

	for _, rawCondition := range conditions {
		nestedCondition, ok := rawCondition.(map[string]interface{})
		if !ok {
			continue
		}
		if traceID, ok := findExactTraceIDInCondition(nestedCondition); ok {
			return traceID, true
		}
	}
	return "", false
}

func exactTraceIDEquality(rawEq interface{}) (string, bool) {
	eqArgs, ok := rawEq.([]interface{})
	if !ok || len(eqArgs) != 2 {
		return "", false
	}

	field, fieldOK := eqArgs[0].(string)
	traceID, traceOK := eqArgs[1].(string)
	if !fieldOK || !traceOK {
		return "", false
	}
	if field != "TraceId" {
		return "", false
	}

	traceID = strings.TrimSpace(traceID)
	if traceID == "" {
		return "", false
	}

	return traceID, true
}
