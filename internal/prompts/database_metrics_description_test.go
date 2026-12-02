package prompts

import (
	"strings"
	"testing"
)

func TestGetDatabaseServerMetricsDescriptionExplainsSampleTime(t *testing.T) {
	for _, want := range []string{"instant samples", "end_time"} {
		if !strings.Contains(GetDatabaseServerMetricsDescription, want) {
			t.Errorf("get_database_server_metrics description must contain %q", want)
		}
	}
}
