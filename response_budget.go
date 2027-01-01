package main

import (
	"context"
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
		bounded := enforceTextBudget(tc.Text, remaining, toolName)
		copyTC := *tc
		copyTC.Text = bounded
		updated = append(updated, &copyTC)
		remaining -= len(bounded)
	}
	return updated
}

func enforceTextBudget(text string, maxBytes int, toolName string) string {
	if len(text) <= maxBytes {
		return text
	}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "[") {
		if bounded, ok := truncateJSONArray(trimmed, len(text), maxBytes, toolName); ok {
			return bounded
		}
	}
	if strings.HasPrefix(trimmed, "{") {
		if bounded, ok := truncateJSONObject(trimmed, len(text), maxBytes, toolName); ok {
			return bounded
		}
	}
	return truncatePlainText(text, maxBytes, toolName)
}

func buildContinuationHint(toolName string, returned, total *int) string {
	if returned != nil && total != nil {
		return fmt.Sprintf("Showing %d of %d items from %s. Narrow filters, time range, or limit to inspect remaining data.", *returned, *total, toolName)
	}
	return fmt.Sprintf("Response from %s exceeded byte budget. Narrow filters, time range, or limit to inspect remaining data.", toolName)
}

func truncateJSONArray(raw string, originalBytes, maxBytes int, toolName string) (string, bool) {
	var items []any
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return "", false
	}
	total := len(items)
	prefixCount := sort.Search(total+1, func(n int) bool {
		if n == 0 {
			return false
		}
		candidate, ok := marshalArrayWithMeta(items[:n], total, originalBytes, maxBytes, toolName)
		return !ok || len(candidate) > maxBytes
	}) - 1
	if prefixCount < 0 {
		prefixCount = 0
	}
	if bounded, ok := marshalArrayWithMeta(items[:prefixCount], total, originalBytes, maxBytes, toolName); ok && len(bounded) <= maxBytes {
		return bounded, true
	}
	return "", false
}

func marshalArrayWithMeta(items []any, total, originalBytes, maxBytes int, toolName string) (string, bool) {
	returned := len(items)
	payload := map[string]any{
		"items": items,
		"_truncation": TruncationMetadata{
			Truncated:        true,
			OriginalBytes:    originalBytes,
			ReturnedBytes:    0,
			MaxBytes:         maxBytes,
			ItemsReturned:    &returned,
			ItemsTotal:       &total,
			ContinuationHint: buildContinuationHint(toolName, &returned, &total),
		},
	}
	return finalizeBudgetJSON(payload, maxBytes)
}

func truncateJSONObject(raw string, originalBytes, maxBytes int, toolName string) (string, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return "", false
	}
	arrayKey, arrayItems := largestArrayField(obj)
	if arrayKey != "" {
		total := len(arrayItems)
		prefixCount := sort.Search(total+1, func(n int) bool {
			if n == 0 {
				return false
			}
			candidate, ok := marshalObjectWithArrayMeta(obj, arrayKey, arrayItems[:n], total, originalBytes, maxBytes, toolName)
			return !ok || len(candidate) > maxBytes
		}) - 1
		if prefixCount < 0 {
			prefixCount = 0
		}
		if bounded, ok := marshalObjectWithArrayMeta(obj, arrayKey, arrayItems[:prefixCount], total, originalBytes, maxBytes, toolName); ok && len(bounded) <= maxBytes {
			return bounded, true
		}
	}
	return truncateObjectStrings(obj, originalBytes, maxBytes, toolName)
}

func largestArrayField(obj map[string]any) (string, []any) {
	bestKey := ""
	var bestItems []any
	for k, v := range obj {
		if k == "_truncation" {
			continue
		}
		arr, ok := v.([]any)
		if ok && len(arr) > len(bestItems) {
			bestKey = k
			bestItems = arr
		}
	}
	return bestKey, bestItems
}

func marshalObjectWithArrayMeta(obj map[string]any, arrayKey string, items []any, total, originalBytes, maxBytes int, toolName string) (string, bool) {
	cloned := make(map[string]any, len(obj)+1)
	for k, v := range obj {
		cloned[k] = v
	}
	cloned[arrayKey] = items
	returned := len(items)
	cloned["_truncation"] = TruncationMetadata{
		Truncated:        true,
		OriginalBytes:    originalBytes,
		ReturnedBytes:    0,
		MaxBytes:         maxBytes,
		ItemsReturned:    &returned,
		ItemsTotal:       &total,
		ContinuationHint: buildContinuationHint(toolName, &returned, &total),
	}
	return finalizeBudgetJSON(cloned, maxBytes)
}

func truncateObjectStrings(obj map[string]any, originalBytes, maxBytes int, toolName string) (string, bool) {
	cloned := make(map[string]any, len(obj)+1)
	for k, v := range obj {
		cloned[k] = v
	}
	cloned["_truncation"] = TruncationMetadata{
		Truncated:        true,
		OriginalBytes:    originalBytes,
		ReturnedBytes:    0,
		MaxBytes:         maxBytes,
		ContinuationHint: buildContinuationHint(toolName, nil, nil),
	}
	for range 8 {
		candidate, ok := finalizeBudgetJSON(cloned, maxBytes)
		if ok && len(candidate) <= maxBytes {
			return candidate, true
		}
		longestKey, longestVal := longestStringField(cloned)
		if longestKey == "" || len(longestVal) <= 32 {
			break
		}
		cloned[longestKey] = trimUTF8Bytes(longestVal, len(longestVal)/2)
	}
	return "", false
}

func longestStringField(obj map[string]any) (string, string) {
	bestKey := ""
	bestVal := ""
	for k, v := range obj {
		if k == "_truncation" {
			continue
		}
		if s, ok := v.(string); ok && len(s) > len(bestVal) {
			bestKey = k
			bestVal = s
		}
	}
	return bestKey, bestVal
}

func finalizeBudgetJSON(payload map[string]any, maxBytes int) (string, bool) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", false
	}
	if meta, ok := payload["_truncation"].(TruncationMetadata); ok {
		meta.ReturnedBytes = len(raw)
		payload["_truncation"] = meta
		raw, err = json.Marshal(payload)
		if err != nil {
			return "", false
		}
	}
	return string(raw), len(raw) <= maxBytes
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
