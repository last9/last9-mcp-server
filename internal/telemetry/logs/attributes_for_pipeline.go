package logs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetLogAttributesForPipelineArgs represents the input arguments for the
// get_log_attributes_for_pipeline tool.
type GetLogAttributesForPipelineArgs struct {
	Pipeline        []map[string]interface{} `json:"pipeline,omitempty" jsonschema:"(Required) Filter stages (pipeline, not logjson_query). Discover HTTP status fields before counting, e.g. [{\"type\":\"filter\",\"query\":{\"$and\":[{\"$eq\":[\"ServiceName\",\"<service>\"]}]}}]"`
	LookbackMinutes int                      `json:"lookback_minutes,omitempty" jsonschema:"Minutes (min 1, default 15)"`
	StartTimeISO    string                   `json:"start_time_iso,omitempty" jsonschema:"RFC3339 start"`
	EndTimeISO      string                   `json:"end_time_iso,omitempty" jsonschema:"RFC3339 end"`
	Region          string                   `json:"region,omitempty" jsonschema:"Region override, default configured region"`
	Index           string                   `json:"index,omitempty" jsonschema:"physical_index:<name>, rehydration_index:<block>, physical:<id>, or rehydration:<id> (UUID=ID). Omit default/unknown."`
}

// logSeriesResponse represents the /logs/api/v2/series/json response. Each entry
// in Data is a label-set; we only need its keys (the field names present).
type logSeriesResponse struct {
	Data   []map[string]json.RawMessage `json:"data"`
	Status string                       `json:"status"`
}

// LogAttribute is an enriched attribute entry returned by
// get_log_attributes_for_pipeline. filter_field is the exact string to use in a
// logjson filter condition. Body-derived entries (source "body") exist only
// inside the log Body as JSON: their filter_field is valid only after the parse
// stage shown in the hint, and sample_coverage reports in how many of the
// sampled rows the key appeared. sample_bodies is set for the severity-token
// entry (exactly one sample line, the one that matched the emitted pattern)
// and for the plaintext fallback entry (Body has no recognized
// JSON/logfmt/severity structure): up to 3 DISTINCT sample lines so the model
// can anchor a $regex to the real shape(s) instead of guessing a parser off a
// single, possibly-outlier line. Each line is transformed by
// sampleBodyForModel: real customer log content — NOT PII-redacted, treat it
// as customer data — with newline/tab/carriage-return ESCAPED as literal
// two-character sequences (never real line breaks), credential VALUES
// redacted (key preserved), full URLs replaced with a marker, and
// byte-truncated with a marker on long lines. sample_notes reports which of
// those transforms fired, deduplicated across the returned lines.
type LogAttribute struct {
	Name           string         `json:"name"`
	FilterField    string         `json:"filter_field"`
	Hint           string         `json:"hint"`
	Source         string         `json:"source,omitempty"`
	SampleCoverage string         `json:"sample_coverage,omitempty"`
	Confidence     string         `json:"confidence,omitempty"`
	SampleFormats  map[string]int `json:"sample_formats,omitempty"`
	SampleBodies   []string       `json:"sample_bodies,omitempty"`
	SampleNotes    []string       `json:"sample_notes,omitempty"`
}

const (
	// bodySampleLimit bounds the raw-log sample used to discover Body-derived keys.
	bodySampleLimit = 5
	// maxBodyDerivedKeys caps how many Body-derived keys are reported, ranked by
	// sample frequency — a wide structured Body must not flood the response.
	maxBodyDerivedKeys = 20
	// maxSampleBodies caps how many distinct sample lines the plaintext
	// fallback entry carries — one line risks the model anchoring a regex to
	// an outlier shape in a mixed-format service.
	maxSampleBodies = 3
)

var (
	sampleBodyURLPattern = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>,}\]]+`)
	sampleBodyEscaper    = strings.NewReplacer("\n", "\\n", "\t", "\\t", "\r", "\\r")
)

// sampleBodyForModel transforms a raw sampled log line into a value safe to
// return to the model as a regex-anchoring example, while preserving byte
// fidelity as much as possible — unlike utils.SanitizeUpstreamBody (written
// for upstream error bodies), it does NOT collapse whitespace runs, and it
// preserves credential KEYS when redacting values. notes reports which
// transforms fired, deduplicated and in the order first triggered; notes is
// always a non-nil (possibly empty) slice.
func sampleBodyForModel(line string) (sample string, notes []string) {
	seen := map[string]struct{}{}
	addNote := func(n string) {
		if _, ok := seen[n]; ok {
			return
		}
		seen[n] = struct{}{}
		notes = append(notes, n)
	}

	s := line

	// Escape newline/tab/carriage-return VISIBLY so multi-line structure
	// stays legible without collapsing the line — a stack trace must not
	// become unreadable single-line mush.
	if strings.ContainsAny(s, "\n\t\r") {
		s = sampleBodyEscaper.Replace(s)
		addNote("multiline-escaped")
	}

	// A whole URL is not a useful regex anchor — replace it wholesale
	// (before credential redaction so an embedded query-string credential
	// doesn't leave a dangling partial match).
	if sampleBodyURLPattern.MatchString(s) {
		s = sampleBodyURLPattern.ReplaceAllString(s, "[redacted-url]")
		addNote("url-redacted")
	}

	// Redact credential VALUES while preserving the key + separator, so the
	// model can still see that a token/secret param existed at all.
	before := s
	s = utils.RedactCredentialText(s, "[redacted]")
	if s != before {
		addNote("credential-redacted")
	}

	// Strip unicode control runes (break JSON/terminal rendering) and format
	// runes (e.g. U+202E RLO, ZWJ) — invisible bytes that could otherwise
	// smuggle meaning into the sample.
	var b strings.Builder
	b.Grow(len(s))
	controlStripped := false
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			controlStripped = true
			continue
		}
		b.WriteRune(r)
	}
	s = b.String()
	if controlStripped {
		addNote("control-stripped")
	}

	if len(s) > utils.UpstreamBodyLimit {
		s = strings.ToValidUTF8(s[:utils.UpstreamBodyLimit], "") + "… (truncated)"
		addNote("truncated")
	}

	if notes == nil {
		notes = []string{}
	}
	return s, notes
}

// collectSampleBodies walks lines in order, transforms each via
// sampleBodyForModel, skips lines that transform to empty, and returns up to
// limit that are DISTINCT (not byte-identical after transform) — a simple
// dedup, not shape clustering — along with the deduplicated, stable-ordered
// union of notes across the returned lines.
func collectSampleBodies(lines []string, limit int) (samples []string, notes []string) {
	seenSamples := map[string]struct{}{}
	seenNotes := map[string]struct{}{}
	for _, line := range lines {
		if len(samples) >= limit {
			break
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		sample, lineNotes := sampleBodyForModel(line)
		if sample == "" {
			continue
		}
		if _, dup := seenSamples[sample]; dup {
			continue
		}
		seenSamples[sample] = struct{}{}
		samples = append(samples, sample)
		for _, n := range lineNotes {
			if _, ok := seenNotes[n]; ok {
				continue
			}
			seenNotes[n] = struct{}{}
			notes = append(notes, n)
		}
	}
	return samples, notes
}

// safeBodyKeyPattern accepts only keys that embed safely into both the JSON
// hint and the attributes['<key>'] accessor. Keys with quotes, spaces, or
// backslashes would emit broken hints the model copies verbatim — skip them.
var safeBodyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@/-]*$`)

// bodyDerivedHint renders the two-stage example (parse Body with a json or
// logfmt parser, then filter on the materialized key) via json.Marshal so key
// content can never break the JSON. The backend rejects such a parse without labels.
func bodyDerivedHint(parser, key string) string {
	stages := []map[string]interface{}{
		{"type": "parse", "parser": parser, "field": "Body", "labels": map[string]string{key: key}},
		{"type": "filter", "query": map[string]interface{}{"$eq": []string{fmt.Sprintf("attributes['%s']", key), "<value>"}}},
	}
	b, err := json.Marshal(stages)
	if err != nil {
		return ""
	}
	return string(b)
}

// regexpBodyDerivedHint renders the two-stage example for a Body field
// extracted via a regexp capture group (plaintext logs with no structured
// encoding, e.g. an inline severity token).
func regexpBodyDerivedHint(pattern, key, exampleValue string) string {
	stages := []map[string]interface{}{
		{"type": "parse", "parser": "regexp", "field": "Body", "pattern": pattern},
		{"type": "filter", "query": map[string]interface{}{"$eq": []string{fmt.Sprintf("attributes['%s']", key), exampleValue}}},
	}
	b, err := json.Marshal(stages)
	if err != nil {
		return ""
	}
	return string(b)
}

// plaintextBodyPatternPlaceholder is the placeholder pattern in
// plaintextBodyHint's example — the model must replace it with a pattern
// anchored to the real sample_body shape, never use it verbatim.
const plaintextBodyPatternPlaceholder = "<your-pattern>"

// plaintextBodyHint renders a ONE-stage example that filters Body directly
// with $regex — no parse stage — for a Body that has no recognized
// structure (neither JSON, logfmt, nor a severity token). Anchoring the
// regex against the real sample_body shape (rather than guessing a parser)
// is the point: an unanchored numeric capture like `[0-9]{3}` can match a
// leading timestamp instead of the intended field.
func plaintextBodyHint() string {
	stages := []map[string]interface{}{
		{"type": "filter", "query": map[string]interface{}{"$regex": []string{"Body", plaintextBodyPatternPlaceholder}}},
	}
	b, err := json.Marshal(stages)
	if err != nil {
		return ""
	}
	return string(b)
}

// logfmtKVPattern extracts key=value pairs from a logfmt-style line, e.g.
// `level=info msg="hi there" status=200`. Classification also requires the
// matched pairs to dominate the line (see isLogfmtLine) so incidental
// `a=1 … b=2` in prose is not treated as logfmt.
var logfmtKVPattern = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_.]*)=("(?:[^"\\]|\\.)*"|\S+)`)

// minLogfmtKVPairs is the minimum distinct key=value pairs required before a
// line is even considered for logfmt classification.
const minLogfmtKVPairs = 2

// minLogfmtDominance is the minimum fraction of non-whitespace characters that
// must be covered by key=value matches for a line to count as logfmt.
const minLogfmtDominance = 0.5

// parseLogfmtKV returns the distinct keys present as key=value pairs in line.
func parseLogfmtKV(line string) []string {
	matches := logfmtKVPattern.FindAllStringSubmatch(line, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	keys := make([]string, 0, len(matches))
	for _, m := range matches {
		key := m[1]
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	return keys
}

// isLogfmtLine reports whether line looks like real logfmt rather than prose
// that happens to contain a couple of key=value fragments. Requires at least
// minLogfmtKVPairs distinct keys whose matches cover >= minLogfmtDominance of
// the line's non-whitespace content.
func isLogfmtLine(line string) bool {
	keys := parseLogfmtKV(line)
	if len(keys) < minLogfmtKVPairs {
		return false
	}
	spans := logfmtKVPattern.FindAllStringIndex(line, -1)
	matchedLen := 0
	for _, span := range spans {
		matchedLen += span[1] - span[0]
	}
	nonSpace := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ', '\t', '\n', '\r':
		default:
			nonSpace++
		}
	}
	if nonSpace == 0 {
		return false
	}
	return float64(matchedLen)/float64(nonSpace) >= minLogfmtDominance
}

// Well-known plaintext severity/level patterns, tried in priority order.
// Both are case-insensitive. levelTimestampPattern anchors on a preceding
// HH:MM:SS(.mmm) timestamp (common in Java/Log4j-style lines).
// levelBracketOrStartPattern is the conservative fallback: severity only at
// line-start (optional leading whitespace) or inside []. A bare
// word-boundary match anywhere in the line is intentionally NOT used — it
// fabricates level from URL path segments (`/v1/INFO`) and prose
// (`no ERROR occurred`).
const (
	levelTimestampPattern      = `(?i)\d{2}:\d{2}:\d{2}[.,]\d+\s+(?P<level>TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL)\b`
	levelBracketOrStartPattern = `(?i)(?:^\s*|\[)(?P<level>TRACE|DEBUG|INFO|WARN|WARNING|ERROR|FATAL)(?:\]|\b)`
)

var (
	levelTimestampRegexp      = regexp.MustCompile(levelTimestampPattern)
	levelBracketOrStartRegexp = regexp.MustCompile(levelBracketOrStartPattern)
)

// severityFamilyNames are indexed / body-derived names that all represent the
// same semantic "how severe is this log" signal. Body-derived level/severity
// is suppressed when any of these is already indexed (see merge below).
var severityFamilyNames = map[string]struct{}{
	"severity":     {},
	"severitytext": {},
	"level":        {},
}

func isSeverityFamilyName(name string) bool {
	_, ok := severityFamilyNames[strings.ToLower(name)]
	return ok
}

func hasIndexedSeverityFamily(indexedNames []string) bool {
	for _, name := range indexedNames {
		if isSeverityFamilyName(name) {
			return true
		}
	}
	return false
}

// sampleBodyDerivedAttributes derives attributes from JSON-object Bodies in up to
// bodySampleLimit raw rows. It returns the row count (empty Bodies included) and
// error so callers can tell an empty window from an unknown one.
func sampleBodyDerivedAttributes(ctx context.Context, client *http.Client, cfg models.Config, pipeline []map[string]interface{}, startSec, endSec int64, index string) ([]LogAttribute, int, error) {
	ctx, cancel := context.WithTimeout(ctx, constants.PerChunkHTTPTimeout)
	defer cancel()

	result, err := executeLogJSONQuery(ctx, client, cfg, pipeline, startSec*1000, endSec*1000, bodySampleLimit, index)
	if err != nil {
		return nil, 0, err
	}
	lines, rows, err := extractSampleBodyLines(result)
	if err != nil || len(lines) == 0 {
		return nil, rows, err
	}

	freq := map[string]int{}       // JSON body-derived key frequency
	logfmtFreq := map[string]int{} // logfmt body-derived key frequency
	formats := map[string]int{}
	var levelTSCount, levelBracketCount int
	var firstLevelTSLine, firstLevelBracketLine string

	// Cascade is result-level, not per-line: the first format that produces
	// any keys for the sample wins (JSON → logfmt → plaintext level). One
	// stray JSON/logfmt line in an otherwise-plaintext sample therefore
	// suppresses downstream detection for the whole sample. Acceptable for
	// a 5-line best-effort probe; callers that need mixed-format discovery
	// should scope the pipeline tighter.
	for _, line := range lines {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &obj); err == nil {
			for key := range obj {
				if !safeBodyKeyPattern.MatchString(key) {
					continue
				}
				freq[key]++
			}
			formats["json"]++
			continue
		}

		// Not JSON: try logfmt (key=value pairs that dominate the line).
		if isLogfmtLine(line) {
			for _, key := range parseLogfmtKV(line) {
				if !safeBodyKeyPattern.MatchString(key) {
					continue
				}
				logfmtFreq[key]++
			}
			formats["logfmt"]++
			continue
		}
		formats["text"]++

		// Not logfmt either: fall back to a well-known plaintext-inline
		// severity token, preferring a timestamp-anchored match.
		if levelTimestampRegexp.MatchString(line) {
			levelTSCount++
			if firstLevelTSLine == "" {
				firstLevelTSLine = line
			}
		} else if levelBracketOrStartRegexp.MatchString(line) {
			levelBracketCount++
			if firstLevelBracketLine == "" {
				firstLevelBracketLine = line
			}
		}
	}

	if len(freq) > 0 {
		return rankedBodyAttributes(freq, "json", formats), rows, nil
	}
	// logfmt fallback: no line was JSON, but at least one line matched
	// logfmt key=value pairs.
	if len(logfmtFreq) > 0 {
		return rankedBodyAttributes(logfmtFreq, "logfmt", formats), rows, nil
	}

	// plaintext-inline fallback: neither JSON nor logfmt, but a severity
	// token was found in at least one sampled line. Conservative — only
	// surface "level" when the pattern actually matched a sampled line.
	if levelTSCount > 0 || levelBracketCount > 0 {
		pattern, count, matchedLine := levelBracketOrStartPattern, levelBracketCount, firstLevelBracketLine
		if levelTSCount > 0 {
			pattern, count, matchedLine = levelTimestampPattern, levelTSCount, firstLevelTSLine
		}
		// Exactly one sample for the severity-token entry: the line that
		// actually matched the emitted pattern, not just any sampled line.
		sampleBody, sampleNotes := sampleBodyForModel(matchedLine)
		if sampleBody == "" {
			if fallback, fallbackNotes := collectSampleBodies(lines, 1); len(fallback) > 0 {
				sampleBody, sampleNotes = fallback[0], fallbackNotes
			}
		}
		attr := bodyAttribute("level", count, formats)
		attr.Hint = regexpBodyDerivedHint(pattern, "level", "<value>")
		if sampleBody != "" {
			attr.SampleBodies = []string{sampleBody}
			attr.SampleNotes = sampleNotes
		}
		return []LogAttribute{attr}, rows, nil
	}

	// Plaintext fallback: no recognized structure at all — the Body is
	// neither JSON nor logfmt and carries no severity token, so a
	// parser-based hint (bodyDerivedHint) would
	// tell the model to guess a parser that matches nothing, producing the
	// silent-zero failure this discovery exists to prevent. Instead, surface
	// the real sample line (URLs/obvious credentials stripped, not PII-
	// redacted — treat as customer data) and a single-stage $regex-on-Body
	// hint the model must anchor to that shape. An unanchored numeric capture
	// (e.g. `[0-9]{3}`) would happily match a leading timestamp and return a
	// confidently WRONG nonzero count, so no illustrative pattern is filled
	// in beyond a generic placeholder.
	if samples, notes := collectSampleBodies(lines, maxSampleBodies); len(samples) > 0 {
		return []LogAttribute{{
			Name:         "body",
			FilterField:  "Body",
			Source:       "body",
			SampleBodies: samples,
			SampleNotes:  notes,
			Hint:         plaintextBodyHint(),
		}}, rows, nil
	}

	return nil, rows, nil
}

func rankedBodyAttributes(freq map[string]int, parser string, formats map[string]int) []LogAttribute {
	keys := make([]string, 0, len(freq))
	for key := range freq {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if freq[keys[i]] != freq[keys[j]] {
			return freq[keys[i]] > freq[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > maxBodyDerivedKeys {
		keys = keys[:maxBodyDerivedKeys]
	}

	out := make([]LogAttribute, 0, len(keys))
	for _, key := range keys {
		attr := bodyAttribute(key, freq[key], formats)
		attr.Hint = bodyDerivedHint(parser, key)
		out = append(out, attr)
	}
	return out
}

// bodyAttribute builds a body-derived entry (without Hint) seen in count of the
// sampled rows. Under half coverage its parser was inferred from a minority of
// rows, so the entry is marked low confidence with every sampled row's format.
func bodyAttribute(key string, count int, formats map[string]int) LogAttribute {
	total := 0
	for _, n := range formats {
		total += n
	}
	attr := LogAttribute{
		Name:           key,
		FilterField:    fmt.Sprintf("attributes['%s']", key),
		Source:         "body",
		SampleCoverage: fmt.Sprintf("%d/%d", count, total),
	}
	if 2*count < total {
		attr.Confidence = "low"
		attr.SampleFormats = formats
	}
	return attr
}

// extractSampleBodyLines returns the Body of each sampled row in a query_range
// streams response (data.result[].values[][1]) and counts all rows, empty Bodies
// included. Any malformed entry is an error: a zero count must prove no rows.
func extractSampleBodyLines(result map[string]interface{}) (lines []string, rows int, err error) {
	resultType, items, err := extractResultItems(result)
	if err != nil {
		return nil, 0, err
	}
	if resultType != "streams" {
		return nil, 0, fmt.Errorf("log sample response has resultType %q, want streams", resultType)
	}
	for _, item := range items {
		entry, ok := item.(map[string]interface{})
		if !ok {
			return nil, 0, fmt.Errorf("log sample response has a non-object stream")
		}
		values, ok := entry["values"].([]interface{})
		if !ok {
			return nil, 0, fmt.Errorf("log sample response has a stream without a values array")
		}
		for _, pair := range values {
			tuple, ok := pair.([]interface{})
			if !ok || len(tuple) < 2 {
				return nil, 0, fmt.Errorf("log sample response has a value that is not a [timestamp, line] pair")
			}
			line, ok := tuple[1].(string)
			if !ok {
				return nil, 0, fmt.Errorf("log sample response has a non-string log line")
			}
			rows++
			if line != "" {
				lines = append(lines, line)
			}
		}
	}
	return lines, rows, nil
}

// logFieldFilterField maps a raw log field name to the exact filter_field string
// used in a logjson condition:
//   - service    -> ServiceName
//   - severity   -> SeverityText
//   - body       -> Body
//   - trace_id   -> TraceId
//   - resource_x -> resources['x']
//   - default    -> attributes['<name>']
//
// The series endpoint returns log attributes bare (only resource attributes are
// prefixed, with resource_), so a field name keeps its full name: e.g. a real
// attribute named log_level maps to attributes['log_level'], not attributes['level'].
// span_id stays attributes['span_id']: the logs API rejects a SpanId filter.
func logFieldFilterField(name string) string {
	switch name {
	case "service":
		return "ServiceName"
	case "severity":
		return "SeverityText"
	case "body":
		return "Body"
	case "trace_id":
		return "TraceId"
	}
	if rest, ok := strings.CutPrefix(name, "resource_"); ok {
		return fmt.Sprintf("resources['%s']", rest)
	}
	return fmt.Sprintf("attributes['%s']", name)
}

// fetchLogSeriesFieldNames POSTs the given pipeline to /logs/api/v2/series/json
// and returns the union of field names present across all returned label-sets.
// Bounded by PerChunkHTTPTimeout so a slow series call cannot stall
// get_service_logs / attribute discovery before the real query starts.
func fetchLogSeriesFieldNames(ctx context.Context, client *http.Client, cfg models.Config, pipeline []map[string]interface{}, queryParams url.Values) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, constants.PerChunkHTTPTimeout)
	defer cancel()

	apiURL := fmt.Sprintf("%s%s?%s", cfg.APIBaseURL, constants.EndpointLogsSeries, queryParams.Encode())

	requestBody := map[string]interface{}{
		"pipeline": pipeline,
	}
	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request body: %v", err)
	}

	httpReq, err := http.NewRequestWithContext(ctx, "POST", apiURL, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %v", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))
	httpReq.Header.Set(constants.HeaderUserAgent, constants.UserAgentLast9MCP)

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "log series API")
	}

	var result logSeriesResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to decode response for series api: %+v", err)
	}

	if result.Status != "success" {
		return nil, fmt.Errorf("API returned non-success status: %s", result.Status)
	}

	// Union the keys across every label-set so a field present in any matching
	// log is reported.
	seen := map[string]struct{}{}
	for _, entry := range result.Data {
		for fieldName := range entry {
			if fieldName == "" {
				continue
			}
			seen[fieldName] = struct{}{}
		}
	}

	names := make([]string, 0, len(seen))
	for fieldName := range seen {
		names = append(names, fieldName)
	}
	sort.Strings(names)
	return names, nil
}

// discoverLogAttributes returns indexed plus body-derived attributes for a
// pipeline, using the same merge rules as get_log_attributes_for_pipeline.
// admission gates the body sample, the one log scan discovery runs; nil runs it unchecked.
func discoverLogAttributes(ctx context.Context, client *http.Client, cfg models.Config, pipeline []map[string]interface{}, startSec, endSec int64, index string, queryParams url.Values, admission *scanAdmission) ([]LogAttribute, bool, error) {
	sampleCtx, cancelSampling := context.WithCancel(ctx)
	defer cancelSampling()
	type bodySample struct {
		attributes []LogAttribute
		rows       int
		err        error
	}
	bodyCh := make(chan bodySample, 1)
	go func() {
		if !admission.admitSample(sampleCtx, pipeline, startSec*1000, endSec*1000, index) {
			bodyCh <- bodySample{}
			return
		}
		attributes, rows, err := sampleBodyDerivedAttributes(sampleCtx, client, cfg, pipeline, startSec, endSec, index)
		bodyCh <- bodySample{attributes: attributes, rows: rows, err: err}
	}()

	names, err := fetchLogSeriesFieldNames(ctx, client, cfg, pipeline, queryParams)
	if err != nil {
		cancelSampling()
		<-bodyCh
		return nil, false, err
	}
	body := <-bodyCh
	// The series API reports default fields even when nothing matched, so only
	// the sample can confirm an empty window; a failed sample leaves it unknown.
	if onlyDefaultLogFields(names) {
		if body.err != nil {
			return nil, false, fmt.Errorf("log attribute discovery unavailable: the series API returned only default fields and row sampling failed, so it is unknown whether any rows matched: %w", body.err)
		}
		if body.rows == 0 {
			return nil, false, nil
		}
	}

	out := make([]LogAttribute, 0, len(names))
	indexedFilterFields := make(map[string]struct{}, len(names))
	indexedHasSeverity := hasIndexedSeverityFamily(names)
	for _, name := range names {
		filterField := logFieldFilterField(name)
		indexedFilterFields[filterField] = struct{}{}
		out = append(out, LogAttribute{
			Name:        name,
			FilterField: filterField,
			Hint:        utils.EQExample(filterField, "<value>"),
		})
	}

	// Body samples enrich the indexed Body entry because their filter hint is
	// more useful; other identical filter fields keep the indexed entry.
	for _, attr := range body.attributes {
		if _, dup := indexedFilterFields[attr.FilterField]; dup {
			if attr.FilterField == "Body" && len(attr.SampleBodies) > 0 {
				for i := range out {
					if out[i].FilterField == attr.FilterField {
						out[i].Source = attr.Source
						out[i].SampleBodies = attr.SampleBodies
						out[i].SampleNotes = attr.SampleNotes
						out[i].Hint = attr.Hint
						break
					}
				}
			}
			continue
		}
		if indexedHasSeverity && isSeverityFamilyName(attr.Name) {
			continue
		}
		out = append(out, attr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, true, nil
}

func onlyDefaultLogFields(names []string) bool {
	for _, name := range names {
		switch name {
		case "service", "severity", "body":
		default:
			return false
		}
	}
	return true
}

// NewGetLogAttributesForPipelineHandler creates a handler that returns the log
// attributes present for a given pipeline, each enriched with its filter_field.
func NewGetLogAttributesForPipelineHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetLogAttributesForPipelineArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetLogAttributesForPipelineArgs) (*mcp.CallToolResult, any, error) {
		if len(args.Pipeline) == 0 {
			return nil, nil, fmt.Errorf("pipeline parameter is required. Provide at least one filter stage to scope discovery, e.g. [{\"type\":\"filter\",\"query\":{\"$and\":[{\"$eq\":[\"ServiceName\",\"<service>\"]}]}}]")
		}

		validatedPipeline, err := prepareLogJSONQuery(args.Pipeline, "pipeline")
		if err != nil {
			return nil, nil, err
		}

		if err := logindex.Validate(args.Index); err != nil {
			return nil, nil, fmt.Errorf("invalid index: %w", err)
		}

		startTime, endTime, err := logAttributeWindow(args.LookbackMinutes, args.StartTimeISO, args.EndTimeISO)
		if err != nil {
			return nil, nil, err
		}

		region := cfg.Region
		if r := strings.TrimSpace(args.Region); r != "" {
			region = r
		}

		samplingCfg := cfg
		samplingCfg.Region = region
		resolvedIndex, err := logindex.Resolve(ctx, client, samplingCfg, args.Index)
		if err != nil {
			return nil, nil, err
		}

		queryParams := url.Values{}
		queryParams.Set("region", region)
		queryParams.Set("start", fmt.Sprintf("%d", startTime))
		queryParams.Set("end", fmt.Sprintf("%d", endTime))
		if resolvedIndex.QueryParam != "" {
			queryParams.Set("index", resolvedIndex.QueryParam)
		}

		discovery, err := scanLogAttributes(ctx, logAttributeScanInput{
			logScanRequest: logScanRequest{
				Client: client, Config: samplingCfg, BaseQuery: queryParams, RequestedStart: startTime, RequestedEnd: endTime,
			},
			Pipeline: validatedPipeline,
			Index:    resolvedIndex.QueryParam,
		})
		if err != nil {
			return nil, nil, diagnoseRequestedIndexError(ctx, requestedIndexContext{
				client: client, cfg: samplingCfg, index: args.Index,
			}, err)
		}

		payload, err := json.MarshalIndent(discovery, "", "  ")
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal attributes: %w", err)
		}

		dashboardURL := deeplink.NewBuilderForConfig(samplingCfg).BuildLogsLink(
			startTime*1000, endTime*1000, validatedPipeline, resolvedIndex.DashboardParam,
		)
		var meta mcp.Meta
		if strings.TrimSpace(args.Index) == "" || resolvedIndex.DashboardParam != "" {
			meta = deeplink.ToMeta(dashboardURL)
		}
		return &mcp.CallToolResult{
			Meta: meta,
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: string(payload),
				},
			},
		}, nil, nil
	}
}
