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
		return resolveRehydration(ctx, api, parsed)
	case kindPhysical:
		return resolvePhysical(ctx, api, parsed)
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
		id, err := physicalIndexID(ctx, api, parsed.name)
		if err != nil {
			return "", err
		}
		return physicalIDPrefix + id, nil
	case kindRehydration:
		id, err := rehydrationIndexID(ctx, api, parsed.name)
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
// the region is the likelier mistake than the index, so the error says so. It is
// stable: the region is fixed by the client, so a retry gets the same 404.
func settingsReadError(err error, k kind, name, region string) error {
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound {
		return stableError{fmt.Errorf("%s index %q not found: region %q has no %s index settings; confirm the region", k, name, region, k)}
	}
	return err
}

func resolveRehydration(ctx context.Context, api *last9api.Client, parsed parsedIndex) (Resolved, error) {
	items, err := apilogs.ListRehydrationIndexes(ctx, api)
	if err != nil {
		return Resolved{}, settingsReadError(err, kindRehydration, parsed.name, api.Region())
	}

	matched := findRehydration(items, parsed)
	if matched == nil {
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q not found in region %q", parsed.name, api.Region())}
	}
	if matched.Status != "" && !strings.EqualFold(matched.Status, "success") {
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
		if items[i].Status == "" || strings.EqualFold(items[i].Status, "success") {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}

func resolvePhysical(ctx context.Context, api *last9api.Client, parsed parsedIndex) (Resolved, error) {
	items, err := apilogs.ListPhysicalIndexes(ctx, api)
	if err != nil {
		return Resolved{}, settingsReadError(err, kindPhysical, parsed.name, api.Region())
	}

	matched := findPhysical(items, parsed)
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

func physicalIndexID(ctx context.Context, api *last9api.Client, name string) (string, error) {
	items, err := apilogs.ListPhysicalIndexes(ctx, api)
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

func rehydrationIndexID(ctx context.Context, api *last9api.Client, blockName string) (string, error) {
	items, err := apilogs.ListRehydrationIndexes(ctx, api)
	if err != nil {
		return "", err
	}

	var fallback *apilogs.RehydrationIndex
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
