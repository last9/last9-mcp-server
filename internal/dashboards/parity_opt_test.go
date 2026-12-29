package dashboards

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNormalizeEscapedHTML_Cases(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain unchanged", `{"name":"plain"}`, `{"name":"plain"}`},
		{"lowercase escapes", `{"name":"a\u003cb\u003ec\u0026d"}`, `{"name":"a<b>c&d"}`},
		{"uppercase hex escapes", `{"name":"a\u003Cb\u003Ec\u0026d"}`, `{"name":"a<b>c&d"}`},
		{"escape at end", `{"name":"\u003c"}`, `{"name":"<"}`},
		{"double backslash literal", `{"name":"\\u003c"}`, `{"name":"\\u003c"}`},
		{"invalid json with escape", `{\u003c`, `{\u003c`},
		{"non-html escape unchanged", `{"name":"\u0041"}`, `{"name":"\u0041"}`},
		{"uppercase U invalid json unchanged", `{"name":"\U003c"}`, `{"name":"\U003c"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(normalizeEscapedHTML([]byte(tt.in))); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestListDashboards_RoundTripperHTMLEscapingAndCursor(t *testing.T) {
	body := benchmarkDashboardListBody(t, 250)
	client := &http.Client{Transport: staticBodyTransport{body: body}}
	handler := NewListDashboardsHandler(client, testDashboardConfig("https://example.invalid"))

	limit := maxListDashboardsLimit
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ListDashboardsArgs{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, `\u003c`) || strings.Contains(text, `\u003e`) || strings.Contains(text, `\u0026`) {
		t.Fatalf("escaped HTML found in output: %.200s", text)
	}
	if !strings.Contains(text, `R&D <prod>`) {
		t.Fatalf("literal HTML characters missing: %.200s", text)
	}
	if len(text) >= listDashboardsResponseBound {
		t.Fatalf("response size %d >= bound %d", len(text), listDashboardsResponseBound)
	}

	var first struct {
		Dashboards []dashboardSummary `json:"dashboards"`
		Total      int                `json:"total"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(text), &first); err != nil {
		t.Fatal(err)
	}
	if first.Total != 250 || first.NextCursor == "" || len(first.Dashboards) == 0 {
		t.Fatalf("unexpected first page: total=%d count=%d cursor=%q", first.Total, len(first.Dashboards), first.NextCursor)
	}
	for _, d := range first.Dashboards {
		if !strings.HasPrefix(d.URL, "https://example.invalid/v2/organizations/test-org/dashboards/") {
			t.Fatalf("unexpected url %q", d.URL)
		}
	}

	res2, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ListDashboardsArgs{Limit: &limit, Cursor: first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	var second struct {
		Dashboards []dashboardSummary `json:"dashboards"`
		Total      int                `json:"total"`
		NextCursor string             `json:"next_cursor"`
	}
	if err := json.Unmarshal([]byte(res2.Content[0].(*mcp.TextContent).Text), &second); err != nil {
		t.Fatal(err)
	}
	if second.Total != 250 || len(first.Dashboards)+len(second.Dashboards) > 250 {
		t.Fatalf("unexpected second page: total=%d first=%d second=%d", second.Total, len(first.Dashboards), len(second.Dashboards))
	}
	if first.Dashboards[len(first.Dashboards)-1].ID == second.Dashboards[0].ID {
		t.Fatalf("duplicate boundary dashboard %q", second.Dashboards[0].ID)
	}
}

func TestApplyPatchOps_DuplicatePanelIDs(t *testing.T) {
	doc := map[string]any{
		"panels": []any{
			map[string]any{"id": "dup", "name": "first"},
			map[string]any{"id": "mid", "name": "middle"},
			map[string]any{"id": "dup", "name": "second"},
		},
	}
	zero := 0
	ops := []PatchDashboardOp{
		{Op: "update_panel", PanelID: "dup", Fields: map[string]any{"name": "first-updated"}},
		{Op: "move_panel", PanelID: "mid", Index: &zero},
		{Op: "remove_panel", PanelID: "dup"},
		{Op: "update_panel", PanelID: "dup", Fields: map[string]any{"name": "second-updated"}},
	}
	changes, err := applyPatchOps(doc, ops)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 4 {
		t.Fatalf("changes = %d, want 4", len(changes))
	}
	panels := doc["panels"].([]any)
	if len(panels) != 2 {
		t.Fatalf("panels len = %d, want 2", len(panels))
	}
	if got := panels[0].(map[string]any)["name"]; got != "middle" {
		t.Fatalf("panel[0] name = %v, want middle", got)
	}
	if got := panels[1].(map[string]any)["name"]; got != "second-updated" {
		t.Fatalf("panel[1] name = %v, want second-updated", got)
	}
}

func TestApplyPatchOps_InsertAndMoveAndRemoveParity(t *testing.T) {
	doc := map[string]any{
		"panels": []any{
			map[string]any{"id": "a", "name": "A"},
			map[string]any{"id": "b", "name": "B"},
			map[string]any{"id": "c", "name": "C"},
		},
	}
	zero, two := 0, 2
	ops := []PatchDashboardOp{
		{Op: "add_panel", Panel: map[string]any{"id": "x", "name": "X"}, Index: &zero},
		{Op: "move_panel", PanelID: "x", Index: &two},
		{Op: "move_panel", PanelID: "x", Index: &two},
		{Op: "move_panel", PanelID: "c", Index: &zero},
		{Op: "remove_panel", PanelID: "b"},
		{Op: "update_panel", PanelID: "x", Fields: map[string]any{"name": "X2"}},
	}
	changes, err := applyPatchOps(doc, ops)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 5 {
		t.Fatalf("changes = %d, want 5 (no-op move omitted)", len(changes))
	}
	if got, want := panelIDs(doc), []string{"c", "a", "x"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if got := doc["panels"].([]any)[2].(map[string]any)["name"]; got != "X2" {
		t.Fatalf("x name = %v, want X2", got)
	}
}

func TestReconcileStored_IDLessAddPanelEdgeCases(t *testing.T) {
	noID := map[string]any{"name": "New"}
	existing := map[string]any{"id": "p1", "name": "Old"}
	sent := map[string]any{"panels": []any{existing, noID}}

	t.Run("assigns new id", func(t *testing.T) {
		stored := map[string]any{"panels": []any{
			map[string]any{"id": "p1", "name": "Old"},
			map[string]any{"id": "gen-1", "name": "New"},
		}}
		changes := []patchChange{{Op: "add_panel", added: noID}}
		reconcileStored(changes, sent, stored)
		if changes[0].PanelID != "gen-1" {
			t.Fatalf("PanelID = %q, want gen-1", changes[0].PanelID)
		}
	})

	t.Run("ignores id already present in sent", func(t *testing.T) {
		stored := map[string]any{"panels": []any{
			map[string]any{"id": "p1", "name": "Old"},
			map[string]any{"id": "p1", "name": "New"},
		}}
		changes := []patchChange{{Op: "add_panel", added: noID}}
		reconcileStored(changes, sent, stored)
		if changes[0].PanelID != "" {
			t.Fatalf("PanelID = %q, want empty", changes[0].PanelID)
		}
	})

	t.Run("ignores mismatched panel count", func(t *testing.T) {
		stored := map[string]any{"panels": []any{map[string]any{"id": "gen-1", "name": "New"}}}
		changes := []patchChange{{Op: "add_panel", added: noID}}
		reconcileStored(changes, sent, stored)
		if changes[0].PanelID != "" {
			t.Fatalf("PanelID = %q, want empty", changes[0].PanelID)
		}
	})
}

func TestPreviewPanelDiff_EdgeCases(t *testing.T) {
	before := map[string]any{
		"panels": []any{
			map[string]any{"id": "p1", "name": "A"},
			map[string]any{"id": "p2", "name": "B"},
			map[string]any{"id": "", "name": "Empty"},
			map[string]any{"name": "Missing"},
		},
	}
	after := map[string]any{
		"panels": []any{
			map[string]any{"id": "p1", "name": "A"},
			map[string]any{"id": "", "name": "EmptyStillHere"},
			map[string]any{"id": "p3", "name": "New"},
		},
	}
	diff := previewPanelDiff(before, after, nil)
	if len(diff.PanelsAdded) != 2 || diff.PanelsAdded[0].ID != "" || diff.PanelsAdded[1].ID != "p3" {
		t.Fatalf("PanelsAdded = %+v", diff.PanelsAdded)
	}
	if len(diff.PanelsChanged) != 0 {
		t.Fatalf("PanelsChanged = %+v, want empty", diff.PanelsChanged)
	}
	if len(diff.PanelsRemoved) != 1 || diff.PanelsRemoved[0].ID != "p2" {
		t.Fatalf("PanelsRemoved = %+v, want [p2]", diff.PanelsRemoved)
	}
}

func TestDefaultPanelVersions_UnchangedPreservesBytes(t *testing.T) {
	in := json.RawMessage(`{"z":1,"panels":[{"id":"p1","version":2},{"id":"s1","visualization":{"type":"section"}}]}`)
	out, err := defaultPanelVersions(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(in) {
		t.Fatalf("got %s, want unchanged %s", out, in)
	}
}
