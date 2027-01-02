package main

import (
	"strconv"
	"strings"
	"testing"

	"last9-mcp/internal/utils"
)

// lookbackMaxExemptTools serve lookback_minutes without stating MaxLookbackMinutes:
// each enforces a narrower cap of its own, or has eval-sensitive copy.
var lookbackMaxExemptTools = map[string]string{
	"get_alerts":                     "range 1-60",
	"get_databases":                  "maximum 10080",
	"get_rum_errors":                 "maximum 10080",
	"get_rum_network":                "maximum 10080",
	"get_rum_session":                "maximum 10080",
	"get_rum_summary":                "maximum 10080",
	"get_rum_vitals_breakdown":       "maximum 10080",
	"get_trace_attribute_deviations": "maximum 15",
	"list_rum_applications":          "maximum 10080",
	"prometheus_instant_query":       "eval-sensitive",
	"prometheus_label_values":        "eval-sensitive",
	"prometheus_labels":              "eval-sensitive",
	"prometheus_range_query":         "eval-sensitive",
	"search_rum_sessions":            "maximum 10080",
}

func TestServedLookbackDescriptionsStateMaximum(t *testing.T) {
	tools, _ := servedSurface(t)
	maxText := strconv.Itoa(utils.MaxLookbackMinutes)
	served := map[string]bool{}
	for _, tool := range tools {
		schema, _ := schemaAsAny(tool.InputSchema).(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		lookback, ok := props["lookback_minutes"].(map[string]any)
		if !ok {
			continue
		}
		served[tool.Name] = true
		desc, _ := lookback["description"].(string)
		// A supplied lookback is validated even when timestamps select the window.
		if strings.Contains(strings.ToLower(desc), "ignored") {
			t.Errorf("%s: lookback_minutes description %q says it is ignored, but it is always validated", tool.Name, desc)
		}
		if _, exempt := lookbackMaxExemptTools[tool.Name]; exempt {
			// A narrower cap is the only usable limit; also stating 366 days misleads.
			if strings.Contains(desc, maxText) {
				t.Errorf("%s: lookback_minutes description %q states %s, above its own cap", tool.Name, desc, maxText)
			}
			continue
		}
		if !strings.Contains(desc, maxText) {
			t.Errorf("%s: lookback_minutes description %q does not state the maximum %s", tool.Name, desc, maxText)
		}
	}
	for name := range lookbackMaxExemptTools {
		if !served[name] {
			t.Errorf("lookbackMaxExemptTools names %q, which serves no lookback_minutes", name)
		}
	}
}
