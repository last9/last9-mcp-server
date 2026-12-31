package loops

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"last9-mcp/internal/utils"
)

const (
	loopsNotEnabled   = "LOOPS_NOT_ENABLED"
	notEnabledMessage = "Loops is not enabled for this organization. Ask a Last9 admin to enable the Loops app, then retry."
	maxResponseBytes  = 1 << 20
)

// NotEnabledError is a soft, actionable disablement for Loops tools.
type NotEnabledError struct{}

func (e *NotEnabledError) Error() string { return notEnabledMessage }

// IsNotEnabled reports whether err means Loops is off for the org.
func IsNotEnabled(err error) bool {
	var n *NotEnabledError
	return errors.As(err, &n)
}

// StatusResponse is the structured body for get_loops_status.
func StatusResponse(enabled bool, err error) Status {
	if enabled {
		return Status{Enabled: true}
	}
	reason := loopsNotEnabled
	msg := notEnabledMessage
	if err != nil && !IsNotEnabled(err) {
		msg = err.Error()
		reason = "upstream_error"
	}
	return Status{Enabled: false, Reason: reason, Message: msg}
}

func mapError(err error) error {
	if err == nil {
		return nil
	}
	if loopsDisabled(err) {
		return &NotEnabledError{}
	}
	return err
}

func loopsDisabled(err error) bool {
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) {
		return false
	}
	if upstream.StatusCode != http.StatusNotFound && upstream.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	return loopsErrorCode(upstream.Body) == loopsNotEnabled
}

func loopsErrorCode(body string) string {
	var envelope struct {
		Code         string `json:"code"`
		ErrorDetails *struct {
			Code string `json:"code"`
		} `json:"error_details"`
		Error any `json:"error"`
	}
	if json.Unmarshal([]byte(body), &envelope) != nil {
		return ""
	}
	if envelope.ErrorDetails != nil && envelope.ErrorDetails.Code != "" {
		return strings.ToUpper(envelope.ErrorDetails.Code)
	}
	if envelope.Code != "" {
		return strings.ToUpper(envelope.Code)
	}
	switch v := envelope.Error.(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(v), loopsNotEnabled) {
			return loopsNotEnabled
		}
	case map[string]any:
		if code, ok := v["code"].(string); ok {
			return strings.ToUpper(code)
		}
	}
	return ""
}

func filterSummaries(items []Summary, query string) []Summary {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return items
	}
	out := make([]Summary, 0, len(items))
	for _, item := range items {
		if strings.Contains(strings.ToLower(item.Name), q) || strings.Contains(strings.ToLower(item.ID), q) {
			out = append(out, item)
		}
	}
	return out
}

func filterTemplates(items []Template, opts ListTemplatesOptions) []Template {
	c := strings.ToLower(strings.TrimSpace(opts.Capability))
	out := make([]Template, 0, len(items))
	for _, item := range items {
		if !opts.IncludeUnavailable && item.Available != nil && !*item.Available {
			continue
		}
		if c != "" && !strings.EqualFold(item.Capability, c) && !strings.Contains(strings.ToLower(item.Slug), c) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func decodeSummaries(raw json.RawMessage) ([]Summary, error) {
	raw = unwrapArray(raw, "loops", "automations", "workflows", "items")
	var wire []wireLoop
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode list: %w", err)
	}
	out := make([]Summary, 0, len(wire))
	for _, w := range wire {
		out = append(out, w.toSummary())
	}
	return out, nil
}

func decodeTemplates(raw json.RawMessage) ([]Template, error) {
	raw = unwrapArray(raw, "templates", "items")
	var wire []wireTemplate
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode templates: %w", err)
	}
	out := make([]Template, 0, len(wire))
	for _, w := range wire {
		out = append(out, w.toTemplate())
	}
	return out, nil
}

func decodeDetail(raw json.RawMessage) (*Detail, error) {
	raw = unwrapObject(raw, "loop", "automation", "workflow")
	var w wireLoop
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("decode loop: %w", err)
	}
	detail := &Detail{
		Summary:     w.toSummary(),
		Description: w.Description,
		Throttle:    decodeThrottle(w.Throttle),
		SetupGaps:   setupGaps(w),
		Graph:       graphSummary(w.Graph),
	}
	return detail, nil
}

func unwrapArray(raw json.RawMessage, keys ...string) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		return raw
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	for _, key := range keys {
		if v, ok := obj[key]; ok {
			return v
		}
	}
	return raw
}

// unwrapObject returns the object under the first matching envelope key. A
// body that carries its own "id" is already the bare object, so a loop field
// that happens to share an envelope name is never mistaken for the envelope.
func unwrapObject(raw json.RawMessage, keys ...string) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	if _, ok := obj["id"]; ok {
		return raw
	}
	for _, key := range keys {
		if v, ok := obj[key]; ok && strings.HasPrefix(strings.TrimSpace(string(v)), "{") {
			return v
		}
	}
	return raw
}

type wireLoop struct {
	ID              string          `json:"id"`
	Name            string          `json:"name"`
	Description     string          `json:"description"`
	Status          string          `json:"status"`
	Enabled         *bool           `json:"enabled"`
	ActionMode      string          `json:"action_mode"`
	ActionModeCamel string          `json:"actionMode"`
	LastRun         json.RawMessage `json:"last_run"`
	LastRunCamel    json.RawMessage `json:"lastRun"`
	Throttle        json.RawMessage `json:"throttle"`
	LastRunAt       string          `json:"last_run_at"`
	LastRunAtCamel  string          `json:"lastRunAt"`
	Graph           json.RawMessage `json:"graph"`
	SetupGaps       []string        `json:"setup_gaps"`
	SetupGapsCamel  []string        `json:"setupGaps"`
	Runbook         *RunbookConfig  `json:"runbook"`
	Version         *int64          `json:"version"`
}

func (w wireLoop) toSummary() Summary {
	enabled := false
	if w.Enabled != nil {
		enabled = *w.Enabled
	}
	mode := w.ActionMode
	if mode == "" {
		mode = w.ActionModeCamel
	}
	lastRun := decodeLastRun(firstRaw(w.LastRun, w.LastRunCamel))
	if lastRun == nil {
		started := w.LastRunAt
		if started == "" {
			started = w.LastRunAtCamel
		}
		if started != "" {
			lastRun = &LastRun{StartedAt: started}
		}
	}
	return Summary{
		ID:         w.ID,
		Name:       w.Name,
		Status:     w.Status,
		Enabled:    enabled,
		ActionMode: mode,
		LastRun:    lastRun,
		Runbook:    w.Runbook,
		Version:    w.Version,
	}
}

func firstRaw(a, b json.RawMessage) json.RawMessage {
	if len(a) > 0 && string(a) != "null" {
		return a
	}
	return b
}

func decodeLastRun(raw json.RawMessage) *LastRun {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var wire struct {
		ID              string `json:"id"`
		Status          string `json:"status"`
		StartedAt       string `json:"started_at"`
		StartedAtCamel  string `json:"startedAt"`
		Throttled       bool   `json:"throttled"`
		Skipped         bool   `json:"skipped"`
		SkipReason      string `json:"skip_reason"`
		SkipReasonCamel string `json:"skipReason"`
	}
	// A mistyped field is left zero while the rest still decode, so one bad
	// optional flag from upstream does not erase the whole run.
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(raw, &wire); err != nil && !errors.As(err, &typeErr) {
		return nil
	}
	started := wire.StartedAt
	if started == "" {
		started = wire.StartedAtCamel
	}
	reason := wire.SkipReason
	if reason == "" {
		reason = wire.SkipReasonCamel
	}
	if reason != "" {
		reason = utils.SanitizeUpstreamBody(reason)
	}
	throttled := wire.Throttled || strings.EqualFold(wire.Status, "throttled")
	skipped := wire.Skipped || throttled || strings.EqualFold(wire.Status, "skipped")
	if wire.ID == "" && wire.Status == "" && started == "" && !throttled && !skipped && reason == "" {
		return nil
	}
	return &LastRun{
		ID:         wire.ID,
		Status:     wire.Status,
		StartedAt:  started,
		Throttled:  throttled,
		Skipped:    skipped,
		SkipReason: reason,
	}
}

func decodeThrottle(raw json.RawMessage) *Throttle {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var wire struct {
		Key                string `json:"key"`
		WindowMinutes      int    `json:"window_minutes"`
		WindowMinutesCamel int    `json:"windowMinutes"`
	}
	if json.Unmarshal(raw, &wire) != nil {
		return nil
	}
	window := wire.WindowMinutes
	if window == 0 {
		window = wire.WindowMinutesCamel
	}
	if wire.Key == "" && window == 0 {
		return nil
	}
	return &Throttle{Key: wire.Key, WindowMinutes: window}
}

type wireTemplateInput struct {
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Default  string   `json:"default"`
	Options  []string `json:"options"`
	Example  string   `json:"example"`
	Required bool     `json:"required"`
}

type wireTemplateParamList []TemplateParam

func (p *wireTemplateParamList) UnmarshalJSON(data []byte) error {
	var params []TemplateParam
	if err := json.Unmarshal(data, &params); err == nil {
		*p = params
		return nil
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		return err
	}
	out := make([]TemplateParam, 0, len(names))
	for _, name := range names {
		if name != "" {
			out = append(out, TemplateParam{Name: name})
		}
	}
	*p = out
	return nil
}

type wireTemplateGraph struct {
	Nodes []struct {
		Connector string `json:"connector"`
	} `json:"nodes"`
}

type wireTemplate struct {
	Slug                string                `json:"slug"`
	Name                string                `json:"name"`
	Description         string                `json:"description"`
	RequiredParams      wireTemplateParamList `json:"required_params"`
	RequiredParamsCamel wireTemplateParamList `json:"requiredParams"`
	OptionalParams      wireTemplateParamList `json:"optional_params"`
	OptionalParamsCamel wireTemplateParamList `json:"optionalParams"`
	Inputs              []wireTemplateInput   `json:"inputs"`
	Graph               *wireTemplateGraph    `json:"graph"`
	Connectors          []string              `json:"connectors"`
	Capability          string                `json:"capability"`
	Category            string                `json:"category"`
	Available           *bool                 `json:"available"`
	Reason              string                `json:"reason"`
}

func (w wireTemplate) toTemplate() Template {
	var required, optional []TemplateParam
	if len(w.Inputs) > 0 {
		for _, in := range w.Inputs {
			if in.Name == "" {
				continue
			}
			param := TemplateParam{
				Name:    in.Name,
				Type:    in.Type,
				Default: in.Default,
				Options: in.Options,
				Example: in.Example,
			}
			if in.Required {
				required = append(required, param)
			} else {
				optional = append(optional, param)
			}
		}
	} else {
		required = firstNonEmptyParams(w.RequiredParams, w.RequiredParamsCamel)
		optional = firstNonEmptyParams(w.OptionalParams, w.OptionalParamsCamel)
	}
	connectors := w.Connectors
	if len(connectors) == 0 && w.Graph != nil {
		connectors = graphConnectors(w.Graph)
	}
	capability := w.Capability
	if capability == "" {
		capability = w.Category
	}
	return Template{
		Slug:           w.Slug,
		Name:           w.Name,
		Description:    w.Description,
		RequiredParams: required,
		OptionalParams: optional,
		Connectors:     connectors,
		Capability:     capability,
		Available:      w.Available,
		Reason:         w.Reason,
	}
}

func firstNonEmptyParams(a, b []TemplateParam) []TemplateParam {
	if len(a) > 0 {
		return a
	}
	return b
}

func graphConnectors(g *wireTemplateGraph) []string {
	seen := make(map[string]struct{}, len(g.Nodes))
	out := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		c := strings.TrimSpace(n.Connector)
		if c == "" {
			continue
		}
		if _, ok := seen[c]; !ok {
			seen[c] = struct{}{}
			out = append(out, c)
		}
	}
	sort.Strings(out)
	return out
}

type wireGraph struct {
	Nodes  []map[string]any `json:"nodes"`
	Edges  []map[string]any `json:"edges"`
	Config map[string]any   `json:"config"`
}

func setupGaps(w wireLoop) []string {
	seen := map[string]struct{}{}
	gaps := []string{}
	add := func(msg string) {
		msg = strings.TrimSpace(msg)
		if msg == "" {
			return
		}
		if _, ok := seen[msg]; ok {
			return
		}
		seen[msg] = struct{}{}
		gaps = append(gaps, msg)
	}
	for _, g := range w.SetupGaps {
		add(g)
	}
	for _, g := range w.SetupGapsCamel {
		add(g)
	}
	trimmed := strings.TrimSpace(string(w.Graph))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" || trimmed == "[]" {
		add("graph is empty; create from a template or edit in the Loops UI")
		return gaps
	}
	var graph wireGraph
	if json.Unmarshal(w.Graph, &graph) != nil {
		return gaps
	}
	if len(graph.Nodes) == 0 {
		add("graph is empty; create from a template or edit in the Loops UI")
		return gaps
	}
	hasTrigger := false
	hasKind := false
	for _, node := range graph.Nodes {
		kind, _ := node["kind"].(string)
		typ, _ := node["type"].(string)
		if kind != "" {
			hasKind = true
		}
		if kind == "trigger" || typ == "trigger" {
			hasTrigger = true
		}
		collectNodeGaps(node, add)
	}
	if hasKind && !hasTrigger {
		add("no trigger node configured")
	}
	for _, key := range slices.Sorted(maps.Keys(graph.Config)) {
		if s, ok := graph.Config[key].(string); ok && strings.HasPrefix(s, "replace-with-") {
			add(fmt.Sprintf("config.%s is unset (%s)", key, s))
		}
	}
	return gaps
}

func collectNodeGaps(node map[string]any, add func(string)) {
	id, _ := node["id"].(string)
	connector, _ := node["connector"].(string)
	if connector == "" {
		connector, _ = node["type"].(string)
	}
	action, _ := node["action"].(string)
	for _, mapKey := range []string{"params", "config"} {
		params, _ := node[mapKey].(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(params)) {
			s, ok := params[key].(string)
			if !ok {
				continue
			}
			if strings.HasPrefix(s, "replace-with-") {
				if msg := knownGapMessage(connector, key); msg != "" {
					add(msg)
				} else {
					add(fmt.Sprintf("node %s %s is unset (%s)", id, key, s))
				}
				continue
			}
			if strings.TrimSpace(s) == "" && isRequiredDeliveryField(connector, action, key) {
				add(knownGapMessage(connector, key))
			}
		}
	}
	if ch, ok := node["channel"].(string); ok && strings.EqualFold(connector, "slack") && strings.TrimSpace(ch) == "" {
		add("slack channel is unset")
	}
}

func isRequiredDeliveryField(connector, action, key string) bool {
	c := strings.ToLower(connector)
	switch {
	case c == "slack" && key == "channel":
		return true
	case (c == "email" || c == "last9_email") && key == "to":
		return true
	case c == "github" && action != "" && key == "repo":
		return true
	default:
		return false
	}
}

func knownGapMessage(connector, key string) string {
	c := strings.ToLower(connector)
	switch {
	case c == "slack" && key == "channel":
		return "slack channel is unset"
	case (c == "email" || c == "last9_email") && key == "to":
		return "email recipient is unset"
	case c == "github" && key == "repo":
		return "github repository is unset"
	default:
		return ""
	}
}

func graphSummary(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var graph wireGraph
	if json.Unmarshal(raw, &graph) == nil && (graph.Nodes != nil || graph.Edges != nil) {
		if out := encodeGraphSummary(graph, true); len(out) <= 8<<10 {
			return out
		}
		if out := encodeGraphSummary(graph, false); len(out) <= 8<<10 {
			return out
		}
		return json.RawMessage(`{"truncated":true}`)
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	out, err := json.Marshal(redactValue(v))
	if err != nil || len(out) > 8<<10 {
		return json.RawMessage(`{"truncated":true}`)
	}
	return out
}

func encodeGraphSummary(graph wireGraph, includeDetails bool) json.RawMessage {
	nodes := make([]map[string]any, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if kind, _ := node["kind"].(string); kind == "" {
			if includeDetails {
				if redacted, ok := redactValue(node).(map[string]any); ok {
					delete(redacted, "position")
					nodes = append(nodes, redacted)
					continue
				}
			}
		}
		item := map[string]any{}
		for _, field := range []string{"id", "kind", "type", "label", "connector", "trigger", "action"} {
			if v, ok := node[field]; ok && v != nil && v != "" {
				item[field] = v
			}
		}
		if includeDetails {
			if params, ok := node["params"].(map[string]any); ok && len(params) > 0 {
				item["params"] = redactValue(params)
			}
			if prompt, ok := node["prompt"].(string); ok && prompt != "" {
				item["prompt"] = truncatePrompt(prompt, 240)
			}
		}
		nodes = append(nodes, item)
	}
	edges := make([]map[string]any, 0, len(graph.Edges))
	for _, edge := range graph.Edges {
		item := map[string]any{}
		for _, field := range []string{"id", "source", "target", "delaySeconds"} {
			if v, ok := edge[field]; ok && v != nil && v != "" {
				item[field] = v
			}
		}
		edges = append(edges, item)
	}
	summary := map[string]any{"nodes": nodes, "edges": edges}
	if includeDetails && len(graph.Config) > 0 {
		summary["config"] = redactValue(graph.Config)
	}
	out, err := json.Marshal(summary)
	if err != nil {
		return nil
	}
	return out
}

func truncatePrompt(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func redactValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		redactGenericValue := hasSecretNameValue(t)
		out := make(map[string]any, len(t))
		for k, child := range t {
			if shouldRedact(k, redactGenericValue) {
				out[k] = "[redacted]"
				continue
			}
			out[k] = redactValue(child)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = redactValue(child)
		}
		return out
	default:
		return v
	}
}

func shouldRedact(key string, genericValue bool) bool {
	return IsSecretKey(key) ||
		strings.EqualFold(key, "url") ||
		genericValue && strings.EqualFold(key, "value")
}

func hasSecretNameValue(v map[string]any) bool {
	for key, raw := range v {
		value, ok := raw.(string)
		if ok && (strings.EqualFold(key, "key") || strings.EqualFold(key, "name") || strings.EqualFold(key, "header")) && IsSecretKey(value) {
			return true
		}
	}
	return false
}

// IsSecretKey reports whether a field or key name may hold credential material.
func IsSecretKey(k string) bool {
	lower := strings.ToLower(k)
	for _, needle := range []string{"token", "secret", "password", "authorization", "cookie", "webhook", "api_key", "api-key", "apikey", "credential"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}
