package utils

import (
	"fmt"
	"strings"
)

const (
	logIndexPhysicalPrefix    = "physical_index:"
	logIndexRehydrationPrefix = "rehydration_index:"
)

func NormalizeLogIndex(index string) (string, error) {
	if strings.TrimSpace(index) == "" {
		return "", nil
	}
	return parseLogIndex(index)
}

func parseLogIndex(index string) (string, error) {
	trimmed := strings.TrimSpace(index)
	switch {
	case strings.HasPrefix(trimmed, logIndexPhysicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexPhysicalPrefix))
		if name == "" {
			return "", fmt.Errorf("index must include a physical index name after %q", logIndexPhysicalPrefix)
		}
		return logIndexPhysicalPrefix + name, nil
	case strings.HasPrefix(trimmed, logIndexRehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, logIndexRehydrationPrefix))
		if name == "" {
			return "", fmt.Errorf("index must include a rehydration block name after %q", logIndexRehydrationPrefix)
		}
		return logIndexRehydrationPrefix + name, nil
	default:
		return "", fmt.Errorf("index must use physical_index:<name> or rehydration_index:<block_name>")
	}
}
