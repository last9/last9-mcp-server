package dashboards

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/utils"
)

func validateID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("id is required")
	}
	return nil
}

func validateDashboardRequest(dashboard json.RawMessage) error {
	if err := validateJSONObject("dashboard", dashboard, true); err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(dashboard, &doc); err != nil {
		return fmt.Errorf("dashboard must be valid JSON: %w", err)
	}
	return errors.Join(validateDashboardDefinition(doc), checkDashboardPanelRules(doc))
}

func validateDashboardDefinition(doc map[string]any) error {
	return errors.Join(checkDashboardQueryTypes(doc), validateDashboardVariables(doc))
}

func validateMetadata(metadata json.RawMessage) error {
	if len(metadata) > 0 && !json.Valid(metadata) {
		return errors.New("metadata must be valid JSON")
	}
	return nil
}

func marshalDashboardRequest(req DashboardRequest) ([]byte, error) {
	if len(req.Dashboard) > 0 {
		dashboard, err := defaultPanelVersions(req.Dashboard)
		if err != nil {
			return nil, err
		}
		req.Dashboard = dashboard
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	return payload, nil
}

// defaultPanelVersions defaults every non-section panel to version 1 so the
// create API accepts it. Section panels carry no panel version.
func defaultPanelVersions(dashboard json.RawMessage) (json.RawMessage, error) {
	var doc map[string]any
	if err := json.Unmarshal(dashboard, &doc); err != nil {
		return nil, fmt.Errorf("dashboard must be valid JSON: %w", err)
	}
	panels, _ := doc["panels"].([]any)
	changed := false
	for _, raw := range panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if isSectionPanel(panel) {
			continue
		}
		if v, _ := panel["version"].(float64); v == 0 {
			panel["version"] = 1
			changed = true
		}
	}
	if !changed {
		return dashboard, nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal dashboard: %w", err)
	}
	return out, nil
}

func isSectionPanel(panel map[string]any) bool {
	viz, ok := panel["visualization"].(map[string]any)
	if !ok {
		return false
	}
	t, _ := viz["type"].(string)
	return t == "section"
}

func mapStatusAPIError(err error, forbiddenMsg, notFoundMsg string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	var upstream *utils.UpstreamHTTPError
	status := 0
	if errors.As(err, &upstream) {
		status = upstream.StatusCode
	}
	switch {
	case status == http.StatusForbidden || strings.Contains(msg, "status 403"):
		return fmt.Errorf("%s: %w", forbiddenMsg, err)
	case status == http.StatusNotFound || strings.Contains(msg, "status 404"):
		return fmt.Errorf("%s: %w", notFoundMsg, err)
	default:
		return err
	}
}

const dashboardForbiddenMsg = "not permitted to access or modify dashboard"

func mapDashboardAPIError(err error) error {
	return mapStatusAPIError(err, dashboardForbiddenMsg, "dashboard not found")
}

// mapDashboardFetchError names the id on 404 because the shared upstream
// advice ("capability may be unavailable") misleads for a bad dashboard id.
// A 403 is the caller's permission: built-in and locked dashboards stay readable.
func mapDashboardFetchError(id string, err error) error {
	notFound := fmt.Sprintf("dashboard %q not found; list_dashboards lists dashboard ids", id)
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		return errors.New(notFound)
	}
	return mapStatusAPIError(err, dashboardForbiddenMsg, notFound)
}

func mapSnapshotAPIError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	// Preserve upstream "dashboard not found" from create/list when dashboard_id is bad.
	if strings.Contains(msg, "status 404") && strings.Contains(strings.ToLower(msg), "dashboard not found") {
		return fmt.Errorf("dashboard not found: %w", err)
	}
	return mapStatusAPIError(err,
		"not permitted to access dashboard snapshots",
		"dashboard snapshot not found",
	)
}

// requireDashboardInResponse refuses a write's 2xx body that carries no dashboard object:
// the write may have landed, so the agent must check it before retrying.
func requireDashboardInResponse(body []byte) error {
	var resp struct {
		Dashboard json.RawMessage `json:"dashboard"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return utils.MarkUnusableWriteResponse(fmt.Errorf("invalid dashboard API response: %w", err))
	}
	if !strings.HasPrefix(string(resp.Dashboard), "{") {
		return utils.MarkUnusableWriteResponse(errors.New("dashboard API response has no dashboard"))
	}
	return nil
}

func dashboardIDFromResponse(body []byte) string {
	var resp struct {
		Dashboard struct {
			ID string `json:"id"`
		} `json:"dashboard"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	return resp.Dashboard.ID
}

func snapshotIDFromResponse(body []byte) string {
	var resp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	return resp.ID
}

func validateJSONObject(field string, raw json.RawMessage, required bool) error {
	if len(raw) == 0 {
		if required {
			return fmt.Errorf("%s is required", field)
		}
		return nil
	}
	if !json.Valid(raw) {
		return fmt.Errorf("%s must be valid JSON", field)
	}
	trimmed := bytes.TrimSpace(raw)
	if (len(trimmed) == 4 && string(trimmed) == "null") || (len(trimmed) > 0 && trimmed[0] != '{') {
		return fmt.Errorf("%s must be a JSON object", field)
	}
	return nil
}
