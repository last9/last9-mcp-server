package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/singleflight"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

// Execution + classification helpers for validate_dashboard.
// Port of agents/supervisor/skills/dashboard_validation/executor.py (day-1: no probes).

const (
	logsExecutionLimit = 100
	headSampleN        = 3
	errorClipLimit     = 500
)

var instantVizTypes = map[string]struct{}{
	"stat":  {},
	"gauge": {},
	"table": {},
}

var syntaxErrorMarkers = []string{
	"parse error",
	"invalid expression",
	"unexpected token",
	"bad_data",
	"invalid parameter",
}

var (
	errorPrefixBytes = []byte("error")
	nullJSONBytes    = []byte("null")
	falseJSONBytes   = []byte("false")
)

type logIndexEntry struct {
	resolved logindex.Resolved
	err      error
}

type logIndexCache struct {
	mu      sync.Mutex
	entries map[string]logIndexEntry
	group   singleflight.Group
}

func newLogIndexCache() *logIndexCache {
	return &logIndexCache{entries: make(map[string]logIndexEntry)}
}

func (c *logIndexCache) resolve(ctx context.Context, exec *validateExecutor, index string) (logindex.Resolved, error) {
	key := strings.TrimSpace(index)
	if key == "" {
		return logindex.Resolved{}, nil
	}
	if entry, ok := c.cached(key); ok {
		return entry.resolved, entry.err
	}

	ran := false
	val, err, _ := c.group.Do(key, func() (any, error) {
		ran = true
		if entry, ok := c.cached(key); ok {
			return entry.resolved, entry.err
		}
		return c.lookup(ctx, exec, key, index)
	})
	if err != nil && !ran {
		// A waiter shares only cached outcomes: when the call it joined ended in an
		// uncached transient error, look up on its own so one blip fails one target.
		if entry, ok := c.cached(key); ok {
			return entry.resolved, entry.err
		}
		return c.lookup(ctx, exec, key, index)
	}
	if err != nil {
		return logindex.Resolved{}, err
	}
	return val.(logindex.Resolved), nil
}

func (c *logIndexCache) cached(key string) (logIndexEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	return entry, ok
}

func (c *logIndexCache) lookup(ctx context.Context, exec *validateExecutor, key, index string) (logindex.Resolved, error) {
	resolved, err := logindex.Resolve(ctx, exec.client, exec.cfg, index)
	// Cache only outcomes a retry cannot change: a rate limit, auth blip or bad
	// body from the index list must fail one target, not every target sharing it.
	if ctx.Err() == nil && (err == nil || logindex.IsStable(err)) {
		c.mu.Lock()
		c.entries[key] = logIndexEntry{resolved: resolved, err: err}
		c.mu.Unlock()
	}
	return resolved, err
}

type parsedWindow struct {
	start    time.Time
	end      time.Time
	startErr error
	endErr   error
	builtins map[string]string
}

func newParsedWindow(parsed *validatedDashboardArgs) *parsedWindow {
	w := &parsedWindow{}
	if !parsed.startTime.IsZero() && !parsed.endTime.IsZero() {
		w.start = parsed.startTime
		w.end = parsed.endTime
	} else {
		w.start, w.startErr = parseValidateISO(parsed.window["start"])
		w.end, w.endErr = parseValidateISO(parsed.window["end"])
	}
	if w.startErr == nil && w.endErr == nil {
		w.builtins = windowRangeBuiltins(w.start, w.end)
	} else {
		w.builtins = windowRangeBuiltins(time.Time{}, time.Time{})
	}
	return w
}

type validateRun struct {
	exec       *validateExecutor
	window     *parsedWindow
	indexCache *logIndexCache
}

type rawRowsPayload struct {
	rows         []json.RawMessage
	truncated    bool
	totalEntries any
}

type executionOutcome struct {
	status     string // executed | invalid_query | execution_error | source_unavailable
	tool       string
	payload    any
	errorText  string
	durationMs int
}

type validateExecutor struct {
	preview bool
	client  *http.Client
	cfg     models.Config
}

func (e *validateExecutor) fetchDashboard(ctx context.Context, dashboardID string) (map[string]any, string) {
	region, err := resolveRegion(e.cfg, "")
	if err != nil {
		return nil, err.Error()
	}
	path := fmt.Sprintf(constants.EndpointDashboardByID, url.PathEscape(dashboardID))
	u := e.cfg.APIBaseURL + path + "?" + url.Values{"region": {region}}.Encode()

	started := time.Now()
	body, _, err := doJSONRequest(ctx, e.client, e.cfg, http.MethodGet, u, nil)
	_ = started
	if err != nil {
		return nil, clipError(err.Error())
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, "get_dashboard returned a non-object payload"
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return nil, "get_dashboard returned a non-object payload"
	}
	dashboard, _ := obj["dashboard"].(map[string]any)
	if dashboard == nil {
		dashboard = obj
	}
	if dashboard == nil {
		return nil, "get_dashboard payload has no dashboard object"
	}
	return dashboard, ""
}

func (r *validateRun) runPromQL(ctx context.Context, expr, vizType string) executionOutcome {
	if r.window.endErr != nil {
		return executionOutcome{status: "execution_error", tool: "prometheus_range_query", errorText: r.window.endErr.Error()}
	}
	endUnix := r.window.end.Unix()

	var tool string
	var httpResp *http.Response
	var callErr error
	started := time.Now()

	if _, ok := instantVizTypes[strings.ToLower(vizType)]; ok {
		tool = "prometheus_instant_query"
		httpResp, callErr = utils.MakePromInstantAPIQuery(ctx, r.exec.client, expr, endUnix, r.exec.cfg)
	} else {
		tool = "prometheus_range_query"
		if r.window.startErr != nil {
			return executionOutcome{status: "execution_error", tool: tool, errorText: r.window.startErr.Error()}
		}
		httpResp, callErr = utils.MakePromRangeAPIQuery(ctx, r.exec.client, expr, r.window.start.Unix(), endUnix, r.exec.cfg, utils.PromResolution{})
	}
	duration := int(time.Since(started).Milliseconds())
	if callErr != nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: clipError(callErr.Error()), durationMs: duration}
	}
	if httpResp == nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: "received nil response", durationMs: duration}
	}
	defer httpResp.Body.Close()
	rawBody, err := readCappedResponseBody(httpResp.Body)
	if err != nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: clipError(err.Error()), durationMs: duration}
	}
	if httpResp.StatusCode != http.StatusOK {
		return outcomeFromHTTPError(tool, rawBody, httpResp.StatusCode, duration)
	}
	return outcomeFromResult(tool, rawBody, "", duration)
}

func (r *validateRun) runLogJSON(ctx context.Context, pipeline any, index string) executionOutcome {
	tool := "get_logs"
	if r.window.startErr != nil {
		return executionOutcome{status: "execution_error", tool: tool, errorText: r.window.startErr.Error()}
	}
	if r.window.endErr != nil {
		return executionOutcome{status: "execution_error", tool: tool, errorText: r.window.endErr.Error()}
	}
	started := time.Now()
	resolvedIndex, indexErr := r.indexCache.resolve(ctx, r.exec, index)
	if indexErr != nil {
		status := "execution_error"
		if utils.IsSystemError(indexErr) {
			status = "source_unavailable"
		}
		return executionOutcome{
			status:     status,
			tool:       tool,
			errorText:  clipError(indexErr.Error()),
			durationMs: int(time.Since(started).Milliseconds()),
		}
	}
	in := apilogs.QueryRangeInput{
		Pipeline: pipeline, StartMs: r.window.start.UnixMilli(), EndMs: r.window.end.UnixMilli(),
		Limit: logsExecutionLimit, Index: resolvedIndex.QueryParam,
	}
	httpResp, callErr := apilogs.QueryRange(ctx, last9api.NewClient(r.exec.client, r.exec.cfg), in)
	duration := int(time.Since(started).Milliseconds())
	if callErr != nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: clipError(callErr.Error()), durationMs: duration}
	}
	if httpResp == nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: "received nil response", durationMs: duration}
	}
	defer httpResp.Body.Close()
	rawBody, err := readCappedResponseBody(httpResp.Body)
	if err != nil {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: clipError(err.Error()), durationMs: duration}
	}
	if httpResp.StatusCode != http.StatusOK {
		return outcomeFromHTTPError(tool, rawBody, httpResp.StatusCode, duration)
	}
	return outcomeFromResult(tool, rawBody, "", duration)
}

// readCappedResponseBody mirrors doJSONRequest's success-body cap so truncated
// JSON is never classified as an empty successful execute.
func readCappedResponseBody(r io.Reader) ([]byte, error) {
	rawBody, err := io.ReadAll(io.LimitReader(r, maxAPISuccessBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rawBody)) > maxAPISuccessBodyBytes {
		return nil, fmt.Errorf("response body exceeds %d bytes", maxAPISuccessBodyBytes)
	}
	return rawBody, nil
}

func outcomeFromHTTPError(tool string, body []byte, statusCode, durationMs int) executionOutcome {
	sanitized := utils.SanitizeUpstreamBody(string(body))
	errText := clipError(fmt.Sprintf("HTTP %d: %s", statusCode, sanitized))
	return classifyErrorOutcome(tool, errText, durationMs)
}

func classifyErrorOutcome(tool, errText string, durationMs int) executionOutcome {
	lowered := strings.ToLower(errText)
	status := "execution_error"
	for _, marker := range syntaxErrorMarkers {
		if strings.Contains(lowered, marker) {
			status = "invalid_query"
			break
		}
	}
	return executionOutcome{status: status, tool: tool, errorText: errText, durationMs: durationMs}
}

func outcomeFromResult(tool string, raw []byte, transportErr string, durationMs int) executionOutcome {
	if transportErr != "" {
		return executionOutcome{status: "source_unavailable", tool: tool, errorText: transportErr, durationMs: durationMs}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return executionOutcome{status: "execution_error", tool: tool, errorText: "upstream returned an empty response body", durationMs: durationMs}
	}
	if bytes.Equal(trimmed, nullJSONBytes) {
		return executionOutcome{status: "execution_error", tool: tool, errorText: "upstream returned a null payload", durationMs: durationMs}
	}
	if isKnownQueryTool(tool) {
		if trimmed[0] == '[' {
			var rows []json.RawMessage
			if err := json.Unmarshal(trimmed, &rows); err != nil {
				return executionOutcome{status: "execution_error", tool: tool, errorText: clipError("upstream returned malformed JSON: " + err.Error()), durationMs: durationMs}
			}
			return executionOutcome{status: "executed", tool: tool, payload: &rawRowsPayload{rows: rows}, durationMs: durationMs}
		}
		if trimmed[0] == '{' {
			return outcomeFromJSONObject(tool, trimmed, durationMs)
		}
	}
	payload, err := parseJSONPayload(trimmed)
	if err != nil {
		return executionOutcome{status: "execution_error", tool: tool, errorText: clipError(err.Error()), durationMs: durationMs}
	}
	if errText := errorTextFromPayload(payload, trimmed); errText != "" {
		return classifyErrorOutcome(tool, errText, durationMs)
	}
	if shapeErr := responseShapeError(tool, payload); shapeErr != "" {
		return executionOutcome{status: "execution_error", tool: tool, errorText: clipError(shapeErr), durationMs: durationMs}
	}
	return executionOutcome{status: "executed", tool: tool, payload: payload, durationMs: durationMs}
}

func isKnownQueryTool(tool string) bool {
	return tool == "prometheus_instant_query" || tool == "prometheus_range_query" || tool == "get_logs"
}

func outcomeFromJSONObject(tool string, trimmed []byte, durationMs int) executionOutcome {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return executionOutcome{status: "execution_error", tool: tool, errorText: clipError("upstream returned malformed JSON: " + err.Error()), durationMs: durationMs}
	}
	if errText := errorTextFromRawObject(obj); errText != "" {
		return classifyErrorOutcome(tool, errText, durationMs)
	}
	rows, shapeErr := extractRawShapeRows(tool, obj)
	if shapeErr != "" {
		return executionOutcome{status: "execution_error", tool: tool, errorText: clipError(shapeErr), durationMs: durationMs}
	}
	truncated, totalEntries := rawTruncation(obj)
	return executionOutcome{
		status:     "executed",
		tool:       tool,
		payload:    &rawRowsPayload{rows: rows, truncated: truncated, totalEntries: totalEntries},
		durationMs: durationMs,
	}
}

func parseJSONPayload(raw []byte) (any, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("upstream returned an empty response body")
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("upstream returned malformed JSON: %w", err)
	}
	if payload == nil {
		return nil, fmt.Errorf("upstream returned a null payload")
	}
	return payload, nil
}

func rawJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}

func rawJSONAny(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil
	}
	return v
}

func rawJSONArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(trimmed, &rows); err != nil {
		return nil, false
	}
	return rows, true
}

func rawJSONObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, false
	}
	return obj, true
}

func extractRawShapeRows(tool string, obj map[string]json.RawMessage) ([]json.RawMessage, string) {
	switch tool {
	case "prometheus_instant_query", "prometheus_range_query":
		if status, _ := rawJSONString(obj["status"]); status != "success" {
			return nil, `unrecognized Prometheus response: missing "status":"success"`
		}
		data, ok := rawJSONObject(obj["data"])
		if !ok {
			return nil, `unrecognized Prometheus response: missing "data" object`
		}
		rows, ok := rawJSONArray(data["result"])
		if !ok {
			return nil, `unrecognized Prometheus response: missing "data.result" array`
		}
		return rows, ""
	case "get_logs":
		if data, ok := rawJSONObject(obj["data"]); ok {
			if rows, ok := rawJSONArray(data["result"]); ok {
				return rows, ""
			}
			resultRaw := bytes.TrimSpace(data["result"])
			isNilResult := len(resultRaw) == 0 || bytes.Equal(resultRaw, nullJSONBytes)
			if resultType, _ := rawJSONString(data["resultType"]); resultType == "streams" && isNilResult {
				return []json.RawMessage{}, ""
			}
		}
		for _, key := range []string{"logs", "entries", "rows", "result"} {
			if rows, ok := rawJSONArray(obj[key]); ok {
				return rows, ""
			}
		}
		return nil, "unrecognized logs response: missing a result array"
	default:
		return nil, ""
	}
}

func errorTextFromRawObject(obj map[string]json.RawMessage) string {
	if isTruthy(rawJSONAny(obj["is_error"])) || isTruthy(rawJSONAny(obj["isError"])) {
		if v := rawJSONAny(obj["error"]); v != nil {
			return fmt.Sprint(v)
		}
		if v := rawJSONAny(obj["message"]); v != nil {
			return fmt.Sprint(v)
		}
		return "tool error"
	}
	if errVal := rawJSONAny(obj["error"]); errVal != nil && errVal != "" {
		return fmt.Sprint(errVal)
	}
	if status, _ := rawJSONString(obj["status"]); status == "error" {
		if v := rawJSONAny(obj["errorType"]); v != nil {
			return fmt.Sprint(v)
		}
		if v := rawJSONAny(obj["message"]); v != nil {
			return fmt.Sprint(v)
		}
		return "backend error"
	}
	if bytes.Equal(bytes.TrimSpace(obj["ok"]), falseJSONBytes) {
		if v := rawJSONAny(obj["detail"]); v != nil {
			return fmt.Sprint(v)
		}
		return "tool error"
	}
	return ""
}

func rawTruncation(obj map[string]json.RawMessage) (bool, any) {
	if !isTruthy(rawJSONAny(obj["truncated"])) {
		return false, nil
	}
	return true, rawJSONAny(obj["total_entries"])
}

// responseShapeError verifies the recognized success contract for the executed
// query. Decodable JSON alone is not a successful result: only an explicitly
// empty recognized envelope may later become valid_no_data.
func responseShapeError(tool string, payload any) string {
	switch tool {
	case "prometheus_instant_query", "prometheus_range_query":
		if _, ok := payload.([]any); ok {
			return ""
		}
		obj, ok := payload.(map[string]any)
		if !ok {
			return "unrecognized Prometheus response: expected a JSON object"
		}
		if status, _ := obj["status"].(string); status != "success" {
			return `unrecognized Prometheus response: missing "status":"success"`
		}
		data, ok := obj["data"].(map[string]any)
		if !ok {
			return `unrecognized Prometheus response: missing "data" object`
		}
		if _, ok := data["result"].([]any); !ok {
			return `unrecognized Prometheus response: missing "data.result" array`
		}
		return ""
	case "get_logs":
		if _, ok := payload.([]any); ok {
			return ""
		}
		obj, ok := payload.(map[string]any)
		if !ok {
			return "unrecognized logs response: expected a JSON object"
		}
		if data, ok := obj["data"].(map[string]any); ok {
			if _, ok := data["result"].([]any); ok {
				return ""
			}
			if resultType, _ := data["resultType"].(string); resultType == "streams" && data["result"] == nil {
				data["result"] = []any{}
				return ""
			}
		}
		for _, key := range []string{"logs", "entries", "rows", "result"} {
			if _, ok := obj[key].([]any); ok {
				return ""
			}
		}
		return "unrecognized logs response: missing a result array"
	default:
		return ""
	}
}

func errorTextFromPayload(payload any, raw []byte) string {
	if obj, ok := payload.(map[string]any); ok {
		if isTruthy(obj["is_error"]) || isTruthy(obj["isError"]) {
			if v := obj["error"]; v != nil {
				return fmt.Sprint(v)
			}
			if v := obj["message"]; v != nil {
				return fmt.Sprint(v)
			}
			return "tool error"
		}
		if err := obj["error"]; err != nil && err != "" {
			return fmt.Sprint(err)
		}
		if status, _ := obj["status"].(string); status == "error" {
			if v := obj["errorType"]; v != nil {
				return fmt.Sprint(v)
			}
			if v := obj["message"]; v != nil {
				return fmt.Sprint(v)
			}
			return "backend error"
		}
		if okVal, isBool := obj["ok"].(bool); isBool && !okVal {
			if v := obj["detail"]; v != nil {
				return fmt.Sprint(v)
			}
			return "tool error"
		}
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) >= len(errorPrefixBytes) && bytes.EqualFold(trimmed[:len(errorPrefixBytes)], errorPrefixBytes) {
		return clipErrorBytes(trimmed)
	}
	return ""
}

func isTruthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t != "" && t != "false" && t != "0"
	case float64:
		return t != 0
	case nil:
		return false
	default:
		return t != nil
	}
}

func extractResultRows(payload any) []any {
	if payload == nil {
		return nil
	}
	if r, ok := payload.(*rawRowsPayload); ok {
		return decodeRawRows(r.rows)
	}
	if list, ok := payload.([]any); ok {
		return list
	}
	obj, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	if data, ok := obj["data"].(map[string]any); ok {
		if result, ok := data["result"].([]any); ok {
			return result
		}
	}
	for _, key := range []string{"result", "logs", "entries", "rows"} {
		if list, ok := obj[key].([]any); ok {
			return list
		}
	}
	return nil
}

func decodeRawRows(raw []json.RawMessage) []any {
	out := make([]any, len(raw))
	for i, item := range raw {
		_ = json.Unmarshal(item, &out[i])
	}
	return out
}

func hasData(payload any) bool {
	if r, ok := payload.(*rawRowsPayload); ok {
		return len(r.rows) > 0
	}
	rows := extractResultRows(payload)
	return len(rows) > 0
}

func evidenceTotal(total int, truncated bool, totalEntries any) int {
	if !truncated {
		return total
	}
	switch t := totalEntries.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case map[string]any:
		max := total
		for _, v := range t {
			if n := asInt(v); n > max {
				max = n
			}
		}
		return max
	default:
		return total
	}
}

func boundedEvidence(payload any) map[string]any {
	if r, ok := payload.(*rawRowsPayload); ok {
		total := evidenceTotal(len(r.rows), r.truncated, r.totalEntries)
		n := headSampleN
		if n > len(r.rows) {
			n = len(r.rows)
		}
		samples := compactSamples(decodeRawRows(r.rows[:n]))
		return map[string]any{
			"sample_count": len(samples),
			"total_count":  total,
			"truncated":    r.truncated || total > len(samples),
			"samples":      samples,
		}
	}
	rows := extractResultRows(payload)
	if rows == nil {
		return map[string]any{
			"sample_count": 0,
			"total_count":  0,
			"truncated":    false,
			"samples":      []any{},
			"note":         "unrecognized payload shape; treated as empty",
		}
	}
	total := len(rows)
	alreadyTruncated := false
	if obj, ok := payload.(map[string]any); ok && isTruthy(obj["truncated"]) {
		alreadyTruncated = true
		total = evidenceTotal(total, true, obj["total_entries"])
	}
	n := headSampleN
	if n > len(rows) {
		n = len(rows)
	}
	samples := compactSamples(rows[:n])
	return map[string]any{
		"sample_count": len(samples),
		"total_count":  total,
		"truncated":    alreadyTruncated || total > len(samples),
		"samples":      samples,
	}
}

func compactSamples(samples []any) []any {
	out := make([]any, 0, len(samples))
	for _, item := range samples {
		obj, ok := item.(map[string]any)
		if !ok {
			out = append(out, map[string]any{"row": clipError(fmt.Sprint(item))})
			continue
		}
		compact := map[string]any{}
		if metric, ok := obj["metric"].(map[string]any); ok {
			compact["labels"] = metric
		}
		if values, ok := obj["values"].([]any); ok {
			compact["points"] = len(values)
			if len(values) > 0 {
				compact["last_value"] = values[len(values)-1]
			} else {
				compact["last_value"] = nil
			}
		}
		if value, ok := obj["value"]; ok {
			compact["value"] = value
		}
		if len(compact) == 0 {
			b, _ := json.Marshal(obj)
			compact = map[string]any{"row": clipError(string(b))}
		}
		out = append(out, compact)
	}
	return out
}

func clipError(text string) string {
	if len(text) <= errorClipLimit {
		return text
	}
	cut := errorClipLimit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…"
}

func clipErrorBytes(text []byte) string {
	if len(text) <= errorClipLimit {
		return string(text)
	}
	cut := errorClipLimit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return string(text[:cut]) + "…"
}
