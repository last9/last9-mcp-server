package traces

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesPreservesRegexpBackslashesThroughTranslation(t *testing.T) {
	const statement = "SELECT id FROM EXAMPLE_TABLE"
	const nearMatch = "SELECT id FROM EXAMPLE_TABLE_EXTRA"

	tests := []struct {
		name     string
		pipeline []map[string]interface{}
		match    func(*regexp.Regexp, string) bool
	}{
		{
			name: "filter",
			pipeline: []map[string]interface{}{{
				"type": "filter",
				"query": map[string]interface{}{"$and": []interface{}{
					map[string]interface{}{"$regex": []interface{}{"attributes['db.statement']", `(?i)\bexample_table\b`}},
				}},
			}},
			match: func(re *regexp.Regexp, value string) bool { return re.MatchString(value) },
		},
		{
			name: "negative filter",
			pipeline: []map[string]interface{}{{
				"type": "filter",
				"query": map[string]interface{}{"$and": []interface{}{
					map[string]interface{}{"$notregex": []interface{}{"attributes['db.statement']", `(?i)\bexample_table_extra\b`}},
				}},
			}},
			match: func(re *regexp.Regexp, value string) bool { return !re.MatchString(value) },
		},
		{
			name: "case-insensitive filter",
			pipeline: []map[string]interface{}{{
				"type": "filter",
				"query": map[string]interface{}{"$and": []interface{}{
					map[string]interface{}{"$iregex": []interface{}{"attributes['db.statement']", `\bexample_table\b`}},
				}},
			}},
			match: func(re *regexp.Regexp, value string) bool { return re.MatchString(strings.ToLower(value)) },
		},
		{
			name: "case-insensitive negative filter",
			pipeline: []map[string]interface{}{{
				"type": "filter",
				"query": map[string]interface{}{"$and": []interface{}{
					map[string]interface{}{"$inotregex": []interface{}{"attributes['db.statement']", `\bexample_table_extra\b`}},
				}},
			}},
			match: func(re *regexp.Regexp, value string) bool { return !re.MatchString(strings.ToLower(value)) },
		},
		{
			name: "extraction",
			pipeline: []map[string]interface{}{{
				"type":    "parse",
				"parser":  "regexp",
				"pattern": `(?i)\bFROM\s+(?P<table>[A-Z_]+)\b`,
			}},
			match: func(re *regexp.Regexp, value string) bool {
				matches := re.FindStringSubmatch(value)
				return matches != nil && matches[re.SubexpIndex("table")] == "EXAMPLE_TABLE"
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				var request struct {
					Pipeline []map[string]interface{} `json:"pipeline"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode request: %v", err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}

				pattern := traceTestPattern(request.Pipeline[0])
				translated := decodeTraceTestLiteral(pattern)
				re, err := regexp.Compile(translated)
				if err != nil {
					t.Errorf("compile translated pattern %q: %v", translated, err)
					http.Error(w, "bad pattern", http.StatusBadRequest)
					return
				}

				matched := tt.match(re, statement)
				nearMatched := tt.match(re, nearMatch)
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[` + strconv.FormatBool(matched) + `,` + strconv.FormatBool(nearMatched) + `]}}`))
			}))
			defer server.Close()

			handler := NewGetTracesHandler(server.Client(), testChunkTracesConfig(server.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
				TracejsonQuery:  tt.pipeline,
				LookbackMinutes: 1,
			})
			if err != nil {
				t.Fatalf("get traces: %v", err)
			}
			var response map[string]interface{}
			if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &response); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			data := response["data"].(map[string]interface{})
			matches := data["result"].([]interface{})
			if matches[0] != true || matches[1] != false {
				t.Fatalf("matches = %v, want known statement matched and near-match excluded", matches)
			}
		})
	}
}

func TestEscapeTraceRegexpBackslashesPreservesByteEscapes(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		want    string
	}{
		{name: "word boundary", pattern: `\bfrom\b`, want: `\\bfrom\\b`},
		{name: "byte escape followed by literal", pattern: `\x66rom`, want: `\\x{66}rom`},
		{name: "byte escape within expression", pattern: `(\x66)rom`, want: `(\\x{66})rom`},
		{name: "multiple byte escapes", pattern: `\x0a\x09select`, want: `\\x{0a}\\x{09}select`},
		{name: "escaped backslash before byte escape text", pattern: `\\x6e`, want: `\\\\x6e`},
		{name: "byte escape for dot", pattern: `\x2e`, want: `\\x{2e}`},
		{name: "byte escape for backslash", pattern: `\x5c`, want: `\\x{5c}`},
		{name: "braced hex escape", pattern: `\x{66}rom`, want: `\\x{66}rom`},
		{name: "incomplete byte escape", pattern: `\x6`, want: `\\x6`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pipeline := []map[string]interface{}{{
				"type": "filter",
				"query": map[string]interface{}{"$and": []interface{}{
					map[string]interface{}{"$regex": []interface{}{
						"attributes['db.statement']", tt.pattern,
					}},
				}},
			}}

			escaped := escapeTraceRegexpBackslashes(pipeline).([]map[string]interface{})
			if got := traceTestPattern(escaped[0]); got != tt.want {
				t.Fatalf("escaped pattern = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEscapeTraceRegexpBackslashesPreservesLiteralMatches(t *testing.T) {
	tests := []struct {
		name       string
		pattern    string
		match      string
		nonmatches []string
	}{
		{name: "escaped backslash before byte escape text", pattern: `\\x6e`, match: `\x6e`, nonmatches: []string{"\n", "x6e"}},
		{name: "byte escape for dot", pattern: `\x2e`, match: ".", nonmatches: []string{"x", ""}},
		{name: "byte escape for backslash", pattern: `\x5c`, match: `\`, nonmatches: []string{"x", ""}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			escaped := escapeTraceRegexpPattern(tt.pattern)
			re, err := regexp.Compile(decodeTraceTestLiteral(escaped))
			if err != nil {
				t.Fatalf("compile translated pattern %q: %v", escaped, err)
			}
			if !re.MatchString(tt.match) {
				t.Fatalf("translated pattern %q does not match %q", escaped, tt.match)
			}
			for _, value := range tt.nonmatches {
				if re.MatchString(value) {
					t.Fatalf("translated pattern %q unexpectedly matches %q", escaped, value)
				}
			}
		})
	}
}

func TestEscapeTraceRegexpPatternPreservesEveryByteEscapeContext(t *testing.T) {
	contexts := []struct {
		name    string
		pattern func(string) string
	}{
		{name: "plain", pattern: func(escape string) string { return escape }},
		{name: "character class", pattern: func(escape string) string { return "[a" + escape + "z]" }},
		{name: "concatenated", pattern: func(escape string) string { return "a" + escape + "z" }},
		{name: "escaped backslash", pattern: func(escape string) string { return `\\` + escape[1:] }},
	}

	for _, context := range contexts {
		t.Run(context.name, func(t *testing.T) {
			for value := 0; value <= 0xff; value++ {
				pattern := context.pattern(fmt.Sprintf(`\x%02x`, value))
				translated := decodeTraceTestLiteral(escapeTraceRegexpPattern(pattern))
				want, wantErr := regexp.Compile(pattern)
				got, gotErr := regexp.Compile(translated)
				if (wantErr == nil) != (gotErr == nil) {
					t.Fatalf("byte escape 0x%02x translated from %q to %q: errors %v and %v", value, pattern, translated, wantErr, gotErr)
				}
				if wantErr == nil && !regexpEquivalent(want, got) {
					t.Fatalf("byte escape 0x%02x translated from %q to non-equivalent %q", value, pattern, translated)
				}
			}
		})
	}
}

func regexpEquivalent(left, right *regexp.Regexp) bool {
	for value := 0; value <= 0xff; value++ {
		input := string(rune(value))
		if left.MatchString(input) != right.MatchString(input) {
			return false
		}
	}
	return true
}

func decodeTraceTestLiteral(value string) string {
	decoded := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		if value[i] == '\\' && i+1 < len(value) {
			i++
		}
		decoded = append(decoded, value[i])
	}
	return string(decoded)
}

func traceTestPattern(stage map[string]interface{}) string {
	if pattern, ok := stage["pattern"].(string); ok {
		return pattern
	}
	query := stage["query"].(map[string]interface{})
	conditions := query["$and"].([]interface{})
	condition := conditions[0].(map[string]interface{})
	for _, operator := range []string{"$regex", "$notregex", "$iregex", "$inotregex"} {
		if args, ok := condition[operator].([]interface{}); ok {
			return args[1].(string)
		}
	}
	return ""
}
