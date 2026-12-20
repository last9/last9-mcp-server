package logs

import (
	"fmt"
	"strings"
)

const (
	maxIncludedLogAttributes     = 10
	maxIncludedLogAttributeBytes = 1024
	maxProjectedAttributeBytes   = 4096
)

type serviceLogProjection struct {
	messageField string
	attributes   []string
}

func compileLogProjection(messageField string, includeAttributes []string) (serviceLogProjection, error) {
	var projection serviceLogProjection
	trimmed := strings.TrimSpace(messageField)
	if trimmed != "" && !strings.EqualFold(trimmed, "Body") {
		field, err := compileLogProjectionField(messageField, "message_field")
		if err != nil {
			return projection, err
		}
		projection.messageField = field
	}
	attributes, err := validateIncludedAttributes(includeAttributes)
	if err != nil {
		return projection, err
	}
	projection.attributes = attributes
	return projection, nil
}

func validateIncludedAttributes(attributes []string) ([]string, error) {
	if len(attributes) > maxIncludedLogAttributes {
		return nil, fmt.Errorf("include_attributes accepts at most %d names", maxIncludedLogAttributes)
	}
	seen := map[string]struct{}{}
	result := make([]string, 0, len(attributes))
	bytes := 0
	for i, name := range attributes {
		field, err := compileLogProjectionField(name, fmt.Sprintf("include_attributes[%d]", i))
		if err != nil {
			return nil, err
		}
		name = logProjectionLabel(field)
		bytes += len(name)
		if bytes > maxIncludedLogAttributeBytes {
			return nil, fmt.Errorf("include_attributes names exceed %d bytes", maxIncludedLogAttributeBytes)
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result, nil
}

func compileLogProjectionField(field, path string) (string, error) {
	compiled, err := compileServiceLogAttributeField(field, path)
	if err != nil {
		return "", logProjectionFieldError(field, path)
	}
	if strings.HasPrefix(compiled, "attributes[") || strings.HasPrefix(compiled, "resources[") {
		return compiled, nil
	}
	return "", logProjectionFieldError(field, path)
}

func logProjectionFieldError(field, path string) error {
	return fmt.Errorf("invalid log field reference %q at %s: use an attribute or resource selector with single quotes, such as attributes['field'] or resources['field']", field, path)
}

func logProjectionLabel(field string) string {
	if start := strings.IndexByte(field, '\''); start >= 0 {
		if end := strings.LastIndexByte(field, '\''); end > start {
			label := field[start+1 : end]
			if strings.HasPrefix(field, "resources[") {
				return "resource_" + label
			}
			return label
		}
	}
	return field
}

func projectStreamAttributes(stream map[string]any, names []string) map[string]any {
	projected := map[string]any{}
	bytes := 0
	for _, name := range names {
		value, ok := stream[name]
		if !ok {
			continue
		}
		next := len(name) + len(fmt.Sprint(value))
		if bytes+next > maxProjectedAttributeBytes {
			continue
		}
		projected[name] = value
		bytes += next
	}
	if len(projected) == 0 {
		return nil
	}
	return projected
}

func suggestedMessageField(stream map[string]any) string {
	for _, name := range []string{"message", "msg", "log"} {
		if value, ok := stream[name]; ok && strings.TrimSpace(fmt.Sprint(value)) != "" {
			return fmt.Sprintf("attributes['%s']", name)
		}
	}
	return ""
}

func messageFieldHint(entries []LogEntry) string {
	if len(entries) < 2 {
		return ""
	}
	body := entries[0].Message
	field := ""
	for _, entry := range entries {
		if entry.Message != body {
			return ""
		}
		if field == "" {
			field = entry.suggestedMessageField
		}
	}
	if field == "" {
		return ""
	}
	return fmt.Sprintf("Every sampled Body is identical; try message_field %q to cluster the message-like attribute instead.", field)
}
