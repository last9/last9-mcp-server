package grafana

import (
	"encoding/json"
	"testing"
)

func TestDatasourceRef(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"empty", ``, ``},
		{"null", `null`, ``},
		{"null with whitespace", `  null  `, ``},
		{"whitespace only", `   `, `   `},
		{"string", `"prometheus"`, `prometheus`},
		{"string with whitespace", `  "loki"  `, `loki`},
		{"object type and uid", `{"type":"prometheus","uid":"ds1"}`, `prometheus/ds1`},
		{"object with whitespace", " \n {\"type\":\"prometheus\",\"uid\":\"ds1\"}\t", `prometheus/ds1`},
		{"object type only", `{"type":"prometheus"}`, `prometheus`},
		{"object uid only", `{"uid":"ds1"}`, `ds1`},
		{"object empty", `{}`, ``},
		{"number raw", `123`, `123`},
		{"array raw", `["a"]`, `["a"]`},
		{"malformed object raw", `{bad`, `{bad`},
		{"malformed string raw", `"bad`, `"bad`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := datasourceRef(json.RawMessage(tt.raw)); got != tt.want {
				t.Fatalf("datasourceRef(%q) = %q, want %q", tt.raw, got, tt.want)
			}
		})
	}
}
