package events

import (
	"encoding/json"
	"fmt"
	"slices"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/toolsets"

	"github.com/google/jsonschema-go/jsonschema"
)

const (
	// EventAlertStateChanged fires when an alert rule or instance changes firing state.
	EventAlertStateChanged = "last9.alert.state_changed"
	// EventChangeEventRecorded fires when a change event sample is recorded.
	EventChangeEventRecorded = "last9.change_event.recorded"
	// EventExceptionDetected fires when new or growing exceptions are observed.
	EventExceptionDetected = "last9.exception.detected"
	// EventServiceDeviation fires when an APM service exhibits latency, error, or throughput deviation.
	EventServiceDeviation = "last9.service.deviation"
	// EventLogEmergingPattern fires when a service emits new or spiking log templates.
	EventLogEmergingPattern = "last9.log.emerging_pattern"
	// EventLoopRunCompleted fires when a Loop execution finishes or changes run state.
	EventLoopRunCompleted = "last9.loop.run_completed"
)

func allDeliveryModes() []string {
	return []string{DeliveryModePoll, DeliveryModePush, DeliveryModeWebhook}
}

func fullCatalog() []EventDescriptor {
	return []EventDescriptor{
		{
			Name:         EventAlertStateChanged,
			Description:  "Emits occurrences when Last9 alert rules or instances enter or exit firing state.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "get_alerts",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"state":          map[string]any{"type": "string", "enum": []any{"firing", "normal"}, "description": "Optional state filter."},
					"rule_name":      map[string]any{"type": "string", "description": "Optional alert rule name filter."},
					"alert_group_id": map[string]any{"type": "string", "description": "Optional alert group ID filter."},
					"severity":       map[string]any{"type": "string", "description": "Optional severity filter."},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"alert_group_id":   map[string]any{"type": "string"},
					"alert_group_name": map[string]any{"type": "string"},
					"rule_id":          map[string]any{"type": "string"},
					"rule_name":        map[string]any{"type": "string"},
					"state":            map[string]any{"type": "string"},
					"previous_state":   map[string]any{"type": "string"},
					"severity":         map[string]any{"type": "string"},
					"last_fired_at":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:         EventChangeEventRecorded,
			Description:  "Emits occurrences when deployments, rollbacks, or config change events are recorded.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "get_change_events",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"service_name": map[string]any{"type": "string", "description": "Optional service filter."},
					"env":          map[string]any{"type": "string", "description": "Optional deployment environment filter."},
					"event_name":   map[string]any{"type": "string", "description": "Optional exact change event name."},
					"event_state":  map[string]any{"type": "string", "enum": []any{"start", "stop"}, "description": "Optional change event state."},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"event_name":   map[string]any{"type": "string"},
					"event_state":  map[string]any{"type": "string"},
					"service_name": map[string]any{"type": "string"},
					"env":          map[string]any{"type": "string"},
					"attributes":   map[string]any{"type": "object"},
					"value":        map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:         EventExceptionDetected,
			Description:  "Emits occurrences when new exception fingerprints appear or increase in count.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "get_exceptions",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"service_name": map[string]any{"type": "string", "description": "Optional service filter."},
					"env":          map[string]any{"type": "string", "description": "Optional environment filter."},
					"span_name":    map[string]any{"type": "string", "description": "Optional span name filter."},
					"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Max exceptions per poll."},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"fingerprint":            map[string]any{"type": "string"},
					"exception_id":           map[string]any{"type": "string"},
					"service_name":           map[string]any{"type": "string"},
					"span_name":              map[string]any{"type": "string"},
					"exception_type":         map[string]any{"type": "string"},
					"deployment_environment": map[string]any{"type": "string"},
					"count":                  map[string]any{"type": "number"},
					"url":                    map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:         EventServiceDeviation,
			Description:  "Emits occurrences when an APM service deviates significantly from its baseline window.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "get_apm_service_deviations",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"service_name": map[string]any{"type": "string", "description": "Optional service filter."},
					"env":          map[string]any{"type": "string", "description": "Optional environment filter."},
					"max_services": map[string]any{"type": "integer", "minimum": 1, "maximum": apm.DeviationResultCap, "description": "Max services per poll."},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"service_name":    map[string]any{"type": "string"},
					"env":             map[string]any{"type": "string"},
					"signal_category": map[string]any{"type": "string"},
					"baseline":        map[string]any{"type": "number"},
					"current":         map[string]any{"type": "number"},
					"delta_percent":   map[string]any{"type": "number"},
				},
			},
		},
		{
			Name:         EventLogEmergingPattern,
			Description:  "Emits occurrences when new or spiking log templates are detected for a service.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "get_emerging_log_patterns",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"required":             []any{"service_name"},
				"properties": map[string]any{
					"service_name":  map[string]any{"type": "string", "minLength": 1, "description": "Required service name."},
					"env":           map[string]any{"type": "string", "description": "Optional environment filter."},
					"severity_text": map[string]any{"type": "string", "description": "Optional severity filter (e.g. ERROR)."},
					"min_count":     map[string]any{"type": "integer", "minimum": 1, "maximum": 500},
					"change_factor": map[string]any{"type": "number", "exclusiveMinimum": 1},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"service":        map[string]any{"type": "string"},
					"env":            map[string]any{"type": "string"},
					"template":       map[string]any{"type": "string"},
					"change":         map[string]any{"type": "string"},
					"ratio":          map[string]any{"type": "number"},
					"current_count":  map[string]any{"type": "integer"},
					"baseline_count": map[string]any{"type": "integer"},
					"sample":         map[string]any{"type": "string"},
				},
			},
		},
		{
			Name:         EventLoopRunCompleted,
			Description:  "Emits occurrences when a Last9 Loop finishes a run or transitions run status.",
			Delivery:     allDeliveryModes(),
			RequiredTool: "list_loops",
			InputSchema: map[string]any{
				"type":                 "object",
				"additionalProperties": false,
				"properties": map[string]any{
					"loop_id": map[string]any{"type": "string", "description": "Optional loop ID filter."},
					"query":   map[string]any{"type": "string", "description": "Optional loop name/query filter."},
					"status":  map[string]any{"type": "string", "description": "Optional run status filter."},
				},
			},
			PayloadSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"loop_id":     map[string]any{"type": "string"},
					"loop_name":   map[string]any{"type": "string"},
					"action_mode": map[string]any{"type": "string"},
					"run_id":      map[string]any{"type": "string"},
					"run_status":  map[string]any{"type": "string"},
					"started_at":  map[string]any{"type": "string"},
					"throttled":   map[string]any{"type": "boolean", "description": "The run was rate-limited and correctly did nothing; run_status stays completed."},
					"skipped":     map[string]any{"type": "boolean", "description": "The run did nothing; true whenever throttled is."},
					"skip_reason": map[string]any{"type": "string", "description": "Why the run did nothing; empty when it acted."},
				},
			},
		},
	}
}

// CatalogFor returns all event descriptors allowed under the served toolset.
// A read-only server cannot create webhook subscriptions, so it does not offer
// webhook delivery.
func CatalogFor(served toolsets.Set, readOnly bool) []EventDescriptor {
	all := fullCatalog()
	allowed := make([]EventDescriptor, 0, len(all))
	for _, descriptor := range all {
		if served == nil || served.Allows(descriptor.RequiredTool) {
			if readOnly {
				descriptor.Delivery = slices.DeleteFunc(descriptor.Delivery, func(mode string) bool {
					return mode == DeliveryModeWebhook
				})
			}
			descriptor.Meta = map[string]any{
				"deliveryGuarantee": "at-least-once",
				"deduplicateBy":     "eventId",
				"ordering":          "timestamp,eventId",
			}
			allowed = append(allowed, descriptor)
		}
	}
	return allowed
}

// LookupDescriptor returns the descriptor for name if allowed under served.
func LookupDescriptor(served toolsets.Set, readOnly bool, name string) (EventDescriptor, bool) {
	for _, descriptor := range CatalogFor(served, readOnly) {
		if descriptor.Name == name {
			return descriptor, true
		}
	}
	return EventDescriptor{}, false
}

// SupportsDelivery reports whether descriptor supports the requested delivery mode.
func SupportsDelivery(descriptor EventDescriptor, mode string) bool {
	return slices.Contains(descriptor.Delivery, mode)
}

// ValidateEventArguments validates raw JSON arguments against the descriptor's inputSchema.
func ValidateEventArguments(descriptor EventDescriptor, raw json.RawMessage) (map[string]any, error) {
	payload := map[string]any{}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("arguments must be a JSON object: %w", err)
		}
	}
	schemaBytes, err := json.Marshal(descriptor.InputSchema)
	if err != nil {
		return nil, fmt.Errorf("marshal event inputSchema: %w", err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(schemaBytes, &schema); err != nil {
		return nil, fmt.Errorf("unmarshal event inputSchema: %w", err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("resolve event inputSchema: %w", err)
	}
	if err := resolved.Validate(payload); err != nil {
		return nil, fmt.Errorf("invalid arguments for %s: %w", descriptor.Name, err)
	}
	return payload, nil
}
