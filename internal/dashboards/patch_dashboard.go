package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
	"unsafe"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apidashboards "last9-mcp/internal/last9api/dashboards"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxPatchDiffChars = 2000
	maxDiffValueChars = 200
)

var knownPatchOps = map[string]bool{
	"add_panel": true, "update_panel": true, "remove_panel": true,
	"move_panel": true, "set_title": true, "set_variable": true,
}

type PatchDashboardArgs struct {
	ID  string             `json:"id" jsonschema:"(Required) Dashboard UUID"`
	Ops []PatchDashboardOp `json:"ops" jsonschema:"(Required) Ordered operations, all must validate"`
}

type PatchDashboardOp struct {
	Op       string         `json:"op" jsonschema:"(Required) add_panel, update_panel, remove_panel, move_panel, set_title or set_variable"`
	PanelID  string         `json:"panel_id,omitempty" jsonschema:"Panel id (update_panel, remove_panel, move_panel)"`
	Panel    map[string]any `json:"panel,omitempty" jsonschema:"add_panel object. Logs use index_type (physical or rehydration) and bare index_name."`
	Fields   map[string]any `json:"fields,omitempty" jsonschema:"update_panel fields, null deletes. Logs use index_type and index_name."`
	Index    *int           `json:"index,omitempty" jsonschema:"Zero-based panel index. Required for move_panel, default append for add_panel."`
	Title    string         `json:"title,omitempty" jsonschema:"New dashboard name (set_title)"`
	Variable map[string]any `json:"variable,omitempty" jsonschema:"set_variable upserts by target"`
}

type patchChange struct {
	Op      string                 `json:"op"`
	PanelID string                 `json:"panel_id,omitempty"`
	Name    string                 `json:"name,omitempty"`
	Index   *int                   `json:"index,omitempty"`
	From    *int                   `json:"from,omitempty"`
	To      *int                   `json:"to,omitempty"`
	Target  string                 `json:"target,omitempty"`
	Action  string                 `json:"action,omitempty"`
	Before  json.RawMessage        `json:"before,omitempty"`
	After   json.RawMessage        `json:"after,omitempty"`
	Fields  map[string]fieldChange `json:"fields,omitempty"`
	// NotStored lists panel keys that were sent but are absent from the stored panel;
	// NotRemoved lists keys removed with null that the stored panel still has.
	NotStored  []string `json:"not_stored,omitempty"`
	NotRemoved []string `json:"not_removed,omitempty"`

	added map[string]any
}

type fieldChange struct {
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
}

type patchDiff struct {
	DashboardID string        `json:"dashboard_id"`
	Changes     []patchChange `json:"changes"`
	Note        string        `json:"note,omitempty"`
}

func NewPatchDashboardHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, PatchDashboardArgs) (*mcp.CallToolResult, any, error) {
	dlBuilder := deeplink.NewBuilderForConfig(cfg)
	return func(ctx context.Context, _ *mcp.CallToolRequest, args PatchDashboardArgs) (*mcp.CallToolResult, any, error) {
		if err := validateID(args.ID); err != nil {
			return nil, nil, err
		}
		if err := validatePatchOps(args.Ops); err != nil {
			return nil, nil, err
		}
		if _, err := resolveRegion(cfg, ""); err != nil {
			return nil, nil, err
		}

		unlock, err := lockDashboard(ctx, args.ID)
		if err != nil {
			return nil, nil, err
		}
		defer unlock()
		api := last9api.NewClient(client, cfg)
		current, err := apidashboards.GetDashboard(ctx, api, args.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("%w; nothing was written", mapDashboardFetchError(args.ID, err))
		}
		if current.Dashboard == nil {
			return nil, nil, errors.New("get dashboard returned no dashboard object; nothing was written")
		}
		lock := dashboardLockOf(current.Dashboard)
		if lock.locked() {
			return lockedResult(lock), nil, nil
		}

		dropDashboardVariableDefaults(current.Dashboard)
		changes, err := applyPatchOps(current.Dashboard, args.Ops)
		if err != nil {
			return nil, nil, err
		}
		if len(changes) == 0 {
			return patchResult(dlBuilder, patchDiff{DashboardID: args.ID, Changes: changes,
				Note: "the dashboard already matches every op; nothing was written"}), nil, nil
		}
		touched := touchedPanels(current.Dashboard, changes)
		changeNote := bucketDashboardTimeCharts(current.Dashboard, touched)
		if err := checkPanelRules(current.Dashboard, touched); err != nil {
			return nil, nil, err
		}

		dashboard, err := json.Marshal(current.Dashboard)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to marshal dashboard: %w", err)
		}
		payload, err := marshalDashboardRequest(DashboardRequest{Dashboard: dashboard, Metadata: current.Metadata})
		if err != nil {
			return nil, nil, err
		}
		if _, err := apidashboards.UpdateDashboard(ctx, api, args.ID, payload); err != nil {
			if upstreamLockedRefusal(err) {
				return lockedResult(lock), nil, nil
			}
			if isForbidden(err) {
				return forbiddenWriteResult(err, upstreamBuiltInReadonlyRefusal(err)), nil, nil
			}
			return nil, nil, mapDashboardAPIError(err)
		}

		diff := patchDiff{DashboardID: args.ID, Changes: changes}
		// The API silently drops panel keys it does not know, so the diff is checked
		// against a re-read rather than trusted as sent.
		stored, err := apidashboards.GetDashboard(ctx, api, args.ID)
		if err != nil || stored.Dashboard == nil {
			diff.Note = "written, but re-reading the dashboard failed, so changes show what was sent; get_dashboard shows what was stored"
		} else {
			diff.Note = reconcileStored(changes, current.Dashboard, stored.Dashboard)
		}
		diff.Note = strings.TrimSpace(diff.Note + " " + changeNote)
		return patchResult(dlBuilder, diff), nil, nil
	}
}

// lockDashboard is held from the read through the PUT, so a concurrent patch of this
// dashboard cannot write back the version this call read, dropping its changes.
func lockDashboard(ctx context.Context, id string) (unlock func(), err error) {
	unlock, err = utils.LockKey(ctx, "dashboard:"+utils.FoldKey(id))
	if err != nil {
		return nil, fmt.Errorf("another patch_dashboard call was still changing dashboard %s; nothing was written: %w", id, err)
	}
	return unlock, nil
}

func patchResult(dlBuilder *deeplink.Builder, diff patchDiff) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: renderPatchDiff(diff)}},
		Meta:    deeplink.ToMeta(dlBuilder.BuildDashboardLink(diff.DashboardID)),
	}
}

// PreparePatchDashboardArguments turns each op's expr arrays into their strings before
// the SDK decodes ops into float64 maps, which would round large numbers in filters.
func PreparePatchDashboardArguments(args json.RawMessage) (json.RawMessage, error) {
	var doc map[string]any
	if decodeJSON(args, &doc) != nil {
		return args, nil
	}
	ops, _ := doc["ops"].([]any)
	for _, raw := range ops {
		op, _ := raw.(map[string]any)
		stringifyPipelines(map[string]any{"panels": []any{op["panel"], op["fields"]}})
	}
	return encodeJSON(doc), nil
}

// validatePatchOps checks what needs no dashboard, so a malformed op costs no API call.
// It also drops the round-trip defaults of a set_variable variable before checking it.
func validatePatchOps(ops []PatchDashboardOp) error {
	if len(ops) == 0 {
		return errors.New("ops must contain at least one op")
	}
	for i, op := range ops {
		stringifyPipelines(map[string]any{"panels": []any{op.Panel, op.Fields}})
		if err := validatePatchOp(op); err != nil {
			return opError(i, op, err)
		}
	}
	return nil
}

func validatePatchOp(op PatchDashboardOp) error {
	switch op.Op {
	case "add_panel":
		if op.Panel == nil {
			return errors.New("panel is required")
		}
		if err := checkQueriesQueryTypes(op.Panel["queries"]); err != nil {
			return err
		}
		if problems := checkPanelShape(op.Panel, "panel"); len(problems) > 0 {
			return errors.New(strings.Join(problems, "; "))
		}
	case "update_panel":
		if op.PanelID == "" {
			return errors.New("panel_id is required")
		}
		if len(op.Fields) == 0 {
			return errors.New("fields is required")
		}
		if _, ok := op.Fields["id"]; ok {
			return errors.New("fields must not change id; remove_panel then add_panel instead")
		}
		return checkQueriesQueryTypes(op.Fields["queries"])
	case "remove_panel":
		if op.PanelID == "" {
			return errors.New("panel_id is required")
		}
	case "move_panel":
		if op.PanelID == "" {
			return errors.New("panel_id is required")
		}
		if op.Index == nil {
			return errors.New("index is required")
		}
	case "set_title":
		if strings.TrimSpace(op.Title) == "" {
			return errors.New("title is required")
		}
	case "set_variable":
		dropVariableDefaults(op.Variable)
		return validateDashboardVariable(op.Variable, "variable")
	default:
		return fmt.Errorf("unknown op %q; use add_panel, update_panel, remove_panel, move_panel, set_title or set_variable", op.Op)
	}
	return nil
}

func opError(i int, op PatchDashboardOp, err error) error {
	prefix := fmt.Sprintf("ops[%d]", i)
	if knownPatchOps[op.Op] {
		prefix += " (" + op.Op + ")"
	}
	return fmt.Errorf("%s: %w; nothing was written", prefix, err)
}

type panelIndex struct {
	panels   []any
	byID     map[string]int
	hasDupes bool
	dirty    bool
}

func newPanelIndex(panels []any) *panelIndex {
	idx := &panelIndex{panels: panels}
	idx.rebuild()
	return idx
}

func (p *panelIndex) rebuild() {
	if p.byID == nil {
		p.byID = make(map[string]int, len(p.panels))
	} else {
		clear(p.byID)
	}
	p.hasDupes = false
	for i, raw := range p.panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, ok := panel["id"].(string)
		if !ok || id == "" {
			continue
		}
		if _, exists := p.byID[id]; exists {
			p.hasDupes = true
			continue
		}
		p.byID[id] = i
	}
	p.dirty = false
}

func (p *panelIndex) find(id string) int {
	if id == "" {
		return findPanel(p.panels, id)
	}
	if p.dirty {
		p.rebuild()
	}
	if at, ok := p.byID[id]; ok {
		return at
	}
	return -1
}

func (p *panelIndex) updateRange(lo, hi int) {
	if p.hasDupes {
		p.dirty = true
		return
	}
	for i := lo; i < hi; i++ {
		if panel, ok := p.panels[i].(map[string]any); ok {
			if id, ok := panel["id"].(string); ok && id != "" {
				p.byID[id] = i
			}
		}
	}
}

func applyPatchOps(doc map[string]any, ops []PatchDashboardOp) ([]patchChange, error) {
	panels, _ := doc["panels"].([]any)
	idx := newPanelIndex(panels)
	changes := make([]patchChange, 0, len(ops))
	for i, op := range ops {
		change, changed, err := applyPatchOp(doc, idx, op)
		if err != nil {
			return nil, opError(i, op, err)
		}
		if changed {
			changes = append(changes, change)
		}
	}
	return changes, nil
}

// applyPatchOp reports changed=false for an op the dashboard already satisfies, so it
// neither shows up in the diff nor causes a write.
func applyPatchOp(doc map[string]any, idx *panelIndex, op PatchDashboardOp) (change patchChange, changed bool, err error) {
	change = patchChange{Op: op.Op, PanelID: op.PanelID}
	switch op.Op {
	case "add_panel":
		id, _ := op.Panel["id"].(string)
		if id != "" && idx.find(id) >= 0 {
			return change, false, fmt.Errorf("a panel with id %q already exists; use update_panel", id)
		}
		at := len(idx.panels)
		if op.Index != nil {
			at = *op.Index
		}
		if at < 0 || at > len(idx.panels) {
			return change, false, fmt.Errorf("index %d out of range 0..%d", at, len(idx.panels))
		}
		idx.panels = slices.Insert(idx.panels, at, any(op.Panel))
		doc["panels"] = idx.panels
		if !idx.dirty {
			if at == len(idx.panels)-1 {
				if id != "" {
					idx.byID[id] = at
				}
			} else {
				idx.updateRange(at, len(idx.panels))
			}
		}
		change.PanelID, change.Index, change.added = id, &at, op.Panel
	case "update_panel", "remove_panel", "move_panel":
		at := idx.find(op.PanelID)
		if at < 0 {
			return change, false, fmt.Errorf("no panel with id %q; get_dashboard lists panel ids", op.PanelID)
		}
		panel, _ := idx.panels[at].(map[string]any)
		switch op.Op {
		case "update_panel":
			change.Fields = updatePanelFields(panel, op.Fields)
			return change, len(change.Fields) > 0, nil
		case "remove_panel":
			name, _ := panel["name"].(string)
			change.Name = truncateDiffText(name)
			idx.panels = slices.Delete(idx.panels, at, at+1)
			doc["panels"] = idx.panels
			if idx.hasDupes {
				idx.dirty = true
			} else if !idx.dirty {
				delete(idx.byID, op.PanelID)
				idx.updateRange(at, len(idx.panels))
			}
		case "move_panel":
			to := *op.Index
			if to < 0 || to >= len(idx.panels) {
				return change, false, fmt.Errorf("index %d out of range 0..%d", to, len(idx.panels)-1)
			}
			change.From, change.To = &at, &to
			if at == to {
				return change, false, nil
			}
			if at < to {
				copy(idx.panels[at:to], idx.panels[at+1:to+1])
				idx.panels[to] = panel
				if !idx.dirty {
					idx.updateRange(at, to+1)
				}
			} else {
				copy(idx.panels[to+1:at+1], idx.panels[to:at])
				idx.panels[to] = panel
				if !idx.dirty {
					idx.updateRange(to, at+1)
				}
			}
		}
	case "set_title":
		before := doc["name"]
		change.Before, change.After = diffValue(before), diffValue(op.Title)
		doc["name"] = op.Title
		return change, before != op.Title, nil
	case "set_variable":
		change.Target, change.Action = setVariable(doc, op.Variable)
		return change, change.Action != "unchanged", nil
	}
	return change, true, nil
}

// touchedPanels selects the panels the ops added or updated, so a stored panel the
// API once accepted never blocks an op that leaves it alone.
func touchedPanels(doc map[string]any, changes []patchChange) func(int) bool {
	updated := map[string]bool{}
	var added []uintptr
	for _, c := range changes {
		switch c.Op {
		case "update_panel":
			updated[c.PanelID] = true
		case "add_panel":
			added = append(added, reflect.ValueOf(c.added).Pointer())
		}
	}
	panels, _ := doc["panels"].([]any)
	return func(i int) bool {
		panel, _ := panels[i].(map[string]any)
		id, _ := panel["id"].(string)
		return id != "" && updated[id] || slices.Contains(added, reflect.ValueOf(panel).Pointer())
	}
}

func findPanel(panels []any, id string) int {
	for i, raw := range panels {
		if panel, ok := raw.(map[string]any); ok && panel["id"] == id {
			return i
		}
	}
	return -1
}

func updatePanelFields(panel map[string]any, fields map[string]any) map[string]fieldChange {
	changed := map[string]fieldChange{}
	for key, value := range fields {
		before, had := panel[key]
		if !had && value == nil || had && value != nil && reflect.DeepEqual(before, value) {
			continue
		}
		fc := fieldChange{}
		if had {
			fc.Before = diffValue(before)
		}
		if value == nil {
			delete(panel, key)
		} else {
			panel[key] = value
			fc.After = diffValue(value)
		}
		changed[key] = fc
	}
	return changed
}

func reconcileStored(changes []patchChange, sent, stored map[string]any) (note string) {
	sentPanels, _ := sent["panels"].([]any)
	storedPanels, _ := stored["panels"].([]any)
	sentByID := indexPanelsByID(sentPanels)
	storedByID := indexPanelsByID(storedPanels)
	var sentPtrIndex map[unsafe.Pointer]int

	var notStored, notRemoved bool
	for i := range changes {
		c := &changes[i]
		sentPanel := sentByID[c.PanelID]
		if c.Op == "add_panel" {
			sentPanel = c.added
			if c.PanelID == "" && len(sentPanels) == len(storedPanels) {
				if sentPtrIndex == nil {
					sentPtrIndex = indexPanelsByPtr(sentPanels)
				}
				c.PanelID = assignedPanelID(sentPtrIndex, sentByID, storedPanels, c.added)
			}
		}
		if c.PanelID == "" || sentPanel == nil || (c.Op != "update_panel" && c.Op != "add_panel") {
			continue
		}
		storedPanel := storedByID[c.PanelID]
		keys := slices.Sorted(maps.Keys(c.Fields))
		if c.Op == "add_panel" {
			keys = slices.Sorted(maps.Keys(sentPanel))
		}
		for _, key := range keys {
			sentValue, sentHas := sentPanel[key]
			storedValue, storedHas := storedPanel[key]
			if sentHas && !storedHas {
				c.NotStored = append(c.NotStored, key)
				delete(c.Fields, key)
			} else if !sentHas && storedHas {
				c.NotRemoved = append(c.NotRemoved, key)
				delete(c.Fields, key)
			} else if fc, ok := c.Fields[key]; ok && storedHas && !reflect.DeepEqual(sentValue, storedValue) {
				fc.After = diffValue(storedValue)
				c.Fields[key] = fc
			}
		}
		notStored = notStored || len(c.NotStored) > 0
		notRemoved = notRemoved || len(c.NotRemoved) > 0
	}
	switch {
	case notStored && notRemoved:
		return "not_stored lists keys the dashboard API did not keep, not_removed keys it kept or restored to a default; get_dashboard shows the stored panel"
	case notStored:
		return "not_stored lists keys the dashboard API did not keep; get_dashboard shows the stored panel"
	case notRemoved:
		return "not_removed lists keys the dashboard API kept or restored to a default; get_dashboard shows the stored panel"
	}
	return ""
}

func indexPanelsByID(panels []any) map[string]map[string]any {
	index := make(map[string]map[string]any, len(panels))
	for _, raw := range panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, ok := panel["id"].(string)
		if !ok || id == "" {
			continue
		}
		if _, exists := index[id]; !exists {
			index[id] = panel
		}
	}
	return index
}

func indexPanelsByPtr(panels []any) map[unsafe.Pointer]int {
	index := make(map[unsafe.Pointer]int, len(panels))
	for i, raw := range panels {
		m, ok := raw.(map[string]any)
		if !ok || m == nil {
			continue
		}
		ptr := reflect.ValueOf(m).UnsafePointer()
		if _, exists := index[ptr]; !exists {
			index[ptr] = i
		}
	}
	return index
}

// assignedPanelID returns the id the API gave a panel sent without one. Panels are matched
// by position, so it gives up unless the stored panel at that position is a new one.
func assignedPanelID(sentPtrIndex map[unsafe.Pointer]int, sentByID map[string]map[string]any, storedPanels []any, panel map[string]any) string {
	if panel == nil {
		return ""
	}
	i, ok := sentPtrIndex[reflect.ValueOf(panel).UnsafePointer()]
	if !ok {
		return ""
	}
	storedPanel, _ := storedPanels[i].(map[string]any)
	if id, _ := storedPanel["id"].(string); id != "" && sentByID[id] == nil {
		return id
	}
	return ""
}

func setVariable(doc map[string]any, variable map[string]any) (target, action string) {
	target, _ = variable["target"].(string)
	variables, _ := doc["variables"].([]any)
	for i, raw := range variables {
		if existing, ok := raw.(map[string]any); ok && existing["target"] == target {
			if reflect.DeepEqual(existing, variable) {
				return target, "unchanged"
			}
			variables[i] = variable
			return target, "updated"
		}
	}
	doc["variables"] = append(variables, variable)
	return target, "added"
}

// diffValue renders v as compact JSON, shortened in place when it is long so one changed
// query cannot blow the diff past maxPatchDiffChars while the value keeps its JSON type.
func diffValue(v any) json.RawMessage {
	raw := marshalNoEscape(v)
	if len(raw) <= maxDiffValueChars {
		return raw
	}
	return marshalNoEscape(shrinkValue(v, maxDiffValueChars))
}

func shrinkValue(v any, budget int) any {
	child := budget / 4
	switch v := v.(type) {
	case string:
		return truncateText(v, budget)
	case []any:
		out := []any{}
		for i, elem := range v {
			if budget <= 0 {
				return append(out, fmt.Sprintf("… %d more", len(v)-i))
			}
			short := shrinkValue(elem, min(budget, child))
			out = append(out, short)
			budget -= len(marshalNoEscape(short)) + 1
		}
		return out
	case map[string]any:
		out := map[string]any{}
		keys := slices.Sorted(maps.Keys(v))
		for i, key := range keys {
			if budget <= 0 {
				out["…"] = fmt.Sprintf("%d more keys", len(keys)-i)
				break
			}
			short := shrinkValue(v[key], min(budget, child))
			out[key] = short
			budget -= len(key) + len(marshalNoEscape(short)) + 4
		}
		return out
	}
	return v
}

func truncateDiffText(s string) string {
	return truncateText(s, maxDiffValueChars)
}

func truncateText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := max(limit, 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func renderPatchDiff(diff patchDiff) string {
	text := string(marshalNoEscape(diff))
	if len(text) <= maxPatchDiffChars {
		return text
	}
	for i := range diff.Changes {
		diff.Changes[i].Before, diff.Changes[i].After = nil, nil
		for key := range diff.Changes[i].Fields {
			diff.Changes[i].Fields[key] = fieldChange{}
		}
	}
	const omitted = "before/after values omitted to keep the diff short; get_dashboard shows the result"
	if diff.Note == "" {
		diff.Note = omitted
	} else {
		diff.Note += "; " + omitted
	}
	return string(marshalNoEscape(diff))
}

func marshalNoEscape(v any) json.RawMessage {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSpace(buf.Bytes())
}
