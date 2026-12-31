package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type staticBodyTransport struct {
	body []byte
}

func (t staticBodyTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(t.body)),
	}, nil
}

func benchmarkDashboardListBody(tb testing.TB, n int) []byte {
	tb.Helper()
	rows := make([]map[string]any, n)
	for i := range rows {
		name := fmt.Sprintf("Team %04d R&D <prod> service overview ", i)
		name += strings.Repeat("x", max(0, 60-len(name)))
		rows[i] = map[string]any{
			"id":         fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
			"name":       name,
			"created_by": fmt.Sprintf("someone.with.a.long.address-%04d@example.com", i),
			"updated_at": strconv.Itoa(1793683205 - i),
			"tags":       []string{"production", "kubernetes", "golden-signals", "team-platform", "slo"},
			"readonly":   i%7 == 0,
		}
	}
	body, err := json.Marshal(rows)
	if err != nil {
		tb.Fatal(err)
	}
	return body
}

func BenchmarkListDashboards(b *testing.B) {
	for _, n := range []int{1000, 5000} {
		body := benchmarkDashboardListBody(b, n)
		client := &http.Client{Transport: staticBodyTransport{body: body}}
		handler := NewListDashboardsHandler(client, testDashboardConfig("https://example.invalid"))
		ctx := context.Background()

		b.Run(fmt.Sprintf("N=%d/single_page", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				res, _, err := handler(ctx, &mcp.CallToolRequest{}, ListDashboardsArgs{})
				if err != nil {
					b.Fatal(err)
				}
				if len(res.Content) == 0 {
					b.Fatal("empty content")
				}
			}
		})

		b.Run(fmt.Sprintf("N=%d/cursor_walk", n), func(b *testing.B) {
			limit := maxListDashboardsLimit
			b.ReportAllocs()
			for b.Loop() {
				cursor := ""
				for {
					res, _, err := handler(ctx, &mcp.CallToolRequest{}, ListDashboardsArgs{Limit: &limit, Cursor: cursor})
					if err != nil {
						b.Fatal(err)
					}
					var page struct {
						NextCursor string `json:"next_cursor"`
					}
					if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &page); err != nil {
						b.Fatal(err)
					}
					if page.NextCursor == "" {
						break
					}
					cursor = page.NextCursor
				}
			}
		})
	}
}

func BenchmarkNormalizeEscapedHTML(b *testing.B) {
	plain := []byte(`{"dashboard":{"name":"` + strings.Repeat("a", 100*1024) + `"}}`)
	escaped := []byte(`{"dashboard":{"name":"` + strings.Repeat(`a\u0026b`, 17*1024) + `"}}`)

	b.Run("no_escapes_100kb", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out := normalizeEscapedHTML(plain)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("with_escapes_100kb", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out := normalizeEscapedHTML(escaped)
			if len(out) == 0 {
				b.Fatal("empty")
			}
		}
	})
}

func benchmarkPanels(n int) []any {
	panels := make([]any, n)
	for i := range n {
		panels[i] = map[string]any{
			"id":            fmt.Sprintf("p-%04d", i),
			"name":          fmt.Sprintf("Panel %04d", i),
			"version":       float64(1),
			"visualization": map[string]any{"type": "timeseries"},
			"queries":       []any{map[string]any{"name": "A", "expr": "rate(http_requests_total[5m])"}},
		}
	}
	return panels
}

func clonePanelDoc(src map[string]any) map[string]any {
	srcPanels := src["panels"].([]any)
	dstPanels := make([]any, len(srcPanels))
	for i, raw := range srcPanels {
		dstPanels[i] = maps.Clone(raw.(map[string]any))
	}
	dst := maps.Clone(src)
	dst["panels"] = dstPanels
	return dst
}

func benchmarkPatchOps(panelCount int, mixed bool) []PatchDashboardOp {
	ops := make([]PatchDashboardOp, 0, 100)
	if !mixed {
		for i := range 100 {
			id := fmt.Sprintf("p-%04d", (i*17+panelCount/2)%panelCount)
			ops = append(ops, PatchDashboardOp{
				Op:      "update_panel",
				PanelID: id,
				Fields:  map[string]any{"description": fmt.Sprintf("updated-%d", i)},
			})
		}
		return ops
	}
	for i := range 80 {
		id := fmt.Sprintf("p-%04d", (i*13+panelCount/2)%panelCount)
		ops = append(ops, PatchDashboardOp{
			Op:      "update_panel",
			PanelID: id,
			Fields:  map[string]any{"description": fmt.Sprintf("updated-%d", i)},
		})
	}
	for i := range 10 {
		ops = append(ops, PatchDashboardOp{
			Op: "add_panel",
			Panel: map[string]any{
				"id":   fmt.Sprintf("new-%04d", i),
				"name": fmt.Sprintf("New %04d", i),
			},
		})
	}
	for i := range 5 {
		idx := (i * 3) % panelCount
		ops = append(ops, PatchDashboardOp{
			Op:      "move_panel",
			PanelID: fmt.Sprintf("p-%04d", panelCount-1-i),
			Index:   &idx,
		})
	}
	for i := range 5 {
		ops = append(ops, PatchDashboardOp{
			Op:      "remove_panel",
			PanelID: fmt.Sprintf("p-%04d", panelCount/2+i),
		})
	}
	return ops
}

func BenchmarkApplyPatchOps(b *testing.B) {
	for _, p := range []int{50, 200, 1000} {
		base := map[string]any{"id": "dash-1", "name": "Bench", "panels": benchmarkPanels(p)}
		for _, tc := range []struct {
			name  string
			mixed bool
		}{
			{name: "100_updates", mixed: false},
			{name: "100_mixed", mixed: true},
		} {
			ops := benchmarkPatchOps(p, tc.mixed)
			b.Run(fmt.Sprintf("P=%d/%s", p, tc.name), func(b *testing.B) {
				b.ReportAllocs()
				for range b.N {
					b.StopTimer()
					doc := clonePanelDoc(base)
					b.StartTimer()
					changes, err := applyPatchOps(doc, ops)
					if err != nil {
						b.Fatal(err)
					}
					if len(changes) != len(ops) {
						b.Fatalf("changes = %d, want %d", len(changes), len(ops))
					}
				}
			})
		}
	}
}

func BenchmarkPreviewPanelDiff(b *testing.B) {
	for _, p := range []int{50, 200, 1000} {
		before := map[string]any{"panels": benchmarkPanels(p)}
		after := clonePanelDoc(before)
		afterPanels := after["panels"].([]any)
		for i := range 5 {
			panel := afterPanels[(i*7)%p].(map[string]any)
			panel["description"] = "changed"
		}
		afterPanels = append(afterPanels[:p-2],
			map[string]any{"id": "added-1", "name": "Added 1"},
			map[string]any{"id": "added-2", "name": "Added 2"},
		)
		after["panels"] = afterPanels

		b.Run(fmt.Sprintf("P=%d", p), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				diff := previewPanelDiff(before, after, nil)
				if len(diff.PanelsAdded) != 2 || len(diff.PanelsRemoved) != 2 || len(diff.PanelsChanged) != 5 {
					b.Fatalf("unexpected diff counts: added=%d removed=%d changed=%d",
						len(diff.PanelsAdded), len(diff.PanelsRemoved), len(diff.PanelsChanged))
				}
			}
		})
	}
}

func BenchmarkReconcileStored(b *testing.B) {
	for _, p := range []int{50, 200, 1000} {
		sent := map[string]any{"panels": benchmarkPanels(p)}
		ops := benchmarkPatchOps(p, false)
		changes, err := applyPatchOps(sent, ops)
		if err != nil {
			b.Fatal(err)
		}
		stored := clonePanelDoc(sent)
		// Include one ID-less add_panel to cover assignedPanelID too.
		noID := map[string]any{"name": "Generated Panel"}
		sentPanels := append(sent["panels"].([]any), noID)
		storedPanels := append(stored["panels"].([]any), map[string]any{"id": "gen-9999", "name": "Generated Panel"})
		sent["panels"] = sentPanels
		stored["panels"] = storedPanels
		at := len(sentPanels) - 1
		changes = append(changes, patchChange{Op: "add_panel", Index: &at, added: noID})

		b.Run(fmt.Sprintf("P=%d", p), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				runChanges := make([]patchChange, len(changes))
				copy(runChanges, changes)
				_ = reconcileStored(runChanges, sent, stored)
			}
		})
	}
}
