package dashboards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	normDash := normalizePreviewDashboard(parsed.definition)
	definitionErr := validateDashboardVariables(normDash)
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
		var schemaErr, typeErr error
		if panelDefinition != nil {
			normPanel := normalizePreviewPanel(panelDefinition)
			schemaErr = validateNormalizedPreviewPanel(normPanel)
			typeErr = checkQueriesQueryTypes(normPanel["queries"])
		} else {
			schemaErr = validatePreviewPanel(definition)
			typeErr = checkQueriesQueryTypes(nil)
		}
		if err := errors.Join(schemaErr, typeErr); err != nil {
			panel["status"] = "error"
			panel["definition_error"] = err.Error()
		}
	}
	validation := report["summary"].(map[string]any)
	validation["definition_error"] = nil
	if err := errors.Join(validateNormalizedPreviewDashboard(normDash), checkDashboardQueryTypes(normDash)); err != nil {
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
	if dashboard, ok := value.(map[string]any); ok {
		return validateNormalizedPreviewDashboard(normalizePreviewDashboard(dashboard))
	}
	return validateNormalizedPreviewDashboard(value)
}

func validateNormalizedPreviewDashboard(value any) error {
	resolved, err := resolvedDashboardSchema()
	if err != nil {
		return err
	}
	return resolved.Validate(value)
}

func validatePreviewPanel(value any) error {
	if panel, ok := value.(map[string]any); ok {
		return validateNormalizedPreviewPanel(normalizePreviewPanel(panel))
	}
	return validateNormalizedPreviewPanel(value)
}

func validateNormalizedPreviewPanel(value any) error {
	resolved, err := resolvedPanelSchema()
	if err != nil {
		return err
	}
	return resolved.Validate(value)
}

func normalizePreviewDashboard(dashboard map[string]any) map[string]any {
	cloned := cloneJSONMap(dashboard)
	normalizeDashboardShape(cloned)
	return cloned
}

func normalizePreviewPanel(panel map[string]any) map[string]any {
	cloned := cloneJSONMap(panel)
	normalizeDashboardShape(map[string]any{"panels": []any{cloned}})
	return cloned
}

func cloneJSONMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneJSONValue(v)
	}
	return out
}

func cloneJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneJSONMap(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneJSONValue(item)
		}
		return out
	default:
		return v
	}
}
