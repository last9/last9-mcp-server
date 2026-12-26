package grafana

import (
	"encoding/json"
	"fmt"
	"testing"
)

func benchmarkGrafanaDashboard(panelCount int) Dashboard {
	panels := make([]Panel, 0, panelCount)
	objDS := json.RawMessage(`{"type":"prometheus","uid":"prom-main"}`)
	strDS := json.RawMessage(`"prom-legacy"`)
	nullDS := json.RawMessage(`null`)

	for i := range panelCount {
		ds := objDS
		panelType := "timeseries"
		switch i % 20 {
		case 18:
			ds = strDS
		case 19:
			ds = nullDS
			panelType = "custom-plugin-panel"
		}
		panels = append(panels, Panel{
			ID:         i + 1,
			Title:      fmt.Sprintf("Panel %03d", i+1),
			Type:       panelType,
			Datasource: ds,
			GridPos:    GridPos{H: 8, W: 12, X: (i % 2) * 12, Y: (i / 2) * 8},
			Targets: []Target{
				{RefID: "A", Datasource: objDS, Expr: "rate(http_requests_total[5m])"},
				{RefID: "B", Datasource: objDS, Expr: "histogram_quantile(0.99, rate(http_request_duration_seconds_bucket[5m]))"},
			},
		})
	}
	return Dashboard{
		UID:    "bench-uid",
		Title:  "Bench Dashboard",
		Panels: panels,
		Templating: &Templating{
			List: []TemplateVariable{
				{Name: "env", Type: "query", Query: json.RawMessage(`"label_values(env)"`), Datasource: objDS},
			},
		},
	}
}

func BenchmarkGrafanaSummarizeDashboard(b *testing.B) {
	dash := benchmarkGrafanaDashboard(500)
	b.ReportAllocs()
	for b.Loop() {
		sum := summarizeDashboard(dash)
		if len(sum.Panels) != 500 {
			b.Fatalf("panels = %d, want 500", len(sum.Panels))
		}
	}
}
