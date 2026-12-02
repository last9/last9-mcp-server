package dashboards

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDashboardRejectsLogQLWithoutStreamSelector(t *testing.T) {
	dashboard := json.RawMessage(`{"name":"logs","panels":[{"name":"errors","visualization":{"type":"logs","logs_config":{"columns":["body"]}},"version":1,"layout":{"x":0,"y":0,"w":12,"h":8},"queries":[{"name":"A","type":"range","telemetry":"logs","query_type":"log_ql","expr":"|= \"error\"","legend":{"type":"auto","value":""}}]}]}`)
	err := validateDashboardRequest(dashboard)
	if err == nil || !strings.Contains(err.Error(), `start log_ql with a stream selector such as {service_name="api"}`) {
		t.Fatalf("expected stream-selector correction, got %v", err)
	}
}
