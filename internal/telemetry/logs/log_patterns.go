package logs

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Log pattern mining is a Drain-style template miner run in the MCP server
// over a bounded sample of lines: the Last9 API has no log-pattern endpoint.
const (
	patternWildcard          = "<*>"
	emptyPatternTemplate     = "(empty message)"
	patternRouteTokens       = 2
	maxCachedPatternMessages = 128
	patternSimilarity        = 0.5
	maxPatternTextRunes      = 500
	unknownPatternSeverity   = "unknown"
)

// Masks run in order: the specific shapes first, so a bare-number mask cannot
// split a UUID, timestamp or address into several wildcards.
var patternMasks = []struct {
	required string
	re       *regexp.Regexp
}{
	{"-", regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)},
	{"-", regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:?\d{2})?`)},
	// Four-part versions (1.2.3.4) mask like IPs. That merges nothing extra:
	// the bare-number mask below would wildcard every part of them anyway.
	{".", regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}(:\d+)?\b`)},
	{"0x", regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)},
	{"", regexp.MustCompile(`\b[0-9a-fA-F]{16,}\b`)},
	{"", regexp.MustCompile(`\b\d+(\.\d+)?\b`)},
}

var patternJSONMessageKeys = []string{"message", "msg", "log", "event", "error", "err"}

// LogPatternStats is one pattern's footprint in one sampled window.
type LogPatternStats struct {
	Count          int            `json:"count"`
	FirstSeen      string         `json:"first_seen,omitempty"`
	LastSeen       string         `json:"last_seen,omitempty"`
	SeverityCounts map[string]int `json:"severity_counts,omitempty"`
}

type logPattern struct {
	tokens      []string
	wildcards   int
	sample      string
	sampled     bool
	samples     []string
	sampleTimes []string
	windows     []patternWindow
}

type patternWindow struct {
	count      int
	first      time.Time
	last       time.Time
	severities map[string]int
}

// template is cut like a sample: a JSON body without a message key templates
// as the whole body, and a few of those would otherwise fill the response.
func (p *logPattern) template() string {
	if len(p.tokens) == 0 {
		return emptyPatternTemplate
	}
	return truncatePatternText(strings.Join(p.tokens, " "))
}

func (p *logPattern) stats(window int) LogPatternStats {
	w := p.windows[window]
	stats := LogPatternStats{Count: w.count}
	if !w.first.IsZero() {
		stats.FirstSeen = w.first.Format(time.RFC3339)
		stats.LastSeen = w.last.Format(time.RFC3339)
	}
	if len(w.severities) > 0 {
		stats.SeverityCounts = w.severities
	}
	return stats
}

// mineLogPatterns clusters every window's lines into shared templates and
// returns those holding a line. Counting waits for learning to end: templates
// generalise as lines arrive, so earlier counts would split identical lines.
func mineLogPatterns(windows ...[]LogEntry) ([]*logPattern, error) {
	miner := logPatternMiner{groups: map[string][]*logPattern{}}
	// Bound the extra index for windows of unique messages. Learning copies
	// its templates, so identical messages can share immutable tokens.
	byMessage := make(map[string][]string)
	tokens := make([][][]string, len(windows))
	for w, entries := range windows {
		tokens[w] = make([][]string, len(entries))
		for i, entry := range entries {
			parts, ok := byMessage[entry.Message]
			if !ok {
				parts = patternTokens(entry.Message)
				if len(byMessage) < maxCachedPatternMessages {
					byMessage[entry.Message] = parts
				}
			}
			tokens[w][i] = parts
			miner.learn(parts)
		}
	}
	if err := miner.count(windows, tokens); err != nil {
		return nil, err
	}

	counted := make([]*logPattern, 0, len(miner.patterns))
	for _, p := range miner.patterns {
		if p.sampled {
			counted = append(counted, p)
		}
	}
	return counted, nil
}

type logPatternMiner struct {
	groups   map[string][]*logPattern
	patterns []*logPattern
}

func (m *logPatternMiner) learn(tokens []string) {
	key := patternRouteKey(tokens)
	if pattern := bestPatternMatch(m.groups[key], tokens); pattern != nil {
		pattern.generalise(tokens)
		return
	}
	pattern := &logPattern{tokens: append([]string(nil), tokens...)}
	for _, token := range tokens {
		if token == patternWildcard {
			pattern.wildcards++
		}
	}
	m.groups[key] = append(m.groups[key], pattern)
	m.patterns = append(m.patterns, pattern)
}

// assign returns the most specific final template the line fits, earliest
// first on ties. One always fits: the template that learned the line only
// ever turned tokens differing from it into wildcards.
func (m *logPatternMiner) assign(tokens []string) *logPattern {
	var best *logPattern
	for _, candidate := range m.groups[patternRouteKey(tokens)] {
		if candidate.fits(tokens) && (best == nil || candidate.wildcards < best.wildcards) {
			best = candidate
		}
	}
	return best
}

func (m *logPatternMiner) count(windows [][]LogEntry, tokens [][][]string) error {
	for _, p := range m.patterns {
		p.windows = make([]patternWindow, len(windows))
	}
	for w, entries := range windows {
		for i, entry := range entries {
			pattern := m.assign(tokens[w][i])
			if pattern == nil {
				return fmt.Errorf("log line %q fits no log pattern, so pattern counts would be wrong", truncatePatternText(entry.Message))
			}
			pattern.record(w, entry)
		}
	}
	return nil
}

func (p *logPattern) fits(tokens []string) bool {
	if len(p.tokens) != len(tokens) {
		return false
	}
	for i, token := range p.tokens {
		if token != patternWildcard && token != tokens[i] {
			return false
		}
	}
	return true
}

func (p *logPattern) record(window int, entry LogEntry) {
	if !p.sampled {
		p.sample, p.sampled = truncatePatternText(entry.Message), true
	}
	if len(p.samples) < maxSummaryPatternSamples && !slices.Contains(p.samples, entry.Message) {
		p.samples = append(p.samples, entry.Message)
		p.sampleTimes = append(p.sampleTimes, entry.Timestamp)
	}
	p.windows[window].record(entry)
}

func (w *patternWindow) record(entry LogEntry) {
	w.count++
	if ts, err := time.Parse(time.RFC3339Nano, entry.Timestamp); err == nil {
		ts = ts.UTC()
		if w.first.IsZero() || ts.Before(w.first) {
			w.first = ts
		}
		if ts.After(w.last) {
			w.last = ts
		}
	}
	severity := strings.TrimSpace(entry.Severity)
	if severity == "" {
		severity = unknownPatternSeverity
	}
	if w.severities == nil {
		w.severities = map[string]int{}
	}
	w.severities[severity]++
}

func (p *logPattern) generalise(tokens []string) {
	for i, token := range tokens {
		if p.tokens[i] != token && p.tokens[i] != patternWildcard {
			p.tokens[i] = patternWildcard
			p.wildcards++
		}
	}
}

func bestPatternMatch(candidates []*logPattern, tokens []string) *logPattern {
	var best *logPattern
	bestScore := -1.0
	for _, candidate := range candidates {
		score := patternSimilarityScore(candidate.tokens, tokens)
		if score >= patternSimilarity && score > bestScore {
			best, bestScore = candidate, score
		}
	}
	return best
}

func patternSimilarityScore(template, tokens []string) float64 {
	if len(template) != len(tokens) {
		return 0
	}
	if len(tokens) == 0 {
		return 1
	}
	same := 0
	for i := range tokens {
		if template[i] == tokens[i] {
			same++
		}
	}
	return float64(same) / float64(len(tokens))
}

// patternRouteKey groups candidates by token count and leading tokens, as
// Drain's fixed-depth tree does. Tokens holding digits route as wildcards
// because they are likely variables the masks missed.
func patternRouteKey(tokens []string) string {
	parts := make([]string, 1, 1+patternRouteTokens)
	parts[0] = strconv.Itoa(len(tokens))
	for i := 0; i < patternRouteTokens && i < len(tokens); i++ {
		token := tokens[i]
		if strings.ContainsAny(token, "0123456789") {
			token = patternWildcard
		}
		parts = append(parts, token)
	}
	return strings.Join(parts, "\x00")
}

func patternTokens(message string) []string {
	text := patternText(message)
	for _, mask := range patternMasks {
		if mask.required == "" || strings.Contains(text, mask.required) {
			text = mask.re.ReplaceAllString(text, patternWildcard)
		}
	}
	return strings.Fields(text)
}

// patternText clusters a JSON body on its message field: its other keys
// (timestamps, ids, levels) would otherwise outvote a differing message.
func patternText(message string) string {
	trimmed := strings.TrimSpace(message)
	if !strings.HasPrefix(trimmed, "{") {
		return message
	}
	if text, ok := extractPatternJSONMessage(trimmed); ok {
		if text != "" {
			return text
		}
		return message
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(trimmed), &body); err != nil {
		return message
	}
	for _, key := range patternJSONMessageKeys {
		if text, ok := body[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return message
}

func patternMessageKeyIndex(key string) int {
	switch key {
	case "message":
		return 0
	case "msg":
		return 1
	case "log":
		return 2
	case "event":
		return 3
	case "error":
		return 4
	case "err":
		return 5
	default:
		return -1
	}
}

// extractPatternJSONMessage scans top-level JSON fields without allocating a
// map; ok=false delegates escapes, non-ASCII, deep nesting, and errors to encoding/json.
func extractPatternJSONMessage(s string) (string, bool) {
	if len(s) == 0 || s[0] != '{' {
		return "", false
	}
	i := skipJSONSpace(s, 1)
	if i >= len(s) {
		return "", false
	}
	if s[i] == '}' {
		return "", skipJSONSpace(s, i+1) == len(s)
	}
	var values [6]string
	for {
		key, next, ok := scanSimpleJSONString(s, i)
		if !ok {
			return "", false
		}
		i = skipJSONSpace(s, next)
		if i >= len(s) || s[i] != ':' {
			return "", false
		}
		i = skipJSONSpace(s, i+1)
		if i >= len(s) {
			return "", false
		}
		if idx := patternMessageKeyIndex(key); idx >= 0 {
			if s[i] == '"' {
				val, vnext, ok := scanSimpleJSONString(s, i)
				if !ok {
					return "", false
				}
				values[idx] = val
				i = vnext
			} else {
				vnext, ok := skipSimpleJSONValue(s, i, 0)
				if !ok {
					return "", false
				}
				values[idx] = ""
				i = vnext
			}
		} else {
			vnext, ok := skipSimpleJSONValue(s, i, 0)
			if !ok {
				return "", false
			}
			i = vnext
		}
		i = skipJSONSpace(s, i)
		if i >= len(s) {
			return "", false
		}
		if s[i] == ',' {
			i = skipJSONSpace(s, i+1)
			continue
		}
		if s[i] != '}' || skipJSONSpace(s, i+1) != len(s) {
			return "", false
		}
		for _, val := range values {
			if strings.TrimSpace(val) != "" {
				return val, true
			}
		}
		return "", true
	}
}

func skipJSONSpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

func scanSimpleJSONString(s string, i int) (string, int, bool) {
	if i >= len(s) || s[i] != '"' {
		return "", 0, false
	}
	start := i + 1
	for j := start; j < len(s); j++ {
		c := s[j]
		if c == '"' {
			return s[start:j], j + 1, true
		}
		if c == '\\' || c < 0x20 || c >= 0x80 {
			return "", 0, false
		}
	}
	return "", 0, false
}

func skipSimpleJSONString(s string, i int) (int, bool) {
	if i >= len(s) || s[i] != '"' {
		return 0, false
	}
	for j := i + 1; j < len(s); j++ {
		c := s[j]
		if c == '"' {
			return j + 1, true
		}
		if c == '\\' {
			j++
			if j >= len(s) {
				return 0, false
			}
			switch s[j] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			default:
				return 0, false
			}
			continue
		}
		if c < 0x20 || c >= 0x80 {
			return 0, false
		}
	}
	return 0, false
}

func skipSimpleJSONValue(s string, i, depth int) (int, bool) {
	if i >= len(s) || depth > 32 {
		return 0, false
	}
	switch s[i] {
	case '"':
		return skipSimpleJSONString(s, i)
	case '{':
		return skipSimpleJSONObject(s, i, depth+1)
	case '[':
		return skipSimpleJSONArray(s, i, depth+1)
	case 't':
		if strings.HasPrefix(s[i:], "true") {
			return i + 4, true
		}
	case 'f':
		if strings.HasPrefix(s[i:], "false") {
			return i + 5, true
		}
	case 'n':
		if strings.HasPrefix(s[i:], "null") {
			return i + 4, true
		}
	default:
		return skipSimpleJSONNumber(s, i)
	}
	return 0, false
}

func skipSimpleJSONObject(s string, i, depth int) (int, bool) {
	i = skipJSONSpace(s, i+1)
	if i >= len(s) {
		return 0, false
	}
	if s[i] == '}' {
		return i + 1, true
	}
	for {
		next, ok := skipSimpleJSONString(s, i)
		if !ok {
			return 0, false
		}
		i = skipJSONSpace(s, next)
		if i >= len(s) || s[i] != ':' {
			return 0, false
		}
		i = skipJSONSpace(s, i+1)
		next, ok = skipSimpleJSONValue(s, i, depth)
		if !ok {
			return 0, false
		}
		i = skipJSONSpace(s, next)
		if i >= len(s) {
			return 0, false
		}
		if s[i] == ',' {
			i = skipJSONSpace(s, i+1)
			continue
		}
		if s[i] == '}' {
			return i + 1, true
		}
		return 0, false
	}
}

func skipSimpleJSONArray(s string, i, depth int) (int, bool) {
	i = skipJSONSpace(s, i+1)
	if i >= len(s) {
		return 0, false
	}
	if s[i] == ']' {
		return i + 1, true
	}
	for {
		next, ok := skipSimpleJSONValue(s, i, depth)
		if !ok {
			return 0, false
		}
		i = skipJSONSpace(s, next)
		if i >= len(s) {
			return 0, false
		}
		if s[i] == ',' {
			i = skipJSONSpace(s, i+1)
			continue
		}
		if s[i] == ']' {
			return i + 1, true
		}
		return 0, false
	}
}

func skipSimpleJSONNumber(s string, i int) (int, bool) {
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) {
		return 0, false
	}
	if s[i] == '0' {
		i++
	} else if s[i] >= '1' && s[i] <= '9' {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	} else {
		return 0, false
	}
	if i < len(s) && s[i] == '.' {
		i++
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			return 0, false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			return 0, false
		}
	}
	return i, true
}

func truncatePatternText(message string) string {
	if len(message) <= maxPatternTextRunes {
		return message
	}
	count := 0
	for i, r := range message {
		if r == utf8.RuneError {
			runes := []rune(message)
			if len(runes) <= maxPatternTextRunes {
				return message
			}
			return string(runes[:maxPatternTextRunes]) + "…"
		}
		if count == maxPatternTextRunes {
			return message[:i] + "…"
		}
		count++
	}
	return message
}
