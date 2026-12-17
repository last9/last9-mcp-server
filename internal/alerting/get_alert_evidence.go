package alerting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxEvidenceLabelsetKeys  = 64
	maxEvidenceWindowSeconds = 7 * 24 * 60 * 60
)

// GetAlertEvidenceArgs holds the input arguments for get_alert_evidence.
type GetAlertEvidenceArgs struct {
	EntityID string            `json:"entity_id" jsonschema:"(Required) Entity UUID (alert group entity_id) from get_alerts"`
	RuleID   string            `json:"rule_id" jsonschema:"(Required) Alert rule UUID from get_alerts"`
	Labelset map[string]string `json:"labelset" jsonschema:"(Required) Firing labelset map from the alert instance annotations in get_alerts"`
	From     int64             `json:"from" jsonschema:"(Required) Window start in Unix seconds"`
	To       int64             `json:"to" jsonschema:"(Required) Window end in Unix seconds (must be after from; max 7-day window)"`
}

// NewGetAlertEvidenceHandler returns the read-only MCP tool handler for
// get_alert_evidence, resolving ranked dimension contributors for a firing episode.
func NewGetAlertEvidenceHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertEvidenceArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetAlertEvidenceArgs) (*mcp.CallToolResult, any, error) {
		reqBody, validationErr := validateGetAlertEvidenceArgs(args)
		if validationErr != "" {
			return utils.ToolErrorResult(validationErr), nil, nil
		}

		body, err := alerts.ResolveAlertEpisode(ctx, last9api.NewClient(client, cfg), reqBody)
		if err != nil {
			var apiErr *utils.UpstreamHTTPError
			if errors.As(err, &apiErr) {
				return utils.ToolErrorResult(episodeEvidenceErrorMessage(apiErr)), nil, nil
			}
			return nil, nil, err
		}
		if len(body) == 0 || body[0] != '{' {
			return utils.ToolErrorResult(fmt.Sprintf("get_alert_evidence: upstream response is not a JSON object: %.200s", body)), nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func validateGetAlertEvidenceArgs(args GetAlertEvidenceArgs) (alerts.IntelligenceRequest, string) {
	entityID := strings.TrimSpace(args.EntityID)
	if entityID == "" {
		return alerts.IntelligenceRequest{}, "entity_id is required"
	}
	ruleID := strings.TrimSpace(args.RuleID)
	if ruleID == "" {
		return alerts.IntelligenceRequest{}, "rule_id is required"
	}
	if args.Labelset == nil {
		return alerts.IntelligenceRequest{}, "labelset is required (pass {} only if the firing alert has no annotations)"
	}
	if len(args.Labelset) > maxEvidenceLabelsetKeys {
		return alerts.IntelligenceRequest{}, fmt.Sprintf("labelset exceeds maximum of %d keys", maxEvidenceLabelsetKeys)
	}
	if args.To <= args.From {
		return alerts.IntelligenceRequest{}, "to must be after from"
	}
	if args.To-args.From > maxEvidenceWindowSeconds {
		return alerts.IntelligenceRequest{}, "window exceeds the 7-day maximum"
	}
	return alerts.IntelligenceRequest{
		EntityID: entityID,
		RuleID:   ruleID,
		Labelset: args.Labelset,
		From:     args.From,
		To:       args.To,
	}, ""
}

func episodeEvidenceErrorMessage(e *utils.UpstreamHTTPError) string {
	detail := e.Body
	if detail == "" {
		detail = http.StatusText(e.StatusCode)
	}
	switch e.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return fmt.Sprintf("alert intelligence API returned status %d (invalid_request): %s\n\nFix the arguments and do not retry unchanged.", e.StatusCode, detail)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Sprintf("alert intelligence API returned status %d (permissions): %s\n\nThe configured credentials are not permitted to access this organization or entity.", e.StatusCode, detail)
	case http.StatusNotFound:
		return fmt.Sprintf("alert intelligence API returned status %d (not_found): %s\n\nVerify entity_id and rule_id from get_alerts or get_alert_config.", e.StatusCode, detail)
	default:
		return fmt.Sprintf("alert intelligence API returned status %d (upstream): %s\n\nThis is an upstream server-side failure; retry once before reporting it.", e.StatusCode, detail)
	}
}
