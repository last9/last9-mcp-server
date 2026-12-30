package logindex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	physicalPrefix      = "physical_index:"
	rehydrationPrefix   = "rehydration_index:"
	physicalIDPrefix    = "physical:"
	rehydrationIDPrefix = "rehydration:"
)

type kind string

const (
	kindPhysical    kind = "physical"
	kindRehydration kind = "rehydration"
)

type parsedIndex struct {
	kind        kind
	name        string
	value       string
	resolveByID bool
	idPrefix    bool
}

type Resolved struct {
	QueryParam     string
	DashboardParam string
}

// stableError marks a resolution failure decided by the index string or the
// contents of the index list, so retrying the lookup cannot change it.
type stableError struct{ error }

func (e stableError) Unwrap() error { return e.error }

// IsStable reports whether err is a Resolve failure that a retry cannot change,
// as opposed to an upstream or transport failure that may succeed next time.
func IsStable(err error) bool {
	var stable stableError
	return errors.As(err, &stable)
}

func Validate(index string) error {
	_, err := parse(index)
	return err
}

func Resolve(ctx context.Context, client *http.Client, cfg models.Config, index string) (Resolved, error) {
	parsed, err := parse(index)
	if err != nil {
		return Resolved{}, stableError{err}
	}
	if parsed.kind == "" {
		return Resolved{}, nil
	}
	if !parsed.resolveByID {
		return Resolved{QueryParam: parsed.value}, nil
	}

	api := last9api.NewClient(client, cfg)
	switch parsed.kind {
	case kindRehydration:
		return resolveRehydration(ctx, api, cfg, parsed)
	case kindPhysical:
		return resolvePhysical(ctx, api, cfg, parsed)
	default:
		return Resolved{}, stableError{fmt.Errorf("unsupported log index kind %q", parsed.kind)}
	}
}

func ResolveDashboardParam(ctx context.Context, client *http.Client, cfg models.Config, index string) (string, error) {
	normalized, err := utils.NormalizeLogIndex(index)
	if err != nil || normalized == "" {
		return "", err
	}
	parsed, err := parse(normalized)
	if err != nil {
		return "", err
	}

	api := last9api.NewClient(client, cfg)
	switch parsed.kind {
	case kindPhysical:
		id, err := physicalIndexID(ctx, api, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return physicalIDPrefix + id, nil
	case kindRehydration:
		id, err := rehydrationIndexID(ctx, api, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return rehydrationIDPrefix + id, nil
	default:
		return "", fmt.Errorf("unsupported log index kind %q", parsed.kind)
	}
}

func parse(index string) (parsedIndex, error) {
	trimmed := strings.TrimSpace(index)
	if trimmed == "" {
		return parsedIndex{}, nil
	}

	switch {
	case strings.HasPrefix(trimmed, physicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, physicalPrefix))
		if name == "" {
			return parsedIndex{}, fmt.Errorf("index must include a physical index name after %q", physicalPrefix)
		}
		if name == utils.DefaultLogIndexName {
			return parsedIndex{}, nil
		}
		return parsedIndex{
			kind:        kindPhysical,
			name:        name,
			value:       physicalPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, rehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, rehydrationPrefix))
		if name == "" {
			return parsedIndex{}, fmt.Errorf("index must include a rehydration block name after %q", rehydrationPrefix)
		}
		return parsedIndex{
			kind:        kindRehydration,
			name:        name,
			value:       rehydrationPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, physicalIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, physicalIDPrefix))
		if id == "" {
			return parsedIndex{}, fmt.Errorf("index must include a physical index id after %q", physicalIDPrefix)
		}
		if id == utils.DefaultLogIndexName {
			return parsedIndex{}, nil
		}
		return parsedIndex{
			kind:        kindPhysical,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	case strings.HasPrefix(trimmed, rehydrationIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, rehydrationIDPrefix))
		if id == "" {
			return parsedIndex{}, fmt.Errorf("index must include a rehydration index id after %q", rehydrationIDPrefix)
		}
		return parsedIndex{
			kind:        kindRehydration,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	default:
		return parsedIndex{}, fmt.Errorf("index must use physical_index:<name>, rehydration_index:<block_name>, physical:<id>, or rehydration:<id>")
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

// A region with no index settings answers 404. That is not an API failure, and
// the region is the likelier mistake than the index, so the error says so; a
// retry against the same region cannot change it, so it is stable.
func settingsReadError(err error, k kind, name, region string) error {
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		return stableError{fmt.Errorf("%s index %q not found: region %q has no %s index settings; confirm the region", k, name, region, k)}
	}
	return err
}

func resolveRehydration(ctx context.Context, api *last9api.Client, cfg models.Config, parsed parsedIndex) (Resolved, error) {
	items, fromCache, err := defaultCache.listRehydration(ctx, api, cfg)
	if err != nil {
		return Resolved{}, settingsReadError(err, kindRehydration, parsed.name, api.Region())
	}

	matched := findRehydration(items, parsed)
	if fromCache && (matched == nil || !isQueryableRehydration(matched.Status)) {
		items, err = defaultCache.refreshRehydration(ctx, api, cfg)
		if err != nil {
			return Resolved{}, settingsReadError(err, kindRehydration, parsed.name, api.Region())
		}
		matched = findRehydration(items, parsed)
	}
	if matched == nil {
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q not found in region %q", parsed.name, api.Region())}
	}
	if !isQueryableRehydration(matched.Status) {
		if block := strings.TrimSpace(matched.BlockName); block != "" {
			return Resolved{}, stableError{fmt.Errorf("rehydration index %q (%s) is not queryable (status: %s)", parsed.name, block, matched.Status)}
		}
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q is not queryable (status: %s)", parsed.name, matched.Status)}
	}

	blockName := strings.TrimSpace(matched.BlockName)
	if blockName == "" {
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q was returned without a block_name", parsed.name)}
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = rehydrationIDPrefix + matched.ID
	}
	return Resolved{
		QueryParam:     rehydrationPrefix + blockName,
		DashboardParam: dashboardParam,
	}, nil
}

func isQueryableRehydration(status string) bool {
	return status == "" || strings.EqualFold(status, "success")
}

func findRehydration(items []apilogs.RehydrationIndex, parsed parsedIndex) *apilogs.RehydrationIndex {
	for i := range items {
		if strings.EqualFold(items[i].ID, parsed.name) {
			return &items[i]
		}
	}
	if !parsed.idPrefix {
		return nil
	}
	var fallback *apilogs.RehydrationIndex
	for i := range items {
		if items[i].BlockName != parsed.name {
			continue
		}
		if isQueryableRehydration(items[i].Status) {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}

func resolvePhysical(ctx context.Context, api *last9api.Client, cfg models.Config, parsed parsedIndex) (Resolved, error) {
	items, fromCache, err := defaultCache.listPhysical(ctx, api, cfg)
	if err != nil {
		return Resolved{}, settingsReadError(err, kindPhysical, parsed.name, api.Region())
	}

	matched := findPhysical(items, parsed)
	if fromCache && matched == nil {
		items, err = defaultCache.refreshPhysical(ctx, api, cfg)
		if err != nil {
			return Resolved{}, settingsReadError(err, kindPhysical, parsed.name, api.Region())
		}
		matched = findPhysical(items, parsed)
	}
	if matched == nil {
		return Resolved{}, stableError{fmt.Errorf("physical index %q not found in region %q", parsed.name, api.Region())}
	}

	name := strings.TrimSpace(matched.Name)
	if name == "" {
		return Resolved{}, stableError{fmt.Errorf("physical index %q was returned without a name", parsed.name)}
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = physicalIDPrefix + matched.ID
	}
	return Resolved{
		QueryParam:     physicalPrefix + name,
		DashboardParam: dashboardParam,
	}, nil
}

func findPhysical(items []apilogs.PhysicalIndex, parsed parsedIndex) *apilogs.PhysicalIndex {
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

func physicalIndexID(ctx context.Context, api *last9api.Client, cfg models.Config, name string) (string, error) {
	items, fromCache, err := defaultCache.listPhysical(ctx, api, cfg)
	if err != nil {
		return "", err
	}

	matched := findPhysicalByName(items, name)
	if fromCache && matched == nil {
		items, err = defaultCache.refreshPhysical(ctx, api, cfg)
		if err != nil {
			return "", err
		}
		matched = findPhysicalByName(items, name)
	}
	if matched == nil {
		return "", fmt.Errorf("physical index %q not found", name)
	}
	if matched.ID == "" {
		return "", fmt.Errorf("physical index %q was returned without an id", name)
	}
	return matched.ID, nil
}

func findPhysicalByName(items []apilogs.PhysicalIndex, name string) *apilogs.PhysicalIndex {
	for i := range items {
		if items[i].Name == name {
			return &items[i]
		}
	}
	return nil
}

func rehydrationIndexID(ctx context.Context, api *last9api.Client, cfg models.Config, blockName string) (string, error) {
	items, fromCache, err := defaultCache.listRehydration(ctx, api, cfg)
	if err != nil {
		return "", err
	}

	matched := findRehydrationByBlock(items, blockName)
	if fromCache && (matched == nil || !isQueryableRehydration(matched.Status)) {
		items, err = defaultCache.refreshRehydration(ctx, api, cfg)
		if err != nil {
			return "", err
		}
		matched = findRehydrationByBlock(items, blockName)
	}
	if matched == nil {
		return "", fmt.Errorf("rehydration index %q not found", blockName)
	}
	if matched.ID == "" {
		return "", fmt.Errorf("rehydration index %q was returned without an id", blockName)
	}
	return matched.ID, nil
}

func findRehydrationByBlock(items []apilogs.RehydrationIndex, blockName string) *apilogs.RehydrationIndex {
	var fallback *apilogs.RehydrationIndex
	for i := range items {
		if items[i].BlockName != blockName {
			continue
		}
		if isQueryableRehydration(items[i].Status) {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}
