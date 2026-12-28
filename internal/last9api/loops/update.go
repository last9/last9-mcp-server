package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

var lifecycleKeys = map[string]struct{}{
	"status":      {},
	"enabled":     {},
	"action_mode": {},
	"actionmode":  {},
}

var paramAliases = map[string][]string{
	"channel":         {"slack_channel", "channel"},
	"slackchannel":    {"slack_channel", "channel"},
	"email":           {"email_recipients", "email", "recipients", "to"},
	"recipients":      {"email_recipients", "email", "recipients", "to"},
	"to":              {"email_recipients", "email", "recipients", "to"},
	"emailrecipients": {"email_recipients", "email", "recipients", "to"},
	"cron":            {"cron", "schedule"},
	"schedule":        {"cron", "schedule"},
	"timezone":        {"timezone", "tz"},
	"tz":              {"timezone", "tz"},
	"dashboardid":     {"dashboard_id", "dashboard"},
	"dashboard":       {"dashboard_id", "dashboard"},
	"promql":          {"promql", "query"},
	"query":           {"promql", "query"},
}

// UpdateLoopInput is the PATCH /loops/loops/{id} payload for update_loop.
// Lifecycle fields (status, enabled, actionMode) are intentionally absent.
type UpdateLoopInput struct {
	Name            *string
	Description     *string
	Graph           json.RawMessage
	HasThrottle     bool
	Throttle        *Throttle
	ExpectedVersion int64
}

func (in UpdateLoopInput) MarshalJSON() ([]byte, error) {
	payload := map[string]any{
		"expectedVersion": in.ExpectedVersion,
	}
	if in.Name != nil {
		payload["name"] = *in.Name
	}
	if in.Description != nil {
		payload["description"] = *in.Description
	}
	if len(in.Graph) > 0 {
		payload["graph"] = in.Graph
	}
	if in.HasThrottle {
		if in.Throttle == nil {
			payload["throttle"] = nil
		} else {
			payload["throttle"] = map[string]any{
				"key":           in.Throttle.Key,
				"windowMinutes": in.Throttle.WindowMinutes,
			}
		}
	}
	return json.Marshal(payload)
}

// GetLoopWithGraph calls GET /loops/loops/{id} and retains the raw graph JSON.
func GetLoopWithGraph(ctx context.Context, c *last9api.Client, id string) (*LoopSnapshot, error) {
	const op = "get loop"
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodGet, Path: path}, &raw, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	unwrapped := unwrapObject(raw, "loop", "automation", "workflow")
	detail, err := decodeDetail(unwrapped)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	var envelope struct {
		Graph json.RawMessage `json:"graph"`
	}
	if err := json.Unmarshal(unwrapped, &envelope); err != nil {
		return nil, fmt.Errorf("%s: decode graph: %w", op, err)
	}
	return &LoopSnapshot{Detail: detail, RawGraph: envelope.Graph}, nil
}

// UpdateLoop calls PATCH /loops/loops/{id}, then re-reads the loop.
func UpdateLoop(ctx context.Context, c *last9api.Client, id string, in UpdateLoopInput) (*Detail, error) {
	const op = "update loop"
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	var raw json.RawMessage
	errHandler := last9api.WithErrorHandler(func(status int, body []byte) error {
		if status != http.StatusUnprocessableEntity {
			return nil
		}
		if loopsErrorCode(string(body)) == loopsNotEnabled {
			return &NotEnabledError{}
		}
		return ParseGraphValidationError(body)
	})
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPatch, Path: path, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes), errHandler); err != nil {
		return nil, mapError(err)
	}
	raw = unwrapObject(raw, "loop", "automation", "workflow")
	var ack struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &ack) != nil || ack.ID == "" {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain the loop"))
	}
	detail, err := GetLoop(ctx, c, id)
	if err != nil {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: updated loop but re-read failed: %w", op, err))
	}
	return detail, nil
}

// IsLifecycleParam reports whether key attempts to mutate lifecycle state via params.
func IsLifecycleParam(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if _, ok := lifecycleKeys[k]; ok {
		return true
	}
	if dot := strings.LastIndex(k, "."); dot >= 0 {
		if _, ok := lifecycleKeys[k[dot+1:]]; ok && strings.HasPrefix(k, "config.") {
			return true
		}
	}
	return false
}

// ApplyGraphParams patches scalar parameter values into an existing loop graph
// while preserving untouched nodes, edges, and metadata.
func ApplyGraphParams(rawGraph json.RawMessage, params map[string]any) (json.RawMessage, []string, error) {
	if len(rawGraph) == 0 || string(rawGraph) == "null" {
		return nil, nil, errors.New("loop has no graph to patch")
	}
	var graph map[string]any
	if err := json.Unmarshal(rawGraph, &graph); err != nil {
		return nil, nil, fmt.Errorf("parse loop graph: %w", err)
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var updatedPaths []string
	for _, key := range keys {
		if IsLifecycleParam(key) {
			return nil, nil, fmt.Errorf("parameter %q controls lifecycle state; use set_loop_lifecycle instead", key)
		}
		val, err := validateScalarParam(key, params[key])
		if err != nil {
			return nil, nil, err
		}
		paths, err := applySingleParam(graph, key, val)
		if err != nil {
			return nil, nil, err
		}
		updatedPaths = append(updatedPaths, paths...)
	}
	out, err := json.Marshal(graph)
	if err != nil {
		return nil, nil, fmt.Errorf("encode patched graph: %w", err)
	}
	return out, updatedPaths, nil
}

func validateScalarParam(key string, val any) (any, error) {
	switch v := val.(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("parameter %q must be a finite number", key)
		}
		return v, nil
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("parameter %q must be a finite number", key)
		}
		return v, nil
	case nil:
		return nil, fmt.Errorf("parameter %q cannot be null", key)
	default:
		return nil, fmt.Errorf("parameter %q must be a string, number, or boolean", key)
	}
}

func applySingleParam(graph map[string]any, key string, val any) ([]string, error) {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return nil, errors.New("parameter name cannot be empty")
	}
	if strings.HasPrefix(trimmed, "config.") {
		target := trimmed[len("config."):]
		cfg, _ := graph["config"].(map[string]any)
		if cfg == nil {
			return nil, fmt.Errorf("parameter %q did not match any field; editable fields: %s", key, formatEditableFields(graph))
		}
		if matched, ok := findNormalizedKey(cfg, target); ok {
			cfg[matched] = val
			return []string{"config." + matched}, nil
		}
		return nil, fmt.Errorf("parameter %q did not match any field; editable fields: %s", key, formatEditableFields(graph))
	}
	if dot := strings.Index(trimmed, "."); dot > 0 && dot < len(trimmed)-1 {
		nodeID := trimmed[:dot]
		paramName := trimmed[dot+1:]
		return applyNodeParam(graph, key, nodeID, paramName, val)
	}
	return applyBareParam(graph, key, trimmed, val)
}

func applyNodeParam(graph map[string]any, origKey, nodeID, paramName string, val any) ([]string, error) {
	nodes, _ := graph["nodes"].([]any)
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := node["id"].(string)
		if id != nodeID {
			continue
		}
		params, ok := node["params"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("node %q has no editable params", nodeID)
		}
		if matched, found := findNormalizedKey(params, paramName); found {
			params[matched] = val
			return []string{nodeID + "." + matched}, nil
		}
		return nil, fmt.Errorf("parameter %q did not match any field; editable fields: %s", origKey, formatEditableFields(graph))
	}
	return nil, fmt.Errorf("parameter %q did not match any node; editable fields: %s", origKey, formatEditableFields(graph))
}

func applyBareParam(graph map[string]any, origKey, name string, val any) ([]string, error) {
	candidates := candidateNames(name)
	var updated []string

	if cfg, ok := graph["config"].(map[string]any); ok {
		for _, candidate := range candidates {
			if matched, found := findNormalizedKey(cfg, candidate); found {
				cfg[matched] = val
				updated = append(updated, "config."+matched)
				break
			}
		}
	}

	nodes, _ := graph["nodes"].([]any)
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		nodeID, _ := node["id"].(string)
		params, ok := node["params"].(map[string]any)
		if !ok {
			continue
		}
		for _, candidate := range candidates {
			if matched, found := findNormalizedKey(params, candidate); found {
				if isScopedAliasMatch(name, node, matched) {
					params[matched] = val
					updated = append(updated, nodeID+"."+matched)
					break
				}
			}
		}
	}

	if len(updated) == 0 {
		return nil, fmt.Errorf("parameter %q did not match any field; editable fields: %s", origKey, formatEditableFields(graph))
	}
	return updated, nil
}

func isScopedAliasMatch(requested string, node map[string]any, matchedParam string) bool {
	normReq := normalizeParamKey(requested)
	normMatched := normalizeParamKey(matchedParam)
	if normReq == normMatched {
		return true
	}
	kind, _ := node["kind"].(string)
	connector, _ := node["connector"].(string)
	switch normReq {
	case "channel", "slackchannel":
		return normMatched == "channel" || strings.EqualFold(connector, "slack")
	case "cron", "schedule", "timezone", "tz":
		return strings.EqualFold(kind, "trigger")
	case "email", "recipients", "to", "emailrecipients":
		return strings.EqualFold(connector, "email") || normMatched == "to" || normMatched == "email" || normMatched == "recipients"
	default:
		return true
	}
}

func candidateNames(name string) []string {
	norm := normalizeParamKey(name)
	out := []string{name}
	if aliases, ok := paramAliases[norm]; ok {
		out = append(out, aliases...)
	}
	return out
}

func findNormalizedKey(m map[string]any, target string) (string, bool) {
	if _, ok := m[target]; ok {
		return target, true
	}
	normTarget := normalizeParamKey(target)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if normalizeParamKey(k) == normTarget {
			return k, true
		}
	}
	return "", false
}

func normalizeParamKey(k string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(k)) {
		if r == '_' || r == '-' || r == ' ' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func formatEditableFields(graph map[string]any) string {
	var fields []string
	if cfg, ok := graph["config"].(map[string]any); ok {
		for k := range cfg {
			fields = append(fields, "config."+k)
		}
	}
	nodes, _ := graph["nodes"].([]any)
	for _, item := range nodes {
		node, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, _ := node["id"].(string)
		params, ok := node["params"].(map[string]any)
		if !ok {
			continue
		}
		for k := range params {
			fields = append(fields, id+"."+k)
		}
	}
	if len(fields) == 0 {
		return "(none)"
	}
	sort.Strings(fields)
	return strings.Join(fields, ", ")
}
