package logindex

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
)

const (
	physicalPrefix    = "physical_index:"
	rehydrationPrefix = "rehydration_index:"
)

type kind string

const (
	kindPhysical    kind = "physical"
	kindRehydration kind = "rehydration"
)

type parsed struct {
	kind  kind
	name  string
	value string
}

func Normalize(index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}
	p, err := parse(index)
	if err != nil {
		return "", err
	}
	return p.value, nil
}

func ResolveDashboardParam(ctx context.Context, client *http.Client, cfg models.Config, index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}
	p, err := parse(index)
	if err != nil {
		return "", err
	}
	if p.kind == kindPhysical {
		id, err := fetchPhysicalIndexID(ctx, client, cfg, p.name)
		if err != nil {
			return "", err
		}
		return "physical:" + id, nil
	}
	indexes, err := apilogs.ListRehydrationIndexes(ctx, last9api.NewClient(client, cfg))
	if err != nil {
		return "", err
	}
	for _, candidate := range indexes {
		if candidate.BlockName == p.name {
			if candidate.ID == "" {
				return "", fmt.Errorf("rehydration index %q was returned without an id", p.name)
			}
			return "rehydration:" + candidate.ID, nil
		}
	}
	return "", fmt.Errorf("rehydration index %q not found", p.name)
}

func ResolveQueryParam(ctx context.Context, client *http.Client, cfg models.Config, index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}
	p, err := parse(index)
	if err != nil {
		return "", err
	}
	if p.kind == kindPhysical {
		return p.value, nil
	}
	indexes, err := apilogs.ListRehydrationIndexes(ctx, last9api.NewClient(client, cfg))
	if err != nil {
		return "", fmt.Errorf("cannot resolve rehydration index %q: %w", p.name, err)
	}
	for _, candidate := range indexes {
		if candidate.BlockName == p.name {
			return rehydrationPrefix + candidate.BlockName, nil
		}
	}
	for _, candidate := range indexes {
		if candidate.ID == p.name {
			if candidate.BlockName == "" {
				return "", fmt.Errorf("rehydration index %q was returned without a block name", p.name)
			}
			return rehydrationPrefix + candidate.BlockName, nil
		}
	}
	return "", fmt.Errorf("rehydration index %q not found; use an id or block name from log settings", p.name)
}

func parse(index string) (parsed, error) {
	trimmed := strings.TrimSpace(index)
	switch {
	case strings.HasPrefix(trimmed, physicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, physicalPrefix))
		if name == "" {
			return parsed{}, fmt.Errorf("index must include a physical index name after %q", physicalPrefix)
		}
		return parsed{kind: kindPhysical, name: name, value: physicalPrefix + name}, nil
	case strings.HasPrefix(trimmed, rehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, rehydrationPrefix))
		if name == "" {
			return parsed{}, fmt.Errorf("index must include a rehydration block name after %q", rehydrationPrefix)
		}
		return parsed{kind: kindRehydration, name: name, value: rehydrationPrefix + name}, nil
	default:
		return parsed{}, fmt.Errorf("index must use physical_index:<name> or rehydration_index:<block_name>")
	}
}

func fetchPhysicalIndexID(ctx context.Context, client *http.Client, cfg models.Config, name string) (string, error) {
	indexes, err := apilogs.ListPhysicalIndexes(ctx, last9api.NewClient(client, cfg))
	if err != nil {
		return "", err
	}
	for _, candidate := range indexes {
		if candidate.Name == name {
			if candidate.ID == "" {
				return "", fmt.Errorf("physical index %q was returned without an id", name)
			}
			return candidate.ID, nil
		}
	}
	return "", fmt.Errorf("physical index %q not found", name)
}
