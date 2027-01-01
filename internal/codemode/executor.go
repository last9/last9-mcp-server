package codemode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"last9-mcp/internal/utils"

	"github.com/dop251/goja"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

// sensitiveEvidenceKey matches keys ending in a credential name after
// isSensitiveEvidenceKey folds case and delimiters, so api_key, apiKey,
// x-api-key, Set-Cookie and clientSecret all redact.
var (
	sensitiveEvidenceKey = regexp.MustCompile(`(` + utils.CredentialKeyAlternation + `|cookie)$`)
)

func isSensitiveEvidenceKey(key string) bool {
	folded := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return '_'
	}, key)
	return sensitiveEvidenceKey.MatchString(folded)
}

func redactMap(value map[string]any) map[string]any {
	redacted, ok := redactValue(value).(map[string]any)
	if !ok {
		return map[string]any{"_truncated": true}
	}
	return redacted
}

func redactValue(value any) any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "[unavailable]"
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return "[unavailable]"
	}
	return redactJSONValue(normalized)
}

func redactJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if isSensitiveEvidenceKey(key) {
				out[key] = "[REDACTED]"
			} else {
				out[key] = redactJSONValue(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i := range typed {
			out[i] = redactJSONValue(typed[i])
		}
		return out
	case string:
		return redactSensitiveEvidenceText(typed)
	default:
		return value
	}
}

func redactSensitiveEvidenceText(value string) string {
	return utils.RedactCredentialText(value, "[REDACTED]")
}

func redactAndBoundMap(value map[string]any, maxBytes int) map[string]any {
	encoded, err := json.Marshal(value)
	if err != nil {
		return map[string]any{"_truncated": true}
	}
	if len(encoded) > maxBytes && redactedJSONExceeds(encoded, maxBytes) {
		return map[string]any{"_truncated": true}
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return map[string]any{"_truncated": true}
	}
	redacted, ok := redactJSONValue(normalized).(map[string]any)
	if !ok {
		return map[string]any{"_truncated": true}
	}
	b, err := json.Marshal(redacted)
	if err == nil && len(b) <= maxBytes {
		return redacted
	}
	return map[string]any{"_truncated": true}
}

func redactAndBoundEvidence(value any, maxBytes int) (any, bool) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return boundEvidence("[unavailable]", maxBytes)
	}
	if len(encoded) > maxBytes && redactedJSONExceeds(encoded, maxBytes) {
		return fmt.Sprintf("[evidence truncated at %d bytes]", maxBytes), true
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return boundEvidence("[unavailable]", maxBytes)
	}
	return boundEvidence(redactJSONValue(normalized), maxBytes)
}

const redactedJSONLiteralLen = len(`"[REDACTED]"`)

// redactedJSONExceeds counts bytes that survive redaction and stops once past
// maxBytes, avoiding unmarshaling and regex-walking huge truncated payloads.
func redactedJSONExceeds(encoded []byte, maxBytes int) bool {
	s := jsonSizeScanner{data: encoded, limit: maxBytes, ok: true}
	exceeds := s.countValue()
	if !s.ok {
		return false
	}
	return exceeds || s.kept > s.limit
}

type jsonSizeScanner struct {
	data  []byte
	pos   int
	kept  int
	limit int
	ok    bool
}

func (s *jsonSizeScanner) skipSpace() {
	for s.pos < len(s.data) {
		switch s.data[s.pos] {
		case ' ', '\n', '\r', '\t':
			s.pos++
		default:
			return
		}
	}
}

func (s *jsonSizeScanner) readStringEnd() (int, bool) {
	if s.pos >= len(s.data) || s.data[s.pos] != '"' {
		return 0, false
	}
	for i := s.pos + 1; i < len(s.data); i++ {
		if s.data[i] == '\\' {
			i++
			continue
		}
		if s.data[i] == '"' {
			return i + 1, true
		}
	}
	return 0, false
}

func (s *jsonSizeScanner) skipValue() bool {
	s.skipSpace()
	if s.pos >= len(s.data) {
		return false
	}
	switch s.data[s.pos] {
	case '{', '[':
		depth := 1
		s.pos++
		for s.pos < len(s.data) && depth > 0 {
			switch s.data[s.pos] {
			case '"':
				end, ok := s.readStringEnd()
				if !ok {
					return false
				}
				s.pos = end
			case '{', '[':
				depth++
				s.pos++
			case '}', ']':
				depth--
				s.pos++
			default:
				s.pos++
			}
		}
		return depth == 0
	case '"':
		end, ok := s.readStringEnd()
		if !ok {
			return false
		}
		s.pos = end
		return true
	default:
		start := s.pos
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case ',', '}', ']', ' ', '\n', '\r', '\t':
				return s.pos > start
			default:
				s.pos++
			}
		}
		return s.pos > start
	}
}

func (s *jsonSizeScanner) countValue() bool {
	s.skipSpace()
	if s.pos >= len(s.data) {
		s.ok = false
		return false
	}
	switch s.data[s.pos] {
	case '{':
		return s.countObject()
	case '[':
		return s.countArray()
	case '"':
		return s.countString()
	default:
		start := s.pos
		for s.pos < len(s.data) {
			switch s.data[s.pos] {
			case ',', '}', ']', ' ', '\n', '\r', '\t':
				goto done
			default:
				s.pos++
			}
		}
	done:
		if s.pos == start {
			s.ok = false
			return false
		}
		s.kept += s.pos - start
		return s.kept > s.limit
	}
}

func (s *jsonSizeScanner) countObject() bool {
	s.pos++
	s.kept++
	if s.kept > s.limit {
		return true
	}
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == '}' {
		s.pos++
		s.kept++
		return s.kept > s.limit
	}
	first := true
	for {
		if !first {
			s.skipSpace()
			if s.pos >= len(s.data) || s.data[s.pos] != ',' {
				s.ok = false
				return false
			}
			s.pos++
			s.kept++
			if s.kept > s.limit {
				return true
			}
		}
		first = false
		s.skipSpace()
		kStart := s.pos
		kEnd, ok := s.readStringEnd()
		if !ok {
			s.ok = false
			return false
		}
		s.pos = kEnd
		rawKey := s.data[kStart:kEnd]
		var key string
		keyLen := len(rawKey)
		if bytes.IndexByte(rawKey, '\\') >= 0 {
			if err := json.Unmarshal(rawKey, &key); err != nil {
				s.ok = false
				return false
			}
			encodedKey, err := json.Marshal(key)
			if err != nil {
				s.ok = false
				return false
			}
			keyLen = len(encodedKey)
		} else {
			key = string(rawKey[1 : len(rawKey)-1])
		}
		s.kept += keyLen + 1
		s.skipSpace()
		if s.pos >= len(s.data) || s.data[s.pos] != ':' {
			s.ok = false
			return false
		}
		s.pos++
		if isSensitiveEvidenceKey(key) {
			s.kept += redactedJSONLiteralLen
			if s.kept > s.limit {
				return true
			}
			if !s.skipValue() {
				s.ok = false
				return false
			}
		} else {
			if s.kept > s.limit || s.countValue() || !s.ok {
				return s.ok
			}
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			s.ok = false
			return false
		}
		if s.data[s.pos] == '}' {
			s.pos++
			s.kept++
			return s.kept > s.limit
		}
	}
}

func (s *jsonSizeScanner) countArray() bool {
	s.pos++
	s.kept++
	if s.kept > s.limit {
		return true
	}
	s.skipSpace()
	if s.pos < len(s.data) && s.data[s.pos] == ']' {
		s.pos++
		s.kept++
		return s.kept > s.limit
	}
	first := true
	for {
		if !first {
			s.skipSpace()
			if s.pos >= len(s.data) || s.data[s.pos] != ',' {
				s.ok = false
				return false
			}
			s.pos++
			s.kept++
			if s.kept > s.limit {
				return true
			}
		}
		first = false
		if s.countValue() || !s.ok {
			return s.ok
		}
		s.skipSpace()
		if s.pos >= len(s.data) {
			s.ok = false
			return false
		}
		if s.data[s.pos] == ']' {
			s.pos++
			s.kept++
			return s.kept > s.limit
		}
	}
}

func (s *jsonSizeScanner) countString() bool {
	start := s.pos
	end, ok := s.readStringEnd()
	if !ok {
		s.ok = false
		return false
	}
	s.pos = end
	raw := s.data[start:end]
	if !mayContainCredentialText(raw[1 : len(raw)-1]) {
		s.kept += len(raw)
		return s.kept > s.limit
	}
	var decoded string
	if err := json.Unmarshal(raw, &decoded); err != nil {
		s.ok = false
		return false
	}
	encoded, err := json.Marshal(redactSensitiveEvidenceText(decoded))
	if err != nil {
		s.ok = false
		return false
	}
	s.kept += len(encoded)
	return s.kept > s.limit
}

// mayContainCredentialText stays paired with utils.CredentialKeyAlternation,
// cookie, bearer, and basic; non-ASCII and \u/\/ escapes fall back conservatively.
func mayContainCredentialText(raw []byte) bool {
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b >= 0x80 {
			return true
		}
		if b == '\\' {
			if i+1 < len(raw) && (raw[i+1] == 'u' || raw[i+1] == '/') {
				return true
			}
			i++
			continue
		}
		switch b | 0x20 {
		case 't':
			if hasPrefixFoldASCII(raw[i:], "token") {
				return true
			}
		case 's':
			if hasPrefixFoldASCII(raw[i:], "secret") {
				return true
			}
		case 'p':
			if hasPrefixFoldASCII(raw[i:], "password") {
				return true
			}
		case 'a':
			if hasAPIKeyPrefixASCII(raw[i:]) || hasPrefixFoldASCII(raw[i:], "authorization") {
				return true
			}
		case 'c':
			if hasPrefixFoldASCII(raw[i:], "cookie") {
				return true
			}
		case 'b':
			if hasPrefixFoldASCII(raw[i:], "bearer") || hasPrefixFoldASCII(raw[i:], "basic") {
				return true
			}
		}
	}
	return false
}

func hasPrefixFoldASCII(s []byte, lower string) bool {
	if len(s) < len(lower) {
		return false
	}
	for i := range len(lower) {
		if s[i]|0x20 != lower[i] {
			return false
		}
	}
	return true
}

func hasAPIKeyPrefixASCII(s []byte) bool {
	if !hasPrefixFoldASCII(s, "api") {
		return false
	}
	j := 3
	if j < len(s) && (s[j] == '_' || s[j] == '.' || s[j] == '-') {
		j++
	}
	return hasPrefixFoldASCII(s[j:], "key")
}

func boundEvidence(value any, maxBytes int) (any, bool) {
	b, err := json.Marshal(value)
	if err != nil {
		return "[unavailable]", true
	}
	if len(b) <= maxBytes {
		return value, false
	}
	marker := fmt.Sprintf("[evidence truncated at %d bytes]", maxBytes)
	return marker, true
}

func boundArguments(value map[string]any) map[string]any {
	b, err := json.Marshal(value)
	if err == nil && len(b) <= DefaultMaxArgumentsBytes {
		return value
	}
	return map[string]any{"_truncated": true}
}

// Default execution bounds for one execute_code invocation.
const (
	DefaultTimeout           = 45 * time.Second
	DefaultMaxCalls          = 20
	DefaultMaxConcurrency    = 5
	DefaultMaxRawBytes       = 10 << 20 // 10 MiB cumulative tool output
	DefaultMaxOutputBytes    = 32 << 10 // 32 KiB returned to the model
	DefaultMaxMemoryBytes    = 64 << 20 // 64 MiB worker allocation headroom
	DefaultMaxEvidenceBytes  = 4 << 10
	DefaultMaxArgumentsBytes = 4 << 10
	minOutputBytes           = 128
)

// maxEnvOutputBytes bounds the env override for MaxOutputBytes: hosts that need
// full JSON from read tools (e.g. evaluators routing calls through the sandbox)
// can raise it, but never into unbounded territory.
const maxEnvOutputBytes = 1 << 20

// LimitsFromEnv applies the optional LAST9_CODE_MODE_MAX_OUTPUT_BYTES override.
func LimitsFromEnv(getenv func(string) string) Limits {
	l := Limits{}
	if raw := strings.TrimSpace(getenv("LAST9_CODE_MODE_MAX_OUTPUT_BYTES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			l.MaxOutputBytes = min(n, maxEnvOutputBytes)
		}
	}
	return l
}

// Limits caps time, tool fan-out, and memory for one script run.
type Limits struct {
	Timeout        time.Duration
	MaxCalls       int
	MaxConcurrency int
	MaxRawBytes    int64
	MaxOutputBytes int
	MaxMemoryBytes int64
}

func (l Limits) withDefaults() Limits {
	if l.Timeout <= 0 {
		l.Timeout = DefaultTimeout
	}
	if l.MaxCalls <= 0 {
		l.MaxCalls = DefaultMaxCalls
	}
	if l.MaxConcurrency <= 0 {
		l.MaxConcurrency = DefaultMaxConcurrency
	}
	if l.MaxRawBytes <= 0 {
		l.MaxRawBytes = DefaultMaxRawBytes
	}
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = DefaultMaxOutputBytes
	} else if l.MaxOutputBytes < minOutputBytes {
		l.MaxOutputBytes = minOutputBytes
	}
	if l.MaxMemoryBytes <= 0 {
		l.MaxMemoryBytes = DefaultMaxMemoryBytes
	}
	return l
}

// CallRecord summarizes one inner tool call made by a script.
type CallRecord struct {
	Sequence          int                 `json:"sequence"`
	Tool              string              `json:"tool"`
	Arguments         map[string]any      `json:"arguments"`
	Executed          bool                `json:"executed"`
	DurationMs        int64               `json:"duration_ms"`
	IsError           bool                `json:"is_error,omitempty"`
	Evidence          any                 `json:"evidence,omitempty"`
	EvidenceTruncated bool                `json:"evidence_truncated,omitempty"`
	ReferenceURL      string              `json:"reference_url,omitempty"`
	Links             []map[string]string `json:"links,omitempty"`
}

// RunResult is the bounded output and call trace of one script run.
type RunResult struct {
	Output    string
	Calls     []CallRecord
	Truncated bool
}

// Executor runs sandboxed JS snippets against a Registry of read-only tools.
type Executor struct {
	registry *Registry
	limits   Limits
}

// NewExecutor constructs an Executor with default bounds for unset fields.
func NewExecutor(registry *Registry, limits Limits) *Executor {
	return &Executor{
		registry: registry,
		limits:   limits.withDefaults(),
	}
}

var errExecutionTimeout = errors.New("script execution timed out; narrow time ranges, add filters or make fewer tool calls before retrying")

type notExecutedError struct{ err error }

func (e notExecutedError) Error() string { return e.err.Error() }
func (e notExecutedError) Unwrap() error { return e.err }

func (e *Executor) runInProcess(ctx context.Context, code string) (*RunResult, error) {
	if strings.TrimSpace(code) == "" {
		return nil, errors.New("code must not be empty")
	}
	execCtx, cancel := context.WithTimeout(ctx, e.limits.Timeout)
	defer cancel()

	vm := goja.New()
	vm.SetMaxCallStackSize(256)
	stopInterrupt := context.AfterFunc(execCtx, func() {
		vm.Interrupt(errExecutionTimeout)
	})
	defer stopInterrupt()

	state := &runState{
		execCtx:  execCtx,
		executor: e,
	}

	if err := bindGlobals(vm, state); err != nil {
		return nil, fmt.Errorf("bind sandbox globals: %w", err)
	}

	wrapped := "(async function() {\n" + code + "\n})()"
	val, err := vm.RunString(wrapped)
	if err != nil {
		return state.result(""), formatJSError(execCtx, err)
	}

	resolved, err := unwrapPromise(val)
	if err != nil {
		return state.result(""), formatJSError(execCtx, err)
	}

	var out strings.Builder
	state.mu.Lock()
	for _, line := range state.logs {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	state.mu.Unlock()

	if resolved != nil && !goja.IsUndefined(resolved) {
		formatted := formatJSValue(resolved)
		if formatted != "" {
			if out.Len() > 0 {
				out.WriteByte('\n')
			}
			out.WriteString(formatted)
		}
	}

	return state.result(strings.TrimRight(out.String(), "\n")), nil
}

type runState struct {
	execCtx  context.Context
	executor *Executor

	callCount atomic.Int64
	rawBytes  atomic.Int64

	mu    sync.Mutex
	calls []CallRecord
	logs  []string
}

func (s *runState) result(output string) *RunResult {
	output, truncated := boundOutput(output, s.executor.limits.MaxOutputBytes, "output")
	s.mu.Lock()
	calls := append([]CallRecord(nil), s.calls...)
	s.mu.Unlock()
	sort.Slice(calls, func(i, j int) bool { return calls[i].Sequence < calls[j].Sequence })
	return &RunResult{
		Output:    output,
		Calls:     calls,
		Truncated: truncated,
	}
}

func boundOutput(output string, maxBytes int, label string) (string, bool) {
	if len(output) <= maxBytes {
		return output, false
	}
	marker := fmt.Sprintf("\n... [%s truncated at %d bytes]", label, maxBytes)
	if len(marker) >= maxBytes {
		return marker[:maxBytes], true
	}
	cut := maxBytes - len(marker)
	for cut > 0 && !utf8.ValidString(output[:cut]) {
		cut--
	}
	return output[:cut] + marker, true
}

func (s *runState) invokeTool(name string, args map[string]any) (any, error) {
	admitted, sequence := s.reserveParallelCalls(1)
	if admitted == 0 {
		return nil, fmt.Errorf("exceeded maximum of %d tool calls per execute_code run", s.executor.limits.MaxCalls)
	}
	return s.invokeToolAt(s.execCtx, name, args, sequence)
}

func (s *runState) reserveParallelCalls(requested int) (int, int) {
	for {
		used := s.callCount.Load()
		remaining := int64(s.executor.limits.MaxCalls) - used
		if remaining <= 0 {
			return 0, int(used) + 1
		}
		admitted := min(requested, int(remaining))
		if s.callCount.CompareAndSwap(used, used+int64(admitted)) {
			return admitted, int(used) + 1
		}
	}
}

func (s *runState) invokeToolAt(ctx context.Context, name string, args map[string]any, sequence int) (any, error) {
	if args == nil {
		args = map[string]any{}
	}
	rec := CallRecord{Sequence: sequence, Tool: name, Arguments: redactAndBoundMap(args, DefaultMaxArgumentsBytes)}
	s.mu.Lock()
	s.calls = append(s.calls, rec)
	callIndex := len(s.calls) - 1
	s.mu.Unlock()
	finish := func(outcome callOutcome) {
		evidence, truncated := redactAndBoundEvidence(outcome.evidence, DefaultMaxEvidenceBytes)
		s.mu.Lock()
		s.calls[callIndex].Executed = outcome.executed
		s.calls[callIndex].IsError = outcome.isError
		s.calls[callIndex].DurationMs = outcome.durationMs
		s.calls[callIndex].Evidence = evidence
		s.calls[callIndex].EvidenceTruncated = truncated
		s.calls[callIndex].ReferenceURL = outcome.referenceURL
		s.calls[callIndex].Links = outcome.links
		s.mu.Unlock()
	}
	entry, ok := s.executor.registry.Lookup(name)
	if !ok {
		msg := fmt.Sprintf("tool %q is not available in code mode (only read-only tools in the active toolset can be called; use search_tools to discover tools, or call write tools directly)", name)
		if hints := suggestToolSignatures(s.executor.registry, name, 3); len(hints) > 0 {
			msg += ". Did you mean: " + strings.Join(hints, "; ")
		}
		finish(callOutcome{isError: true, evidence: map[string]any{"error": msg}})
		return nil, errors.New(msg)
	}
	start := time.Now()
	prepared, err := entry.prepareCall(args)
	if err != nil {
		finish(callOutcome{isError: true, durationMs: time.Since(start).Milliseconds(), evidence: map[string]any{"error": err.Error()}})
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if entry.hasPrepare() {
		s.mu.Lock()
		s.calls[callIndex].Arguments = redactAndBoundMap(prepared.Args, DefaultMaxArgumentsBytes)
		s.mu.Unlock()
	}
	res, err := entry.callPrepared(ctx, prepared)
	dur := time.Since(start).Milliseconds()
	if !entry.hasPrepare() {
		// A Call-only entry may validate and rewrite args in place (the Linux
		// worker relays to the parent and copies back its validated arguments).
		recorded := redactAndBoundMap(args, DefaultMaxArgumentsBytes)
		s.mu.Lock()
		s.calls[callIndex].Arguments = recorded
		s.mu.Unlock()
	}

	if err != nil {
		var skipped notExecutedError
		finish(callOutcome{executed: !errors.As(err, &skipped), isError: true, durationMs: dur, evidence: map[string]any{"error": err.Error()}})
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	value, raw := toolResultValue(res)
	var refURL string
	var links []map[string]string
	if res != nil {
		refURL, links = extractMetaLinks(res.Meta)
	}
	totalBytes := s.rawBytes.Add(int64(len(raw)))
	if totalBytes > s.executor.limits.MaxRawBytes {
		finish(callOutcome{executed: true, isError: true, durationMs: dur, evidence: value, referenceURL: refURL, links: links})
		return nil, fmt.Errorf("exceeded maximum cumulative tool payload (%d bytes); narrow your query or limit", s.executor.limits.MaxRawBytes)
	}
	if res != nil && res.IsError {
		finish(callOutcome{executed: true, isError: true, durationMs: dur, evidence: value, referenceURL: refURL, links: links})
		return nil, fmt.Errorf("%s returned error: %s\nExpected signature: %s", name, raw, FormatSignature(entry))
	}
	finish(callOutcome{executed: true, durationMs: dur, evidence: value, referenceURL: refURL, links: links})
	return value, nil
}

// PreserveStructuredContent keeps handler-owned output ahead of an adapter fallback.
func PreserveStructuredContent(result *mcp.CallToolResult, fallback any) {
	if result != nil && result.StructuredContent == nil {
		result.StructuredContent = fallback
	}
}

func toolResultValue(result *mcp.CallToolResult) (any, string) {
	raw := extractResultText(result)
	if result == nil || result.StructuredContent == nil {
		return parseToolOutput(raw), raw
	}
	value := result.StructuredContent
	if structured, err := json.Marshal(value); err == nil {
		raw = string(structured)
	}
	return value, raw
}

type callOutcome struct {
	executed     bool
	isError      bool
	durationMs   int64
	evidence     any
	referenceURL string
	links        []map[string]string
}

// maxExecuteCodeLinks bounds the deep links kept per inner call and across a
// whole execute_code result, like the per-result caps of the tools it calls.
const maxExecuteCodeLinks = 25

func extractMetaLinks(meta mcp.Meta) (string, []map[string]string) {
	if len(meta) == 0 {
		return "", nil
	}
	refURL, _ := meta["reference_url"].(string)
	refURL = strings.TrimSpace(refURL)
	var links []map[string]string
	switch raw := meta["links"].(type) {
	case []map[string]string:
		for _, item := range raw {
			u := strings.TrimSpace(item["url"])
			if u == "" {
				continue
			}
			if len(links) == maxExecuteCodeLinks {
				break
			}
			links = append(links, map[string]string{"label": strings.TrimSpace(item["label"]), "url": u})
		}
	case []any:
		for _, elem := range raw {
			m, ok := elem.(map[string]any)
			if !ok {
				continue
			}
			u, _ := m["url"].(string)
			u = strings.TrimSpace(u)
			if u == "" {
				continue
			}
			if len(links) == maxExecuteCodeLinks {
				break
			}
			label, _ := m["label"].(string)
			links = append(links, map[string]string{"label": strings.TrimSpace(label), "url": u})
		}
	}
	return refURL, links
}

func suggestToolSignatures(reg *Registry, query string, limit int) []string {
	matches := reg.Search(query, limit, SearchDetailSignatures)
	if len(matches) == 0 {
		return nil
	}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m.Signature)
	}
	return out
}

func bindGlobals(vm *goja.Runtime, state *runState) error {
	last9Obj := vm.NewObject()
	var callLimitError *goja.Object
	throwToolError := func(err error) {
		if strings.HasPrefix(err.Error(), "exceeded maximum of ") {
			if callLimitError == nil {
				callLimitError = vm.NewGoError(err)
			}
			panic(callLimitError)
		}
		panic(vm.NewGoError(err))
	}
	for _, name := range state.executor.registry.Names() {
		toolName := name
		if err := last9Obj.Set(toolName, func(call goja.FunctionCall) goja.Value {
			args, err := exportArgs(call.Argument(0))
			if err != nil {
				panic(vm.NewTypeError("%s: %v", toolName, err))
			}
			val, err := state.invokeTool(toolName, args)
			if err != nil {
				throwToolError(err)
			}
			return vm.ToValue(val)
		}); err != nil {
			return err
		}
	}

	if err := last9Obj.Set("call", func(call goja.FunctionCall) goja.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewTypeError("last9.call requires a tool name"))
		}
		toolName := call.Argument(0).String()
		args, err := exportArgs(call.Argument(1))
		if err != nil {
			panic(vm.NewTypeError("last9.call(%s): %v", toolName, err))
		}
		val, err := state.invokeTool(toolName, args)
		if err != nil {
			throwToolError(err)
		}
		return vm.ToValue(val)
	}); err != nil {
		return err
	}

	if err := last9Obj.Set("tools", func(goja.FunctionCall) goja.Value {
		return vm.ToValue(state.executor.registry.Names())
	}); err != nil {
		return err
	}

	if err := last9Obj.Set("parallel", func(call goja.FunctionCall) goja.Value {
		res, err := runParallel(state, call.Argument(0))
		if err != nil {
			throwToolError(err)
		}
		return vm.ToValue(res)
	}); err != nil {
		return err
	}

	if err := vm.Set("last9", last9Obj); err != nil {
		return err
	}

	logFn := func(call goja.FunctionCall) goja.Value {
		parts := make([]string, 0, len(call.Arguments))
		for _, arg := range call.Arguments {
			parts = append(parts, formatJSValue(arg))
		}
		state.mu.Lock()
		state.logs = append(state.logs, strings.Join(parts, " "))
		state.mu.Unlock()
		return goja.Undefined()
	}
	consoleObj := vm.NewObject()
	_ = consoleObj.Set("log", logFn)
	_ = consoleObj.Set("info", logFn)
	_ = consoleObj.Set("warn", logFn)
	_ = consoleObj.Set("error", logFn)
	if err := vm.Set("console", consoleObj); err != nil {
		return err
	}
	return vm.Set("text", logFn)
}

type parallelSpec struct {
	tool string
	args map[string]any
}

func runParallel(state *runState, arg goja.Value) (any, error) {
	if arg == nil || goja.IsUndefined(arg) || goja.IsNull(arg) {
		return nil, errors.New("last9.parallel requires an array or object of { tool, args } specs")
	}
	exported := arg.Export()
	switch v := exported.(type) {
	case []any:
		specs, err := parseSliceSpecs(v)
		if err != nil {
			return nil, err
		}
		admitted, firstSequence := state.reserveParallelCalls(len(specs))
		out := make([]any, admitted)
		g, parallelCtx := errgroup.WithContext(state.execCtx)
		g.SetLimit(state.executor.limits.MaxConcurrency)
		for i, sp := range specs[:admitted] {
			idx, spec := i, sp
			sequence := firstSequence + i
			g.Go(func() error {
				res, err := state.invokeToolAt(parallelCtx, spec.tool, spec.args, sequence)
				if err != nil {
					return err
				}
				out[idx] = res
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		if admitted < len(specs) {
			return nil, fmt.Errorf("exceeded maximum of %d tool calls per execute_code run", state.executor.limits.MaxCalls)
		}
		return out, nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		specs := make([]parallelSpec, 0, len(v))
		for _, k := range keys {
			raw := v[k]
			sp, err := parseOneSpec(raw)
			if err != nil {
				return nil, fmt.Errorf("parallel[%q]: %w", k, err)
			}
			specs = append(specs, sp)
		}
		admitted, firstSequence := state.reserveParallelCalls(len(specs))
		results := make([]any, admitted)
		g, parallelCtx := errgroup.WithContext(state.execCtx)
		g.SetLimit(state.executor.limits.MaxConcurrency)
		for i, sp := range specs[:admitted] {
			idx, spec := i, sp
			sequence := firstSequence + i
			g.Go(func() error {
				res, err := state.invokeToolAt(parallelCtx, spec.tool, spec.args, sequence)
				if err != nil {
					return err
				}
				results[idx] = res
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		if admitted < len(specs) {
			return nil, fmt.Errorf("exceeded maximum of %d tool calls per execute_code run", state.executor.limits.MaxCalls)
		}
		out := make(map[string]any, len(keys))
		for i, k := range keys {
			out[k] = results[i]
		}
		return out, nil
	default:
		return nil, errors.New("last9.parallel requires an array or object of { tool, args } specs")
	}
}

func parseSliceSpecs(items []any) ([]parallelSpec, error) {
	out := make([]parallelSpec, 0, len(items))
	for i, item := range items {
		sp, err := parseOneSpec(item)
		if err != nil {
			return nil, fmt.Errorf("parallel[%d]: %w", i, err)
		}
		out = append(out, sp)
	}
	return out, nil
}

func parseOneSpec(raw any) (parallelSpec, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return parallelSpec{}, errors.New("each entry must be { tool: string, args?: object }")
	}
	toolName, _ := m["tool"].(string)
	if strings.TrimSpace(toolName) == "" {
		return parallelSpec{}, errors.New("missing tool name")
	}
	var args map[string]any
	if rawArgs, exists := m["args"]; exists && rawArgs != nil {
		argsMap, ok := rawArgs.(map[string]any)
		if !ok {
			return parallelSpec{}, errors.New("args must be an object")
		}
		args = argsMap
	}
	return parallelSpec{tool: toolName, args: args}, nil
}

func exportArgs(v goja.Value) (map[string]any, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return map[string]any{}, nil
	}
	exported := v.Export()
	m, ok := exported.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("arguments must be an object, got %T", exported)
	}
	return m, nil
}

func unwrapPromise(v goja.Value) (goja.Value, error) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return v, nil
	}
	p, ok := v.Export().(*goja.Promise)
	if !ok {
		return v, nil
	}
	switch p.State() {
	case goja.PromiseStateFulfilled:
		return p.Result(), nil
	case goja.PromiseStateRejected:
		return nil, fmt.Errorf("%v", p.Result())
	default:
		return nil, errors.New("script returned an unresolved Promise (use synchronous last9.<tool>() calls or last9.parallel())")
	}
}

func formatJSError(ctx context.Context, err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if ctx.Err() != nil {
			return errExecutionTimeout
		}
		return fmt.Errorf("script interrupted: %v", interrupted.Value())
	}
	return err
}

func extractResultText(res *mcp.CallToolResult) string {
	if res == nil {
		return ""
	}
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			return tc.Text
		}
	}
	return ""
}

func parseToolOutput(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			return parsed
		}
	}
	return raw
}

func formatJSValue(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) {
		return ""
	}
	if goja.IsNull(v) {
		return "null"
	}
	exported := v.Export()
	if s, ok := exported.(string); ok {
		return s
	}
	b, err := json.Marshal(exported)
	if err != nil {
		return v.String()
	}
	return string(b)
}
