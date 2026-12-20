package alerting

import (
	"strings"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func normalizeScopedAlertSeverity(severity string) (string, *mcp.CallToolResult) {
	severity = strings.TrimSpace(severity)
	if severity != "" && severity != severityBreach && severity != severityThreat {
		return "", utils.ToolErrorResult("severity must be breach or threat")
	}
	return severity, nil
}
