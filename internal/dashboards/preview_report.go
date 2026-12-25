package dashboards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

var (
	resolvedDashboardSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
		return compilePreviewSchema(sharedDashboardSchema())
	})
	resolvedPanelSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
		return compilePreviewSchema(sharedPanelSchema())
	})
)

const (
	previewSampleBytes = 1024
	previewResultBytes = 256 << 10
)

func previewPanels(ctx context.Context, exec *validateExecutor, parsed *validatedDashboardArgs) (map[string]any, error) {
	definitionErr := validateDashboardVariables(parsed.definition)
	if definitionErr != nil {
		return invalidPreviewReport(parsed, definitionErr), nil
	}
	executor := *exec
	executor.preview = true
	report := runValidateDashboard(ctx, &executor, parsed)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if report["success"] != true {
		return nil, fmt.Errorf("dashboard validation failed: %v", report["detail"])
	}
	panels := asAnySlice(report["panels"])
	for index, raw := range panels {
		panel := raw.(map[string]any)
		panel["status"] = previewPanelStatus(panel)
		definition := asAnySlice(parsed.definition["panels"])[index]
		panelDefinition, _ := definition.(map[string]any)
		if err := errors.Join(validatePreviewPanel(definition), checkQueriesQueryTypes(panelDefinition["queries"])); err != nil {
			panel["status"] = "error"
			panel["definition_error"] = err.Error()
		}
	}
	validation := report["summary"].(map[string]any)
	validation["definition_error"] = nil
	if err := errors.Join(validatePreviewDashboard(parsed.definition), checkDashboardQueryTypes(parsed.definition)); err != nil {
		validation["overall"] = "fail"
		validation["definition_error"] = err.Error()
	}
	return map[string]any{
		"validation": validation, "panels": panels, "window": report["window"],
		"saved": false,
		"note":  "Client-side preview only. No dashboard is saved. Unsupported query types are panel errors. Backend validation, assigned IDs, defaults and concurrent edits may change the saved result.",
	}, nil
}

func invalidPreviewReport(parsed *validatedDashboardArgs, definitionErr error) map[string]any {
	panels := asAnySlice(parsed.definition["panels"])
	panelReports := make([]any, 0, len(panels))
	for range panels {
		panelReports = append(panelReports, map[string]any{"status": "error", "definition_error": definitionErr.Error(), "targets": []any{}})
	}
	return map[string]any{
		"validation": map[string]any{"overall": "fail", "definition_error": definitionErr.Error()},
		"panels":     panelReports,
		"window":     parsed.window,
		"saved":      false,
		"note":       "Client-side preview only. No dashboard is saved. Unsupported query types are panel errors. Backend validation, assigned IDs, defaults and concurrent edits may change the saved result.",
	}
}

func previewPanelStatus(panel map[string]any) string {
	if panel["classification"] == "no_query" {
		return "ok"
	}
	status := "empty"
	targets := asAnySlice(panel["targets"])
	if len(targets) == 0 {
		return "error"
	}
	for _, raw := range targets {
		target, ok := raw.(map[string]any)
		if !ok {
			return "error"
		}
		switch target["status"] {
		case "valid_with_data":
			status = "ok"
		case "valid_no_data":
		default:
			return "error"
		}
	}
	return status
}

func boundPreviewEvidence(target map[string]any) {
	evidence, ok := target["evidence"].(map[string]any)
	if !ok {
		return
	}
	samples := asAnySlice(evidence["samples"])
	kept := make([]any, 0, len(samples))
	remaining := previewSampleBytes - 2
	for _, sample := range samples {
		raw, err := json.Marshal(sample)
		size := len(raw)
		if len(kept) > 0 {
			size++
		}
		if err != nil || size > remaining {
			break
		}
		kept = append(kept, sample)
		remaining -= size
	}
	if len(kept) < len(samples) {
		evidence["samples"] = kept
		evidence["sample_count"] = len(kept)
		evidence["truncated"] = true
		evidence["note"] = "Samples omitted to fit the 1024-byte per-target budget."
	}
}

func previewResult(report map[string]any) ([]byte, error) {
	raw, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	if len(raw) > previewResultBytes {
		return nil, fmt.Errorf("preview exceeds %d bytes; use a smaller dashboard or shorter queries and variable values", previewResultBytes)
	}
	return raw, nil
}

func compilePreviewSchema(definition map[string]any) (*jsonschema.Resolved, error) {
	raw, err := json.Marshal(definition)
	if err != nil {
		return nil, err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(nil)
}

func validatePreviewDashboard(value any) error {
	resolved, err := resolvedDashboardSchema()
	if err != nil {
		return err
	}
	if dashboard, ok := value.(map[string]any); ok {
		value = normalizedDashboardForPreview(dashboard)
	}
	return resolved.Validate(value)
}

func validatePreviewPanel(value any) error {
	resolved, err := resolvedPanelSchema()
	if err != nil {
		return err
	}
	if panel, ok := value.(map[string]any); ok {
		value = normalizedPanelForPreview(panel)
	}
	return resolved.Validate(value)
}

func normalizedDashboardForPreview(dashboard map[string]any) map[string]any {
	if panels, set := dashboard["panels"]; set && panels == nil {
		out := maps.Clone(dashboard)
		out["panels"] = []any{}
		return out
	}
	panels, _ := dashboard["panels"].([]any)
	var outPanels []any
	for i, raw := range panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		norm, changed := normalizedPanelCopy(panel)
		if !changed {
			continue
		}
		if outPanels == nil {
			outPanels = make([]any, len(panels))
			copy(outPanels, panels)
		}
		outPanels[i] = norm
	}
	if outPanels != nil {
		out := maps.Clone(dashboard)
		out["panels"] = outPanels
		return out
	}
	return dashboard
}

func normalizedPanelForPreview(panel map[string]any) map[string]any {
	norm, _ := normalizedPanelCopy(panel)
	return norm
}

func normalizedPanelCopy(panel map[string]any) (map[string]any, bool) {
	var out map[string]any
	clonePanel := func() map[string]any {
		if out == nil {
			out = maps.Clone(panel)
		}
		return out
	}
	if layout, set := panel["layout"]; set && layout == nil {
		delete(clonePanel(), "layout")
	}
	if queries, set := panel["queries"]; set && queries == nil {
		clonePanel()["queries"] = []any{}
	}
	if viz, ok := panel["visualization"].(map[string]any); ok {
		if logsCfg, ok := viz["logs_config"].(map[string]any); ok && logsCfg["sort_order"] == "" {
			newLogsCfg := maps.Clone(logsCfg)
			newLogsCfg["sort_order"] = "desc"
			newViz := maps.Clone(viz)
			newViz["logs_config"] = newLogsCfg
			clonePanel()["visualization"] = newViz
		}
	}
	if queries, ok := panel["queries"].([]any); ok {
		var outQueries []any
		for i, raw := range queries {
			query, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			legend, ok := query["legend"].(map[string]any)
			if !ok || legend["type"] != "" {
				continue
			}
			newLegend := maps.Clone(legend)
			newLegend["type"] = "auto"
			newQuery := maps.Clone(query)
			newQuery["legend"] = newLegend
			if outQueries == nil {
				outQueries = make([]any, len(queries))
				copy(outQueries, queries)
			}
			outQueries[i] = newQuery
		}
		if outQueries != nil {
			clonePanel()["queries"] = outQueries
		}
	}
	if out != nil {
		return out, true
	}
	return panel, false
}
