package workflows

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func renderOTelAudit(t *testing.T, args map[string]string) string {
	t.Helper()
	res, err := OTelInstrumentationAudit.Handler(context.Background(), &mcp.GetPromptRequest{
		Params: &mcp.GetPromptParams{Name: OTelInstrumentationAudit.Name, Arguments: args},
	})
	if err != nil {
		t.Fatal(err)
	}
	return res.Messages[0].Content.(*mcp.TextContent).Text
}

// linesCalling returns the lines that start a step calling tool, so a check
// reads the arguments the step tells the agent to pass.
func linesCalling(text, tool string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "`"+tool+"`") {
			out = append(out, line)
		}
	}
	return out
}

func TestOTelAuditRelatedLogsStepPassesAnAnchor(t *testing.T) {
	lines := linesCalling(renderOTelAudit(t, map[string]string{"service": "checkout"}), "get_related_logs")
	if len(lines) == 0 {
		t.Fatal("audit no longer calls get_related_logs")
	}
	for _, line := range lines {
		// get_related_logs rejects a call without exactly one anchor timestamp.
		if !strings.Contains(line, "timestamp_ns") && !strings.Contains(line, "timestamp_iso") {
			t.Errorf("get_related_logs step lacks an anchor timestamp: %s", line)
		}
	}
}

func TestOTelAuditAttributeCheckIsScopedToTheService(t *testing.T) {
	text := renderOTelAudit(t, map[string]string{"service": "checkout"})
	// get_trace_attributes takes no scope and returns the org-wide catalog,
	// which runs to hundreds of KB on a busy org.
	if lines := linesCalling(text, "get_trace_attributes"); len(lines) > 0 {
		t.Errorf("audit calls the unscoped get_trace_attributes: %s", lines[0])
	}
	lines := linesCalling(text, "get_trace_attribute_values")
	if len(lines) == 0 {
		t.Fatal("audit no longer checks attribute names with get_trace_attribute_values")
	}
	for _, line := range lines {
		if !strings.Contains(line, "pipeline") {
			t.Errorf("get_trace_attribute_values step is not scoped with a pipeline: %s", line)
		}
	}
}
