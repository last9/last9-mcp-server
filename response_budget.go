package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"last9-mcp/internal/utils"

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
		result, out, err := handler(utils.WithResponseBudget(ctx, maxBytes), req, in)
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

func enforceContentBudget(content []mcp.Content, maxBytes int, toolName string) []mcp.Content {
	updated := make([]mcp.Content, 0, len(content))
	remaining := maxBytes
	for _, item := range content {
		tc, ok := item.(*mcp.TextContent)
		if !ok {
			updated = append(updated, item)
			continue
		}
		if remaining <= 0 {
			continue
		}
		bounded := enforceTextBudget(tc.Text, textBudget{toolName: toolName, originalBytes: len(tc.Text), maxBytes: remaining})
		copyTC := *tc
		copyTC.Text = bounded
		updated = append(updated, &copyTC)
		remaining -= len(bounded)
	}
	return updated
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
			if len(kept) < len(items) {
				dropContinuationCursors(payload)
			}
			return payload
		})
		if ok {
			return bounded, true
		}
	}
	return truncateObjectStrings(obj, b)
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

// continuationKeys name cursors a handler computed from its full page; they
// point past the items the budget dropped, so following one would skip them.
var continuationKeys = []string{"next_cursor", "nextCursor"}

func dropContinuationCursors(payload map[string]any) {
	for _, k := range continuationKeys {
		delete(payload, k)
	}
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
