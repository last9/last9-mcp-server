package alerting

import (
	"strings"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type scopedAlertIdentity struct {
	severity  string
	labelHash string
}

func normalizeScopedAlertIdentity(severity, labelHash string) (scopedAlertIdentity, *mcp.CallToolResult) {
	identity := scopedAlertIdentity{
		severity:  strings.TrimSpace(severity),
		labelHash: strings.TrimSpace(labelHash),
	}
	if identity.severity != "" && identity.severity != severityBreach && identity.severity != severityThreat {
		return scopedAlertIdentity{}, utils.ToolErrorResult("severity must be breach or threat")
	}
	return identity, nil
}

func (identity scopedAlertIdentity) episode(alertGroupID, ruleID, ruleType string) alertEpisode {
	return alertEpisode{
		AlertGroupID: alertGroupID,
		RuleID:       ruleID,
		RuleType:     ruleType,
		Severity:     identity.severity,
		LabelHash:    identity.labelHash,
	}
}
