package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/trace"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
)

// LogSearchMaxSampleSize is the server-side maximum for log search limits.
// The log search endpoint rejects a larger limit. Clamped here so an operator's
// --max_get_logs_entries cannot turn into a failure on every request.
const LogSearchMaxSampleSize = 5000

// LogSearchRequest is one server-side log search, in the terms every log tool
// already has. Deliberately free of GetLogsArgs, deeplinks and tool-specific
// limits so a second caller adopts it by swapping one function call.
type LogSearchRequest struct {
	// Op names the call in error messages, e.g. "logs query".
	Op       string
	Pipeline any
	// StartMs and EndMs are milliseconds; the wire format is seconds.
	StartMs int64
	EndMs   int64
	// Limit of 0 is omitted. The endpoint rejects a limit on aggregate and
	// dataframe pipelines, so callers must leave it unset for those.
	Limit int
	// Index is normalized and validated here; a bare name is an error rather
	// than a silent query against the default table.
	Index string
	// Direction empty is omitted, letting the server apply its own default.
	Direction string
}

func (r LogSearchRequest) body(region string) (map[string]any, error) {
	index, err := NormalizeLogIndex(r.Index)
	if err != nil {
		return nil, err
	}

	body := map[string]any{
		"region":   region,
		"start":    r.StartMs / 1000,
		"end":      r.EndMs / 1000,
		"pipeline": r.Pipeline,
	}
	if index != "" {
		body["index"] = index
	}
	if r.Direction != "" {
		body["direction"] = r.Direction
	}
	if r.Limit > 0 {
		limit := r.Limit
		if limit > LogSearchMaxSampleSize {
			limit = LogSearchMaxSampleSize
		}
		body["limit"] = limit
	}
	return body, nil
}

// MakeLogSearchAPI posts one search to the server-side log search endpoint.
// Non-200 responses are returned rather than raised, so the caller can run them
// through NewUpstreamHTTPError with its own operation name and hint.
func MakeLogSearchAPI(
	ctx context.Context, client *http.Client, cfg models.Config, req LogSearchRequest,
) (*http.Response, error) {
	if client == nil {
		return nil, errors.New("http client cannot be nil")
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		return nil, errors.New("API base URL cannot be empty")
	}
	token := cfg.TokenManager.GetAccessToken(ctx)
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("access token cannot be empty")
	}

	body, err := req.body(cfg.Region)
	if err != nil {
		return nil, err
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal log search request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(
		ctx, http.MethodPost, cfg.APIBaseURL+constants.EndpointLogSearch, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	setServiceLogsHeaders(httpReq, token)

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	return resp, nil
}

var logSearchRetryDelay = time.Second

// ErrLogSearchTimeout matches a search that outlived its time budget.
var ErrLogSearchTimeout = errors.New("log search timed out")

type logSearchTimeoutError struct {
	op     string
	budget time.Duration
}

func (e *logSearchTimeoutError) Error() string {
	return fmt.Sprintf("%s timed out after %s; body text searches over wide windows are the usual cause. %s",
		e.op, e.budget, timeoutNarrowingAdvice)
}

func (e *logSearchTimeoutError) Is(target error) bool { return target == ErrLogSearchTimeout }

// SystemError marks the exhausted budget as the backend being slow, not a bad request.
func (e *logSearchTimeoutError) SystemError() bool { return true }

// CallerStoppedError reports a search the caller ended, by a cancel or by its
// own deadline arriving before the search's budget. The scan was not slow, so
// it carries no narrowing advice.
type CallerStoppedError struct {
	Op    string
	Cause error // context.Canceled or context.DeadlineExceeded
}

// CallerStopped returns the error for op once ctx has ended.
func CallerStopped(ctx context.Context, op string) error {
	return &CallerStoppedError{Op: op, Cause: ctx.Err()}
}

func (e *CallerStoppedError) Error() string {
	if errors.Is(e.Cause, context.DeadlineExceeded) {
		return fmt.Sprintf("%s stopped at the caller's deadline: %v", e.Op, e.Cause)
	}
	return fmt.Sprintf("%s cancelled: %v", e.Op, e.Cause)
}

func (e *CallerStoppedError) Unwrap() error { return e.Cause }

func logSearchBudget(cfg models.Config) time.Duration {
	if cfg.LogSearchTimeout > 0 {
		return cfg.LogSearchTimeout
	}
	return constants.LogSearchTimeout
}

// SearchLogs runs one search until the caller's cancel or deadline, or the log
// search budget, whichever comes first. The endpoint takes no budget of its own,
// so it is applied here and covers reading the body as well as the headers.
func SearchLogs(
	ctx context.Context, client *http.Client, cfg models.Config, req LogSearchRequest,
) (map[string]any, error) {
	TagLogSearchPath(ctx, LogSearchPathAPI)
	budget := logSearchBudget(cfg)
	searchCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	result, err := searchLogs(searchCtx, client, cfg, req)
	switch {
	case err == nil:
		return result, nil
	case ctx.Err() != nil:
		return nil, CallerStopped(ctx, req.Op)
	case isTimeout(searchCtx, err):
		return nil, &logSearchTimeoutError{op: req.Op, budget: budget}
	}
	return nil, err
}

func searchLogs(
	ctx context.Context, client *http.Client, cfg models.Config, req LogSearchRequest,
) (map[string]any, error) {
	resp, err := postLogSearchWithRetry(ctx, client, cfg, req)
	if err != nil {
		return nil, fmt.Errorf("failed to call log search API: %w", err)
	}
	defer resp.Body.Close()

	TagLogUpstreamStatus(ctx, resp.StatusCode)
	if resp.StatusCode != http.StatusOK {
		return nil, NewUpstreamHTTPError(resp, req.Op, LogsPipelineSchemaHint)
	}
	result, err := DecodeLogSearchResponse(resp)
	if err != nil {
		return nil, err
	}
	tagLogSearchStrategy(ctx, result)
	return result, nil
}

// postLogSearchWithRetry retries a 502 or 503 once: the search is read-only and
// those name a gateway or backend that was briefly unavailable. Other statuses
// are returned as is, since an unchanged rerun would fail the same way.
func postLogSearchWithRetry(
	ctx context.Context, client *http.Client, cfg models.Config, req LogSearchRequest,
) (*http.Response, error) {
	span := trace.SpanFromContext(ctx)
	resp, err := MakeLogSearchAPI(ctx, client, cfg, req)
	if err != nil || !retryableLogSearchStatus(resp.StatusCode) {
		span.SetAttributes(attrLogSearchAttempts.Int(1))
		return resp, err
	}

	span.SetAttributes(attrLogSearchAttempts.Int(2), attrLogSearchRetriedStatus.Int(resp.StatusCode))
	DrainResponseBody(resp.Body)
	resp.Body.Close()

	timer := time.NewTimer(logSearchRetryDelay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
	}
	return MakeLogSearchAPI(ctx, client, cfg, req)
}

func retryableLogSearchStatus(status int) bool {
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable
}

func isTimeout(ctx context.Context, err error) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// densestBucketCount is how many buckets the summary keeps. Fixed so a wide
// search cannot spend unbounded context: the agent's question is "where is the
// data dense", which a handful of buckets answers as well as hundreds.
const densestBucketCount = 5

var maxLogSearchResponseBytes int64 = 64 << 20

type logVolumeSeries struct {
	Metric map[string]string `json:"metric"`
	Values []logBucketCount  `json:"values"`
}

type logBucketCount struct {
	TS    int64
	Count float64
}

// UnmarshalJSON reads the [timestamp, count] pair. The timestamp is accepted as
// an integer or float (truncated to seconds) and the count as a JSON string or
// number, since upstream column types emit "412", "412.000000", and bare 412.
func (b *logBucketCount) UnmarshalJSON(data []byte) error {
	parsed, next, err := parseLogBucketCountAt(data, 0)
	if err != nil {
		return err
	}
	if skipJSONWS(data, next) != len(data) {
		return errors.New("log search: trailing data in bucket count")
	}
	*b = parsed
	return nil
}

func skipJSONWS(data []byte, i int) int {
	for i < len(data) {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanJSONNumber(data []byte, i int) ([]byte, int, bool) {
	start := i
	if i < len(data) && data[i] == '-' {
		i++
	}
	if i >= len(data) {
		return nil, start, false
	}
	if data[i] == '0' {
		i++
	} else if data[i] >= '1' && data[i] <= '9' {
		i++
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	} else {
		return nil, start, false
	}
	if i < len(data) && data[i] == '.' {
		i++
		fracStart := i
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == fracStart {
			return nil, start, false
		}
	}
	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		expStart := i
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == expStart {
			return nil, start, false
		}
	}
	return data[start:i], i, true
}

func scanJSONString(data []byte, i int) (int, bool, bool) {
	if i >= len(data) || data[i] != '"' {
		return i, false, false
	}
	i++
	hasEscape := false
	for i < len(data) {
		c := data[i]
		if c == '"' {
			return i + 1, hasEscape, true
		}
		if c == '\\' {
			hasEscape = true
			i += 2
			continue
		}
		if c < 0x20 {
			return i, hasEscape, false
		}
		i++
	}
	return i, hasEscape, false
}

func parseBucketTimestamp(raw []byte) (int64, error) {
	if !bytes.ContainsAny(raw, ".eE") {
		if ts, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
			return ts, nil
		}
	}
	ts, err := strconv.ParseFloat(string(raw), 64)
	if err != nil {
		return 0, err
	}
	return int64(ts), nil
}

func parseBucketCountValue(data []byte, i int) (float64, int, error) {
	if i >= len(data) {
		return 0, i, errors.New("log search: bucket count: missing value")
	}
	if data[i] == '"' {
		end, hasEscape, ok := scanJSONString(data, i)
		if !ok {
			return 0, i, errors.New("log search: bucket count: invalid string")
		}
		if hasEscape {
			var s string
			if err := json.Unmarshal(data[i:end], &s); err != nil {
				return 0, i, fmt.Errorf("log search: bucket count: %w", err)
			}
			count, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return 0, i, fmt.Errorf("log search: bucket count %q: %w", s, err)
			}
			return count, end, nil
		}
		rawStr := data[i+1 : end-1]
		count, err := strconv.ParseFloat(string(rawStr), 64)
		if err != nil {
			return 0, i, fmt.Errorf("log search: bucket count %q: %w", string(rawStr), err)
		}
		return count, end, nil
	}
	numRaw, next, ok := scanJSONNumber(data, i)
	if !ok {
		return 0, i, errors.New("log search: bucket count: expected string or number")
	}
	count, err := strconv.ParseFloat(string(numRaw), 64)
	if err != nil {
		return 0, i, fmt.Errorf("log search: bucket count: %w", err)
	}
	return count, next, nil
}

func parseLogBucketCountAt(data []byte, i int) (logBucketCount, int, error) {
	i = skipJSONWS(data, i)
	if i >= len(data) || data[i] != '[' {
		return logBucketCount{}, i, errors.New("log search: bucket count must be an array")
	}
	i = skipJSONWS(data, i+1)
	tsRaw, next, ok := scanJSONNumber(data, i)
	if !ok {
		return logBucketCount{}, i, errors.New("log search: bucket timestamp: expected number")
	}
	ts, err := parseBucketTimestamp(tsRaw)
	if err != nil {
		return logBucketCount{}, i, fmt.Errorf("log search: bucket timestamp: %w", err)
	}
	i = skipJSONWS(data, next)
	if i >= len(data) || data[i] != ',' {
		return logBucketCount{}, i, errors.New("log search: bucket count: expected comma")
	}
	i = skipJSONWS(data, i+1)
	count, next, err := parseBucketCountValue(data, i)
	if err != nil {
		return logBucketCount{}, i, err
	}
	i = skipJSONWS(data, next)
	if i >= len(data) || data[i] != ']' {
		return logBucketCount{}, i, errors.New("log search: bucket count must have 2 elements")
	}
	// A non-finite count marshals to nothing: json.Marshal fails on NaN and Inf,
	// so one bad bucket would sink the whole tool response at output time.
	if math.IsNaN(count) || math.IsInf(count, 0) {
		return logBucketCount{}, i, fmt.Errorf("log search: bucket count is not finite: %v", count)
	}
	return logBucketCount{TS: ts, Count: count}, i + 1, nil
}

func skipJSONRawValue(data []byte, i int) (int, bool) {
	i = skipJSONWS(data, i)
	if i >= len(data) {
		return i, false
	}
	switch data[i] {
	case '"':
		end, _, ok := scanJSONString(data, i)
		return end, ok
	case '{', '[':
		depth := 1
		i++
		for i < len(data) {
			switch data[i] {
			case '"':
				end, _, ok := scanJSONString(data, i)
				if !ok {
					return i, false
				}
				i = end
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
			i++
		}
		return i, false
	default:
		start := i
		for i < len(data) {
			switch data[i] {
			case ' ', '\t', '\r', '\n', ',', '}', ']':
				return i, i > start
			}
			i++
		}
		return i, i > start
	}
}

func skipJSONNull(data []byte, i int) (int, bool) {
	if i+4 <= len(data) && string(data[i:i+4]) == "null" {
		return i + 4, true
	}
	return i, false
}

func validateVolumeMetric(data []byte, i int) (int, bool) {
	i = skipJSONWS(data, i)
	if next, ok := skipJSONNull(data, i); ok {
		return next, true
	}
	if i >= len(data) || data[i] != '{' {
		return i, false
	}
	i = skipJSONWS(data, i+1)
	if i < len(data) && data[i] == '}' {
		return i + 1, true
	}
	for {
		end, _, ok := scanJSONString(data, i)
		if !ok {
			return i, false
		}
		i = skipJSONWS(data, end)
		if i >= len(data) || data[i] != ':' {
			return i, false
		}
		i = skipJSONWS(data, i+1)
		// encoding/json decodes a null label into a string as "", so accept it.
		end, ok = skipJSONNull(data, i)
		if !ok {
			end, _, ok = scanJSONString(data, i)
		}
		if !ok {
			return i, false
		}
		i = skipJSONWS(data, end)
		if i >= len(data) {
			return i, false
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == '}' {
			return i + 1, true
		}
		return i, false
	}
}

// parseLogVolumeSeries decodes one volume entry without allocating its unused
// metric map or intermediate raw bucket slices; escaped keys fall back.
func parseLogVolumeSeries(data []byte, dst []logBucketCount) ([]logBucketCount, bool) {
	i := skipJSONWS(data, 0)
	// A null series decodes as an empty one under encoding/json.
	if next, ok := skipJSONNull(data, i); ok && skipJSONWS(data, next) == len(data) {
		return dst[:0], true
	}
	if i >= len(data) || data[i] != '{' {
		return nil, false
	}
	i = skipJSONWS(data, i+1)
	if i < len(data) && data[i] == '}' {
		if skipJSONWS(data, i+1) != len(data) {
			return nil, false
		}
		return dst[:0], true
	}
	out := dst[:0]
	for {
		end, hasEscape, ok := scanJSONString(data, i)
		if !ok {
			return nil, false
		}
		if hasEscape {
			return parseLogVolumeSeriesFallback(data, out)
		}
		key := string(data[i+1 : end-1])
		i = skipJSONWS(data, end)
		if i >= len(data) || data[i] != ':' {
			return nil, false
		}
		i = skipJSONWS(data, i+1)
		switch {
		case strings.EqualFold(key, "values"):
			var next int
			out, next, ok = parseVolumeValues(data, i, out[:0])
			if !ok {
				return nil, false
			}
			i = next
		case strings.EqualFold(key, "metric"):
			next, ok := validateVolumeMetric(data, i)
			if !ok {
				return nil, false
			}
			i = next
		default:
			next, ok := skipJSONRawValue(data, i)
			if !ok {
				return nil, false
			}
			i = next
		}
		i = skipJSONWS(data, i)
		if i >= len(data) {
			return nil, false
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == '}' {
			if skipJSONWS(data, i+1) != len(data) {
				return nil, false
			}
			return out, true
		}
		return nil, false
	}
}

func parseVolumeValues(data []byte, i int, out []logBucketCount) ([]logBucketCount, int, bool) {
	if next, ok := skipJSONNull(data, i); ok {
		return out, next, true
	}
	if i >= len(data) || data[i] != '[' {
		return nil, i, false
	}
	i = skipJSONWS(data, i+1)
	if i < len(data) && data[i] == ']' {
		return out, i + 1, true
	}
	for {
		bucket, next, err := parseLogBucketCountAt(data, i)
		if err != nil {
			return nil, i, false
		}
		out = append(out, bucket)
		i = skipJSONWS(data, next)
		if i >= len(data) {
			return nil, i, false
		}
		if data[i] == ',' {
			i = skipJSONWS(data, i+1)
			continue
		}
		if data[i] == ']' {
			return out, i + 1, true
		}
		return nil, i, false
	}
}

func parseLogVolumeSeriesFallback(data []byte, dst []logBucketCount) ([]logBucketCount, bool) {
	s := logVolumeSeries{Values: dst[:0]}
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, false
	}
	return s.Values, true
}

func skipJSONContainer(dec *json.Decoder) error {
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func skipJSONTokenValue(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := tok.(json.Delim); ok && (d == '{' || d == '[') {
		return skipJSONContainer(dec)
	}
	return nil
}

// rawPresent reports whether an advisory field's raw JSON is worth decoding:
// present in the body and not an explicit null.
func rawPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

// validateQueryResult checks the endpoint's result set. Every rejection here is
// the same failure: an envelope that decodes but carries no result reaches the
// caller as zero logs, indistinguishable from a search that matched nothing.
func validateQueryResult(out map[string]any) error {
	if out == nil {
		return errors.New("log search response has no query_result")
	}

	data, ok := out["data"].(map[string]any)
	if !ok {
		return errors.New("log search response has no query_result.data object")
	}
	if _, ok := data["resultType"].(string); !ok {
		return errors.New("log search response has no query_result.data.resultType")
	}
	// Null is the legitimate empty shape, so the bar is the type, not
	// non-emptiness: an object or string here reaches the caller as zero rows.
	result, present := data["result"]
	if !present {
		return errors.New("log search response has no query_result.data.result")
	}
	if _, ok := result.([]any); !ok && result != nil {
		return fmt.Errorf(
			"log search response has a %T query_result.data.result, want an array", result)
	}
	return nil
}

func decodeAdvisoryFields(dec *json.Decoder) (decodedLogEnvelope, error) {
	var env decodedLogEnvelope
	tok, err := dec.Token()
	if err != nil {
		return env, fmt.Errorf("failed to decode log search response: %w", err)
	}
	if tok == nil {
		return env, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return env, fmt.Errorf("failed to decode log search response: expected object, got %v", tok)
	}

	var scratch json.RawMessage
	var seriesBuckets []logBucketCount
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return env, fmt.Errorf("failed to decode log search response: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return env, fmt.Errorf("failed to decode log search response: expected key, got %v", keyTok)
		}
		if err := decodeEnvelopeField(dec, key, &env, &scratch, &seriesBuckets); err != nil {
			return env, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return env, fmt.Errorf("failed to decode log search response: %w", err)
	}
	return env, nil
}

type decodedLogEnvelope struct {
	queryResult   map[string]any
	searchStats   map[string]any
	hasStats      bool
	totalLines    int
	hasTotal      bool
	logsTruncated bool
	hasTruncated  bool
	volumeTotals  map[int64]float64
	validSeries   int
}

func decodeEnvelopeField(
	dec *json.Decoder,
	key string,
	env *decodedLogEnvelope,
	scratch *json.RawMessage,
	seriesBuckets *[]logBucketCount,
) error {
	switch {
	case strings.EqualFold(key, "query_result"):
		env.queryResult = nil
		if err := dec.Decode(&env.queryResult); err != nil {
			return fmt.Errorf("failed to decode query_result: %w", err)
		}
	case strings.EqualFold(key, "search_stats"):
		*scratch = (*scratch)[:0]
		if err := dec.Decode(scratch); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
		env.searchStats = nil
		env.hasStats = false
		if rawPresent(*scratch) {
			var stats map[string]any
			if err := json.Unmarshal(*scratch, &stats); err == nil {
				env.searchStats = stats
				env.hasStats = true
			}
		}
	case strings.EqualFold(key, "total_matching_lines"):
		*scratch = (*scratch)[:0]
		if err := dec.Decode(scratch); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
		env.hasTotal = false
		if rawPresent(*scratch) {
			trimmed := bytes.TrimSpace(*scratch)
			if numRaw, next, ok := scanJSONNumber(trimmed, 0); ok && next == len(trimmed) {
				if total, err := strconv.ParseFloat(string(numRaw), 64); err == nil {
					env.totalLines = int(total)
					env.hasTotal = true
				}
			}
		}
	case strings.EqualFold(key, "logs_truncated"):
		*scratch = (*scratch)[:0]
		if err := dec.Decode(scratch); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
		env.hasTruncated = false
		trimmed := bytes.TrimSpace(*scratch)
		if string(trimmed) == "true" {
			env.logsTruncated = true
			env.hasTruncated = true
		} else if string(trimmed) == "false" {
			env.logsTruncated = false
			env.hasTruncated = true
		}
	case strings.EqualFold(key, "volume"):
		clear(env.volumeTotals)
		env.validSeries = 0
		return decodeVolumeField(dec, env, scratch, seriesBuckets)
	default:
		if err := skipJSONTokenValue(dec); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
	}
	return nil
}

func decodeVolumeField(
	dec *json.Decoder,
	env *decodedLogEnvelope,
	scratch *json.RawMessage,
	seriesBuckets *[]logBucketCount,
) error {
	tok, err := dec.Token()
	if err != nil {
		return fmt.Errorf("failed to decode log search response: %w", err)
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	if d == '{' {
		if err := skipJSONContainer(dec); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
		return nil
	}
	if d != '[' {
		return fmt.Errorf("failed to decode log search response: unexpected %v", tok)
	}
	for dec.More() {
		*scratch = (*scratch)[:0]
		if err := dec.Decode(scratch); err != nil {
			return fmt.Errorf("failed to decode log search response: %w", err)
		}
		// One malformed series must not sink the whole volume summary or leave
		// it half-built from partial values — drop just that series.
		parsed, ok := parseLogVolumeSeries(*scratch, (*seriesBuckets)[:0])
		if !ok {
			continue
		}
		*seriesBuckets = parsed
		env.validSeries++
		if env.volumeTotals == nil && len(parsed) > 0 {
			env.volumeTotals = make(map[int64]float64, len(parsed))
		}
		for _, v := range parsed {
			env.volumeTotals[v.TS] += v.Count
		}
	}
	if _, err := dec.Token(); err != nil {
		return fmt.Errorf("failed to decode log search response: %w", err)
	}
	return nil
}

// DecodeLogSearchResponse flattens the endpoint's envelope into the shape
// get_logs already returns: query_result lifted to the top level, so data.result
// stays exactly where every existing consumer expects it, with the endpoint's
// extra signals attached as siblings.
//
// query_result is the only field that can fail the whole call. Every other
// field is advisory: a malformed one is simply left out of the result rather
// than discarding the log lines the caller actually asked for.
func DecodeLogSearchResponse(resp *http.Response) (map[string]any, error) {
	lr := &io.LimitedReader{R: resp.Body, N: maxLogSearchResponseBytes + 1}
	env, err := decodeAdvisoryFields(json.NewDecoder(lr))
	if lr.N == 0 {
		return nil, fmt.Errorf("log search response exceeds %d bytes", maxLogSearchResponseBytes)
	}
	if err != nil {
		return nil, err
	}

	if err := validateQueryResult(env.queryResult); err != nil {
		return nil, err
	}

	out := env.queryResult
	if env.hasStats {
		out["search_stats"] = env.searchStats
	}
	if env.hasTotal {
		out["total_matching_lines"] = env.totalLines
	}
	if env.hasTruncated {
		out["logs_truncated"] = env.logsTruncated
	}
	if env.validSeries > 0 {
		out["volume_summary"] = summarizeLogVolume(env.volumeTotals, bucketSecondsFrom(env.searchStats))
	}
	return out, nil
}

// bucketSecondsFrom reads the bucket width the summary needs to close each
// bucket's interval. Zero when absent, which drops the end bound rather than
// inventing one.
func bucketSecondsFrom(stats map[string]any) int64 {
	seconds, ok := stats["bucket_seconds"].(float64)
	if !ok {
		return 0
	}
	return int64(seconds)
}

func denserBucket(a, b logBucketCount) bool {
	if a.Count != b.Count {
		return a.Count > b.Count
	}
	return a.TS < b.TS
}

// summarizeLogVolume folds the per-label-set histogram into a fixed-size
// summary. Keeping only the top densestBucketCount entries avoids allocating
// and sorting a map per bucket across wide histograms.
func summarizeLogVolume(totals map[int64]float64, bucketSeconds int64) map[string]any {
	var top [densestBucketCount]logBucketCount
	topLen := 0
	bucketsWithData := 0
	for ts, count := range totals {
		if count <= 0 {
			continue
		}
		bucketsWithData++
		entry := logBucketCount{TS: ts, Count: count}
		var pos int
		if topLen < densestBucketCount {
			pos = topLen
			top[pos] = entry
			topLen++
		} else if denserBucket(entry, top[densestBucketCount-1]) {
			pos = densestBucketCount - 1
			top[pos] = entry
		} else {
			continue
		}
		for pos > 0 && denserBucket(top[pos], top[pos-1]) {
			top[pos], top[pos-1] = top[pos-1], top[pos]
			pos--
		}
	}

	buckets := make([]map[string]any, topLen)
	for i := range topLen {
		bucket := map[string]any{"start": top[i].TS, "count": top[i].Count}
		if bucketSeconds > 0 {
			bucket["end"] = top[i].TS + bucketSeconds
		}
		buckets[i] = bucket
	}
	return map[string]any{
		"buckets_with_data": bucketsWithData,
		"densest":           buckets,
	}
}
