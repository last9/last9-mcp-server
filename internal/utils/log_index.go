package utils

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
)

const (
	logIndexPhysicalPrefix      = "physical_index:"
	logIndexRehydrationPrefix   = "rehydration_index:"
	logIndexPhysicalIDPrefix    = "physical:"
	logIndexRehydrationIDPrefix = "rehydration:"
)

var errLogsSettingsNotFound = errors.New("logs settings not found")

type logIndexKind string

const (
	logIndexKindPhysical    logIndexKind = "physical"
	logIndexKindRehydration logIndexKind = "rehydration"
)

type parsedLogIndex struct {
	kind        logIndexKind
	name        string
	value       string
	resolveByID bool
	idPrefix    bool
}

// ResolvedLogIndex holds the API query parameter and optional UI deep-link
// parameter for a log index.
type ResolvedLogIndex struct {
	QueryParam     string
	DashboardParam string
}

type physicalIndexSetting struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type rehydrationIndexSetting struct {
	ID        string `json:"id"`
	BlockName string `json:"block_name"`
	Status    string `json:"status"`
}

func NormalizeLogIndex(index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}

	parsed, err := parseLogIndex(index)
	if err != nil {
		return "", err
	}

	return parsed.value, nil
}

// ValidateLogIndexInput checks log index syntax without making upstream calls.
func ValidateLogIndexInput(index string) error {
	_, err := parseLogIndexInput(index)
	return err
}

// ResolveLogIndex validates a log index and resolves UI IDs or UUIDs into the
// physical_index:<name> or rehydration_index:<block_name> selector expected by
// the logs APIs.
func ResolveLogIndex(ctx context.Context, client *http.Client, cfg models.Config, index string) (ResolvedLogIndex, error) {
	parsed, err := parseLogIndexInput(index)
	if err != nil {
		return ResolvedLogIndex{}, err
	}
	if parsed.kind == "" {
		return ResolvedLogIndex{}, nil
	}
	if !parsed.resolveByID {
		return ResolvedLogIndex{QueryParam: parsed.value}, nil
	}

	switch parsed.kind {
	case logIndexKindRehydration:
		return resolveRehydrationIndex(ctx, client, cfg, parsed)
	case logIndexKindPhysical:
		return resolvePhysicalIndex(ctx, client, cfg, parsed)
	default:
		return ResolvedLogIndex{}, fmt.Errorf("unsupported log index kind %q", parsed.kind)
	}
}

func ResolveLogIndexDashboardParam(ctx context.Context, client *http.Client, cfg models.Config, index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}

	parsed, err := parseLogIndex(index)
	if err != nil {
		return "", err
	}

	switch parsed.kind {
	case logIndexKindPhysical:
		id, err := fetchPhysicalIndexID(ctx, client, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return logIndexPhysicalIDPrefix + id, nil
	case logIndexKindRehydration:
		id, err := fetchRehydrationIndexID(ctx, client, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return logIndexRehydrationIDPrefix + id, nil
	default:
		return "", fmt.Errorf("unsupported log index kind %q", parsed.kind)
	}
}

func parseLogIndex(index string) (parsedLogIndex, error) {
	trimmed := strings.TrimSpace(index)
	switch {
	case strings.HasPrefix(trimmed, logIndexPhysicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexPhysicalPrefix))
		if name == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a physical index name after %q", logIndexPhysicalPrefix)
		}
		return parsedLogIndex{
			kind:  logIndexKindPhysical,
			name:  name,
			value: logIndexPhysicalPrefix + name,
		}, nil
	case strings.HasPrefix(trimmed, logIndexRehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexRehydrationPrefix))
		if name == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a rehydration block name after %q", logIndexRehydrationPrefix)
		}
		return parsedLogIndex{
			kind:  logIndexKindRehydration,
			name:  name,
			value: logIndexRehydrationPrefix + name,
		}, nil
	default:
		return parsedLogIndex{}, fmt.Errorf("index must use physical_index:<name> or rehydration_index:<block_name>")
	}
}

func parseLogIndexInput(index string) (parsedLogIndex, error) {
	trimmed := strings.TrimSpace(index)
	if trimmed == "" {
		return parsedLogIndex{}, nil
	}

	switch {
	case strings.HasPrefix(trimmed, logIndexPhysicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexPhysicalPrefix))
		if name == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a physical index name after %q", logIndexPhysicalPrefix)
		}
		return parsedLogIndex{
			kind:        logIndexKindPhysical,
			name:        name,
			value:       logIndexPhysicalPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, logIndexRehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexRehydrationPrefix))
		if name == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a rehydration block name after %q", logIndexRehydrationPrefix)
		}
		return parsedLogIndex{
			kind:        logIndexKindRehydration,
			name:        name,
			value:       logIndexRehydrationPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, logIndexPhysicalIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexPhysicalIDPrefix))
		if id == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a physical index id after %q", logIndexPhysicalIDPrefix)
		}
		return parsedLogIndex{
			kind:        logIndexKindPhysical,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	case strings.HasPrefix(trimmed, logIndexRehydrationIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexRehydrationIDPrefix))
		if id == "" {
			return parsedLogIndex{}, fmt.Errorf("index must include a rehydration index id after %q", logIndexRehydrationIDPrefix)
		}
		return parsedLogIndex{
			kind:        logIndexKindRehydration,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	default:
		return parsedLogIndex{}, fmt.Errorf("index must use physical_index:<name>, rehydration_index:<block_name>, physical:<id>, or rehydration:<id>")
	}
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

func resolveRehydrationIndex(ctx context.Context, client *http.Client, cfg models.Config, parsed parsedLogIndex) (ResolvedLogIndex, error) {
	items, err := fetchRehydrationIndexes(ctx, client, cfg)
	if err != nil && !errors.Is(err, errLogsSettingsNotFound) {
		return ResolvedLogIndex{}, err
	}

	matched := findRehydrationIndex(items, parsed)
	if matched == nil {
		return ResolvedLogIndex{}, fmt.Errorf("rehydration index %q not found in region %q", parsed.name, cfg.Region)
	}
	if matched.Status != "" && !strings.EqualFold(matched.Status, "success") {
		if block := strings.TrimSpace(matched.BlockName); block != "" {
			return ResolvedLogIndex{}, fmt.Errorf("rehydration index %q (%s) is not queryable (status: %s)", parsed.name, block, matched.Status)
		}
		return ResolvedLogIndex{}, fmt.Errorf("rehydration index %q is not queryable (status: %s)", parsed.name, matched.Status)
	}

	blockName := strings.TrimSpace(matched.BlockName)
	if blockName == "" {
		return ResolvedLogIndex{}, fmt.Errorf("rehydration index %q was returned without a block_name", parsed.name)
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = logIndexRehydrationIDPrefix + matched.ID
	}
	return ResolvedLogIndex{
		QueryParam:     logIndexRehydrationPrefix + blockName,
		DashboardParam: dashboardParam,
	}, nil
}

func findRehydrationIndex(items []rehydrationIndexSetting, parsed parsedLogIndex) *rehydrationIndexSetting {
	for i := range items {
		if strings.EqualFold(items[i].ID, parsed.name) {
			return &items[i]
		}
	}
	if !parsed.idPrefix {
		return nil
	}
	var fallback *rehydrationIndexSetting
	for i := range items {
		if items[i].BlockName != parsed.name {
			continue
		}
		if items[i].Status == "" || strings.EqualFold(items[i].Status, "success") {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}

func resolvePhysicalIndex(ctx context.Context, client *http.Client, cfg models.Config, parsed parsedLogIndex) (ResolvedLogIndex, error) {
	items, err := fetchPhysicalIndexes(ctx, client, cfg)
	if err != nil && !errors.Is(err, errLogsSettingsNotFound) {
		return ResolvedLogIndex{}, err
	}

	matched := findPhysicalIndex(items, parsed)
	if matched == nil {
		return ResolvedLogIndex{}, fmt.Errorf("physical index %q not found in region %q", parsed.name, cfg.Region)
	}

	name := strings.TrimSpace(matched.Name)
	if name == "" {
		return ResolvedLogIndex{}, fmt.Errorf("physical index %q was returned without a name", parsed.name)
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = logIndexPhysicalIDPrefix + matched.ID
	}
	return ResolvedLogIndex{
		QueryParam:     logIndexPhysicalPrefix + name,
		DashboardParam: dashboardParam,
	}, nil
}

func findPhysicalIndex(items []physicalIndexSetting, parsed parsedLogIndex) *physicalIndexSetting {
	for i := range items {
		if strings.EqualFold(items[i].ID, parsed.name) {
			return &items[i]
		}
	}
	if !parsed.idPrefix {
		return nil
	}
	for i := range items {
		if items[i].Name == parsed.name {
			return &items[i]
		}
	}
	return nil
}

func fetchPhysicalIndexes(ctx context.Context, client *http.Client, cfg models.Config) ([]physicalIndexSetting, error) {
	var response struct {
		Properties []physicalIndexSetting `json:"properties"`
	}
	if err := fetchLogsSettings(ctx, client, cfg, "/logs_settings/physical_indexes", &response); err != nil {
		return nil, err
	}
	return response.Properties, nil
}

func fetchRehydrationIndexes(ctx context.Context, client *http.Client, cfg models.Config) ([]rehydrationIndexSetting, error) {
	var response struct {
		Properties []rehydrationIndexSetting `json:"properties"`
	}
	if err := fetchLogsSettings(ctx, client, cfg, "/logs_settings/rehydration", &response); err != nil {
		return nil, err
	}
	return response.Properties, nil
}

func fetchPhysicalIndexID(ctx context.Context, client *http.Client, cfg models.Config, name string) (string, error) {
	items, err := fetchPhysicalIndexes(ctx, client, cfg)
	if err != nil {
		return "", err
	}

	for _, physicalIndex := range items {
		if physicalIndex.Name == name {
			if physicalIndex.ID == "" {
				return "", fmt.Errorf("physical index %q was returned without an id", name)
			}
			return physicalIndex.ID, nil
		}
	}

	return "", fmt.Errorf("physical index %q not found", name)
}

func fetchRehydrationIndexID(ctx context.Context, client *http.Client, cfg models.Config, blockName string) (string, error) {
	items, err := fetchRehydrationIndexes(ctx, client, cfg)
	if err != nil {
		return "", err
	}

	var fallback *rehydrationIndexSetting
	for i := range items {
		if items[i].BlockName != blockName {
			continue
		}
		if items[i].Status == "" || strings.EqualFold(items[i].Status, "success") {
			if items[i].ID == "" {
				return "", fmt.Errorf("rehydration index %q was returned without an id", blockName)
			}
			return items[i].ID, nil
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	if fallback != nil {
		if fallback.ID == "" {
			return "", fmt.Errorf("rehydration index %q was returned without an id", blockName)
		}
		return fallback.ID, nil
	}

	return "", fmt.Errorf("rehydration index %q not found", blockName)
}

func fetchLogsSettings(ctx context.Context, client *http.Client, cfg models.Config, endpoint string, target any) error {
	if client == nil {
		return errors.New("http client cannot be nil")
	}

	queryParams := url.Values{}
	queryParams.Set("region", cfg.Region)

	apiURL := fmt.Sprintf("%s%s?%s", cfg.APIBaseURL, endpoint, queryParams.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, apiURL, nil)
	if err != nil {
		return fmt.Errorf("failed to create logs settings request: %w", err)
	}

	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))
	req.Header.Set(constants.HeaderUserAgent, constants.UserAgentLast9MCP)

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to execute logs settings request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, UpstreamBodyLimit))
		return errLogsSettingsNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return NewUpstreamHTTPError(resp, "logs settings")
	}

	if err := json.NewDecoder(resp.Body).Decode(target); err != nil {
		return fmt.Errorf("failed to decode logs settings response: %w", err)
	}

	return nil
}
