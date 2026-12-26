package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolCallFunc executes one registered read-only tool in-process.
type ToolCallFunc func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error)

// PreparedArgs holds validated tool arguments and their canonical JSON encoding.
type PreparedArgs struct {
	Args map[string]any
	Raw  json.RawMessage
}

type ToolPrepareFunc func(args map[string]any) (map[string]any, error)

// ToolPrepareCallFunc validates arguments and keeps their JSON bytes for the handler.
type ToolPrepareCallFunc func(args map[string]any) (PreparedArgs, error)

// ToolCallPreparedFunc executes a tool with arguments already validated by PrepareCall.
type ToolCallPreparedFunc func(ctx context.Context, prepared PreparedArgs) (*mcp.CallToolResult, error)

// ToolEntry describes a read-only tool callable from code mode.
type ToolEntry struct {
	Name         string
	Title        string
	Description  string
	Signature    string
	InputSchema  map[string]any
	OutputSchema map[string]any
	Prepare      ToolPrepareFunc
	PrepareCall  ToolPrepareCallFunc
	Call         ToolCallFunc
	CallPrepared ToolCallPreparedFunc
}

func (e ToolEntry) hasPrepare() bool {
	return e.PrepareCall != nil || e.Prepare != nil
}

func (e ToolEntry) prepareCall(args map[string]any) (PreparedArgs, error) {
	if e.PrepareCall != nil {
		return e.PrepareCall(args)
	}
	if e.Prepare == nil {
		return PreparedArgs{Args: args}, nil
	}
	prepared, err := e.Prepare(args)
	return PreparedArgs{Args: prepared}, err
}

func (e ToolEntry) callPrepared(ctx context.Context, prepared PreparedArgs) (result *mcp.CallToolResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.ErrorContext(ctx, "code mode inner tool panicked",
				"tool", e.Name,
				"panic_type", fmt.Sprintf("%T", recovered),
				"stack", string(debug.Stack()))
			result = nil
			err = fmt.Errorf("%s failed unexpectedly", e.Name)
		}
	}()
	if e.CallPrepared != nil {
		return e.CallPrepared(ctx, prepared)
	}
	return e.Call(ctx, prepared.Args)
}

type indexedEntry struct {
	entry      ToolEntry
	nameLower  string
	descLower  string
	propsLower string
	signature  string
	summary    string
}

// Registry holds the read-only tools exposed to search_tools and execute_code.
type Registry struct {
	byName     map[string]int
	sorted     []indexedEntry
	names      []string
	signatures map[string]string
}

// NewRegistry builds an immutable registry sorted by tool name.
func NewRegistry(entries []ToolEntry) *Registry {
	r := &Registry{
		byName:     make(map[string]int, len(entries)),
		sorted:     make([]indexedEntry, 0, len(entries)),
		names:      make([]string, 0, len(entries)),
		signatures: make(map[string]string, len(entries)),
	}
	for _, e := range entries {
		sig := FormatSignature(e)
		if e.Signature == "" {
			e.Signature = sig
		}
		r.sorted = append(r.sorted, indexedEntry{
			entry:      e,
			nameLower:  strings.ToLower(e.Name),
			descLower:  strings.ToLower(e.Description),
			propsLower: strings.ToLower(propertyNames(e.InputSchema)),
			signature:  sig,
			summary:    firstLine(e.Description),
		})
	}
	sort.Slice(r.sorted, func(i, j int) bool {
		return r.sorted[i].entry.Name < r.sorted[j].entry.Name
	})
	for i, item := range r.sorted {
		r.byName[item.entry.Name] = i
		r.names = append(r.names, item.entry.Name)
		r.signatures[item.entry.Name] = item.signature
	}
	return r
}

// Lookup returns the tool entry for name.
func (r *Registry) Lookup(name string) (ToolEntry, bool) {
	idx, ok := r.byName[name]
	if !ok {
		return ToolEntry{}, false
	}
	return r.sorted[idx].entry, true
}

// Names returns all registered tool names in sorted order.
func (r *Registry) Names() []string {
	return slices.Clone(r.names)
}

func (r *Registry) Signatures() map[string]string {
	return maps.Clone(r.signatures)
}

// Len returns the number of registered tools.
func (r *Registry) Len() int {
	return len(r.sorted)
}

// SearchResult is one ranked match returned by Registry.Search.
type SearchResult struct {
	Name        string         `json:"name"`
	Signature   string         `json:"signature,omitempty"`
	Summary     string         `json:"summary,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// SearchDetailLevel controls how much metadata Registry.Search returns.
type SearchDetailLevel string

const (
	SearchDetailNames      SearchDetailLevel = "names"
	SearchDetailSignatures SearchDetailLevel = "signatures"
	SearchDetailFull       SearchDetailLevel = "full"
	searchDetailDefault    SearchDetailLevel = ""
	SearchToolsMaxResults                    = 500
)

// Search ranks registered tools against query. An empty query lists tools by name.
func (r *Registry) Search(query string, limit int, detail SearchDetailLevel) []SearchResult {
	if limit <= 0 {
		limit = 10
	}
	// 500 so one empty-query call can list the whole registry: hosts and
	// evaluators need the full catalog to mirror the served surface.
	if limit > SearchToolsMaxResults {
		limit = SearchToolsMaxResults
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		entries := r.sorted
		if len(entries) > limit {
			entries = entries[:limit]
		}
		out := make([]SearchResult, 0, len(entries))
		for _, e := range entries {
			out = append(out, searchResult(e, resolvedSearchDetail(detail, false)))
		}
		return out
	}

	// Exact tool name match returns full details immediately.
	if idx, ok := r.byName[trimmed]; ok {
		return []SearchResult{searchResult(r.sorted[idx], resolvedSearchDetail(detail, true))}
	}

	queryLower := strings.ToLower(trimmed)
	tokens := tokenize(queryLower)
	type scored struct {
		entry indexedEntry
		score int
	}
	var matches []scored
	for _, e := range r.sorted {
		s := scoreEntry(e, queryLower, tokens)
		if s > 0 {
			matches = append(matches, scored{entry: e, score: s})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		return matches[i].entry.entry.Name < matches[j].entry.entry.Name
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	out := make([]SearchResult, 0, len(matches))
	for _, m := range matches {
		out = append(out, searchResult(m.entry, resolvedSearchDetail(detail, false)))
	}
	return out
}

func resolvedSearchDetail(detail SearchDetailLevel, exact bool) SearchDetailLevel {
	if detail != searchDetailDefault {
		return detail
	}
	if exact {
		return SearchDetailFull
	}
	return SearchDetailSignatures
}

func searchResult(item indexedEntry, detail SearchDetailLevel) SearchResult {
	result := SearchResult{Name: item.entry.Name}
	if detail == SearchDetailSignatures || detail == SearchDetailFull {
		result.Signature = item.signature
		result.Summary = item.summary
	}
	if detail == SearchDetailFull {
		result.Description = item.entry.Description
		result.InputSchema = item.entry.InputSchema
	}
	return result
}

func scoreEntry(e indexedEntry, queryLower string, tokens []string) int {
	score := 0
	if e.nameLower == queryLower {
		score += 100
	} else if strings.Contains(e.nameLower, queryLower) {
		score += 40
	}
	if strings.Contains(e.descLower, queryLower) {
		score += 15
	}
	for _, tok := range tokens {
		if strings.Contains(e.nameLower, tok) {
			score += 12
		}
		if strings.Contains(e.propsLower, tok) {
			score += 6
		}
		if strings.Contains(e.descLower, tok) {
			score += 3
		}
	}
	return score
}

func tokenize(s string) []string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	seen := make(map[string]struct{}, len(fields))
	var out []string
	for _, f := range fields {
		if len(f) < 2 {
			continue
		}
		if _, ok := seen[f]; ok {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

func propertyNames(schema map[string]any) string {
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return ""
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	return strings.Join(names, " ")
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if len(s) > 180 {
		return s[:177] + "..."
	}
	return s
}

// FormatSignature renders a compact TypeScript-style signature for a tool.
func FormatSignature(e ToolEntry) string {
	if e.Signature != "" {
		return e.Signature
	}
	props, _ := e.InputSchema["properties"].(map[string]any)
	output := formatOutputType(e.OutputSchema)
	if len(props) == 0 {
		return fmt.Sprintf("last9.%s()%s", e.Name, output)
	}
	required := map[string]bool{}
	if reqList, ok := e.InputSchema["required"].([]any); ok {
		for _, r := range reqList {
			if s, ok := r.(string); ok {
				required[s] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, name := range names {
		propMap, _ := props[name].(map[string]any)
		opt := "?"
		if required[name] {
			opt = ""
		}
		parts = append(parts, fmt.Sprintf("%s%s: %s", name, opt, tsType(propMap)))
	}
	return fmt.Sprintf("last9.%s({ %s })%s", e.Name, strings.Join(parts, ", "), output)
}

func formatOutputType(schema map[string]any) string {
	if len(schema) == 0 {
		return ""
	}
	return " => " + tsType(schema)
}

func tsType(schema map[string]any) string {
	if schema == nil {
		return "any"
	}
	if enumVals, ok := schema["enum"].([]any); ok && len(enumVals) > 0 && len(enumVals) <= 8 {
		lits := make([]string, 0, len(enumVals))
		for _, v := range enumVals {
			b, err := json.Marshal(v)
			if err == nil {
				lits = append(lits, string(b))
			}
		}
		if len(lits) > 0 {
			return strings.Join(lits, " | ")
		}
	}
	t, _ := schema["type"].(string)
	if types, ok := schema["type"].([]any); ok {
		for _, candidate := range types {
			if candidate != "null" {
				t, _ = candidate.(string)
				break
			}
		}
	}
	switch t {
	case "string":
		return "string"
	case "integer", "number":
		return "number"
	case "boolean":
		return "boolean"
	case "array":
		items, _ := schema["items"].(map[string]any)
		return tsType(items) + "[]"
	case "object":
		props, _ := schema["properties"].(map[string]any)
		if len(props) == 0 {
			return "Record<string, any>"
		}
		required := map[string]bool{}
		if fields, ok := schema["required"].([]any); ok {
			for _, field := range fields {
				if name, ok := field.(string); ok {
					required[name] = true
				}
			}
		}
		names := make([]string, 0, len(props))
		for name := range props {
			names = append(names, name)
		}
		sort.Strings(names)
		fields := make([]string, 0, len(names))
		for _, name := range names {
			optional := "?"
			if required[name] {
				optional = ""
			}
			property, _ := props[name].(map[string]any)
			fields = append(fields, fmt.Sprintf("%s%s: %s", name, optional, tsType(property)))
		}
		return "{ " + strings.Join(fields, ", ") + " }"
	default:
		return "any"
	}
}
