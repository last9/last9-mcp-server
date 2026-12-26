package dashboards

import (
	"errors"
	"reflect"
)

type previewPanelRef struct {
	ID    string `json:"id,omitempty"`
	Index int    `json:"index"`
}

type previewDiff struct {
	PanelsAdded   []previewPanelRef `json:"panels_added"`
	PanelsChanged []previewPanelRef `json:"panels_changed"`
	PanelsRemoved []previewPanelRef `json:"panels_removed"`
	Changes       []patchChange     `json:"changes"`
}

func checkPreviewPanelIDs(dashboard map[string]any) error {
	seen := map[string]bool{}
	for _, raw := range asAnySlice(dashboard["panels"]) {
		panel, _ := raw.(map[string]any)
		id, _ := panel["id"].(string)
		if id == "" || seen[id] {
			return errors.New("saved panels must have distinct, nonempty ids for a patch preview")
		}
		seen[id] = true
	}
	return nil
}

func indexPanelPositions(panels []any) map[string]int {
	index := make(map[string]int, len(panels))
	for i, raw := range panels {
		panel, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, ok := panel["id"].(string)
		if !ok {
			continue
		}
		if _, exists := index[id]; !exists {
			index[id] = i
		}
	}
	return index
}

func previewPanelDiff(before, after map[string]any, changes []patchChange) *previewDiff {
	diff := &previewDiff{PanelsAdded: []previewPanelRef{}, PanelsChanged: []previewPanelRef{}, PanelsRemoved: []previewPanelRef{}, Changes: changes}
	oldPanels := asAnySlice(before["panels"])
	newPanels := asAnySlice(after["panels"])
	oldByID := indexPanelPositions(oldPanels)
	newByID := indexPanelPositions(newPanels)
	for index, raw := range newPanels {
		panel, _ := raw.(map[string]any)
		id, _ := panel["id"].(string)
		ref := previewPanelRef{ID: id, Index: index}
		oldIndex := -1
		if id != "" {
			if idx, ok := oldByID[id]; ok {
				oldIndex = idx
			}
		}
		if oldIndex < 0 {
			diff.PanelsAdded = append(diff.PanelsAdded, ref)
		} else if oldIndex != index || !reflect.DeepEqual(oldPanels[oldIndex], panel) {
			diff.PanelsChanged = append(diff.PanelsChanged, ref)
		}
	}
	for index, raw := range oldPanels {
		panel, _ := raw.(map[string]any)
		id, _ := panel["id"].(string)
		if _, ok := newByID[id]; !ok {
			diff.PanelsRemoved = append(diff.PanelsRemoved, previewPanelRef{ID: id, Index: index})
		}
	}
	return diff
}
