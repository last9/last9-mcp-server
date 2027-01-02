package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultMaxToolResponseBytes = 128 * 1024
	maxToolResponseBytesEnv     = "LAST9_MCP_MAX_RESPONSE_BYTES"
	truncationKey               = "_truncation"
)

// TruncationMetadata describes server-side response budget enforcement.
type TruncationMetadata struct {
	Truncated        bool   `json:"truncated"`
	OriginalBytes    int    `json:"original_bytes"`
	ReturnedBytes    int    `json:"returned_bytes"`
	MaxBytes         int    `json:"max_bytes"`
	ItemsReturned    *int   `json:"items_returned,omitempty"`
	ItemsTotal       *int   `json:"items_total,omitempty"`
	ContinuationHint string `json:"continuation_hint"`
}

type textBudget struct {
	toolName      string
	originalBytes int
	maxBytes      int
}

func resolvedMaxToolResponseBytes() int {
	raw := strings.TrimSpace(os.Getenv(maxToolResponseBytesEnv))
	if raw == "" {
		return defaultMaxToolResponseBytes
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed <= 0 {
		return defaultMaxToolResponseBytes
	}
	return parsed
}

func withResponseBudget[In, Out any](toolName string, maxBytes int, handler mcp.ToolHandlerFor[In, Out]) mcp.ToolHandlerFor[In, Out] {
	if maxBytes <= 0 {
		maxBytes = defaultMaxToolResponseBytes
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		result, out, err := handler(ctx, req, in)
		if err != nil || result == nil || result.IsError {
			return result, out, err
		}
		if textBytes(result.Content) <= maxBytes {
			return result, out, nil
		}
		cloned := *result
		cloned.Content = enforceContentBudget(result.Content, maxBytes, toolName)
		return &cloned, out, nil
	}
}

func textBytes(content []mcp.Content) int {
	total := 0
	for _, item := range content {
		if tc, ok := item.(*mcp.TextContent); ok {
			total += len(tc.Text)
		}
	}
	return total
}

// enforceContentBudget reserves space for trailing context blocks (e.g. retry notes) before capping the primary block.
func enforceContentBudget(content []mcp.Content, maxBytes int, toolName string) []mcp.Content {
	var textIndices []int
	for i, item := range content {
		if _, ok := item.(*mcp.TextContent); ok {
			textIndices = append(textIndices, i)
		}
	}
	updated := append([]mcp.Content(nil), content...)
	if len(textIndices) == 0 {
		return updated
	}
	trailingBytes := 0
	for _, idx := range textIndices[1:] {
		trailingBytes += len(content[idx].(*mcp.TextContent).Text)
	}
	reserved := min(trailingBytes, maxBytes/2)
	firstBudget := max(1, maxBytes-reserved)
	remaining := maxBytes
	for pos, idx := range textIndices {
		tc := content[idx].(*mcp.TextContent)
		budget := remaining
		if pos == 0 && len(textIndices) > 1 {
			budget = firstBudget
		}
		if budget <= 0 {
			updated[idx] = nil
			continue
		}
		bounded := enforceTextBudget(tc.Text, textBudget{toolName: toolName, originalBytes: len(tc.Text), maxBytes: budget})
		copyTC := *tc
		copyTC.Text = bounded
		updated[idx] = &copyTC
		remaining -= len(bounded)
	}
	compacted := make([]mcp.Content, 0, len(updated))
	for _, item := range updated {
		if item != nil {
			compacted = append(compacted, item)
		}
	}
	return compacted
}

func enforceTextBudget(text string, b textBudget) string {
	if len(text) <= b.maxBytes {
		return text
	}
	trimmed := []byte(strings.TrimSpace(text))
	if bytes.HasPrefix(trimmed, []byte("[")) {
		if bounded, ok := truncateJSONArray(trimmed, b); ok {
			return bounded
		}
	}
	if bytes.HasPrefix(trimmed, []byte("{")) {
		if bounded, ok := truncateJSONObject(trimmed, b); ok {
			return bounded
		}
	}
	return truncatePlainText(text, b.maxBytes, b.toolName)
}

func (b textBudget) metadata(returned, total *int) TruncationMetadata {
	hint := fmt.Sprintf("Response from %s exceeded byte budget. Narrow filters, time range, or limit to inspect remaining data.", b.toolName)
	if returned != nil && total != nil {
		hint = fmt.Sprintf("Showing %d of %d items from %s. Narrow filters, time range, or limit to inspect remaining data.", *returned, *total, b.toolName)
	}
	return TruncationMetadata{
		Truncated:        true,
		OriginalBytes:    b.originalBytes,
		MaxBytes:         b.maxBytes,
		ItemsReturned:    returned,
		ItemsTotal:       total,
		ContinuationHint: hint,
	}
}

// Items stay json.RawMessage so kept values reach the client byte-for-byte:
// decoding into any would round int64 timestamps and IDs through float64.
func truncateJSONArray(raw []byte, b textBudget) (string, bool) {
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return "", false
	}
	return longestFittingPrefix(items, b, func(kept []json.RawMessage, meta TruncationMetadata) map[string]any {
		return map[string]any{"items": kept, truncationKey: meta}
	})
}

func truncateJSONObject(raw []byte, b textBudget) (string, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", false
	}
	if key, items := largestArrayField(obj); key != "" {
		bounded, ok := longestFittingPrefix(items, b, func(kept []json.RawMessage, meta TruncationMetadata) map[string]any {
			payload := objectPayload(obj, meta)
			payload[key] = kept
			if dropped := len(items) - len(kept); dropped > 0 {
				adjustCursorForDroppedRawItems(payload, dropped)
			}
			return payload
		})
		if ok {
			return bounded, true
		}
	}
	if bounded, ok := truncateObjectStrings(obj, b); ok {
		return bounded, true
	}
	if bounded, ok := truncateNestedJSON(raw, b); ok {
		return bounded, true
	}
	return minimalJSONTruncationEnvelope(b)
}

// adjustCursorForDroppedRawItems shifts a base64 RawURLEncoding "<offset>:<key>" next_cursor backward when items are trimmed.
func adjustCursorForDroppedRawItems(payload map[string]any, dropped int) {
	rawCursor, ok := payload["next_cursor"].(json.RawMessage)
	if !ok || dropped <= 0 {
		return
	}
	var cursor string
	if err := json.Unmarshal(rawCursor, &cursor); err != nil || cursor == "" {
		return
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return
	}
	offsetText, key, hasSep := strings.Cut(string(decoded), ":")
	offset, err := strconv.Atoi(offsetText)
	if !hasSep || err != nil {
		return
	}
	newOffset := offset - dropped
	if newOffset <= 0 {
		delete(payload, "next_cursor")
		return
	}
	payload["next_cursor"] = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(newOffset) + ":" + key))
}

func truncateNestedJSON(raw []byte, b textBudget) (string, bool) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", false
	}
	limits := []struct {
		maxStr   int
		maxSlice int
	}{
		{16384, 50},
		{4096, 20},
		{1024, 10},
		{256, 5},
		{64, 2},
	}
	for _, lim := range limits {
		pruned := pruneJSONValue(obj, lim.maxStr, lim.maxSlice).(map[string]any)
		pruned[truncationKey] = b.metadata(nil, nil)
		if candidate, ok := finalizeBudgetJSON(pruned, b.maxBytes); ok {
			return candidate, true
		}
	}
	return "", false
}

func pruneJSONValue(v any, maxStr, maxSlice int) any {
	switch val := v.(type) {
	case string:
		if len(val) <= maxStr {
			return val
		}
		return trimUTF8Bytes(val, maxStr)
	case []any:
		limit := min(len(val), maxSlice)
		out := make([]any, limit)
		for i := range limit {
			out[i] = pruneJSONValue(val[i], maxStr, maxSlice)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if k == truncationKey {
				continue
			}
			out[k] = pruneJSONValue(item, maxStr, maxSlice)
		}
		return out
	default:
		return v
	}
}

func minimalJSONTruncationEnvelope(b textBudget) (string, bool) {
	return finalizeBudgetJSON(map[string]any{truncationKey: b.metadata(nil, nil)}, b.maxBytes)
}

func longestFittingPrefix(items []json.RawMessage, b textBudget, build func([]json.RawMessage, TruncationMetadata) map[string]any) (string, bool) {
	total := len(items)
	render := func(n int) (string, bool) {
		returned := n
		return finalizeBudgetJSON(build(items[:n], b.metadata(&returned, &total)), b.maxBytes)
	}
	n := sort.Search(total+1, func(n int) bool {
		_, ok := render(n)
		return !ok
	}) - 1
	if n < 0 {
		return "", false
	}
	return render(n)
}

func objectPayload(obj map[string]json.RawMessage, meta TruncationMetadata) map[string]any {
	payload := make(map[string]any, len(obj)+1)
	for k, v := range obj {
		payload[k] = v
	}
	payload[truncationKey] = meta
	return payload
}

func largestArrayField(obj map[string]json.RawMessage) (string, []json.RawMessage) {
	bestKey := ""
	var bestItems []json.RawMessage
	for k, v := range obj {
		if k == truncationKey || !bytes.HasPrefix(bytes.TrimSpace(v), []byte("[")) {
			continue
		}
		var arr []json.RawMessage
		if json.Unmarshal(v, &arr) == nil && len(arr) > len(bestItems) {
			bestKey = k
			bestItems = arr
		}
	}
	return bestKey, bestItems
}

func truncateObjectStrings(obj map[string]json.RawMessage, b textBudget) (string, bool) {
	payload := objectPayload(obj, b.metadata(nil, nil))
	strs := stringFields(obj)
	for range 8 {
		for k, s := range strs {
			payload[k] = s
		}
		candidate, ok := finalizeBudgetJSON(payload, b.maxBytes)
		if ok {
			return candidate, true
		}
		longestKey := longestStringField(strs)
		if longestKey == "" || len(strs[longestKey]) <= 32 {
			break
		}
		strs[longestKey] = trimUTF8Bytes(strs[longestKey], len(strs[longestKey])/2)
	}
	return "", false
}

func stringFields(obj map[string]json.RawMessage) map[string]string {
	strs := make(map[string]string)
	for k, v := range obj {
		var s string
		if k != truncationKey && json.Unmarshal(v, &s) == nil {
			strs[k] = s
		}
	}
	return strs
}

func longestStringField(strs map[string]string) string {
	bestKey := ""
	for k, s := range strs {
		if len(s) > len(strs[bestKey]) {
			bestKey = k
		}
	}
	return bestKey
}

// returned_bytes counts its own digits, so re-encode until the length settles.
func finalizeBudgetJSON(payload map[string]any, maxBytes int) (string, bool) {
	meta, _ := payload[truncationKey].(TruncationMetadata)
	for range 4 {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(payload); err != nil {
			return "", false
		}
		raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		if meta.ReturnedBytes == len(raw) {
			return string(raw), len(raw) <= maxBytes
		}
		meta.ReturnedBytes = len(raw)
		payload[truncationKey] = meta
	}
	return "", false
}

func truncatePlainText(text string, maxBytes int, toolName string) string {
	notice := fmt.Sprintf("\n[TRUNCATED: response from %s exceeded %d byte budget (original %d bytes). Narrow filters, time range, or limit to inspect remaining data.]", toolName, maxBytes, len(text))
	if maxBytes <= len(notice) {
		return trimUTF8Bytes(text, maxBytes)
	}
	return trimUTF8Bytes(text, maxBytes-len(notice)) + notice
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
