package utils

import (
	"fmt"
	"strings"
)

const (
	logIndexPhysicalPrefix    = "physical_index:"
	logIndexRehydrationPrefix = "rehydration_index:"
)

// DefaultLogIndexName is how service profiles list the default index. The logs API rejects it by name: it is
// queried by omitting the index.
const DefaultLogIndexName = "default"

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
		if name == DefaultLogIndexName {
			return "", nil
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
