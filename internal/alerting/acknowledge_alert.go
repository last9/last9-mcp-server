package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/alerts"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type AcknowledgeAlertArgs struct {
	AlertGroupID        string `json:"alert_group_id" jsonschema:"(Required) Group ID from get_alerts"`
	RuleID              string `json:"rule_id" jsonschema:"(Required) Rule ID from get_alerts"`
	RuleType            string `json:"rule_type" jsonschema:"(Required) Rule type from get_alerts"`
	Severity            string `json:"severity,omitempty" jsonschema:"Optional: breach or threat"`
	LabelHash           string `json:"label_hash,omitempty" jsonschema:"Optional instance label_hash"`
	Action              string `json:"action,omitempty" jsonschema:"ack (default) or unack"`
	MuteUntil           int64  `json:"mute_until,omitempty" jsonschema:"ack only. Existing mute deadline in Unix seconds, 0 or omitted for none. Does not mute."`
	MuteDurationMinutes int64  `json:"mute_duration_minutes,omitempty" jsonschema:"Mute rule for N min on ack"`
	Note                string `json:"note,omitempty" jsonschema:"Triage note (max 500 chars)"`
}

func NewAcknowledgeAlertHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, AcknowledgeAlertArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args AcknowledgeAlertArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.AlertGroupID) == "" || strings.TrimSpace(args.RuleID) == "" || strings.TrimSpace(args.RuleType) == "" {
			return utils.ToolErrorResult("alert_group_id, rule_id and rule_type are required; copy them from the alert in get_alerts"), nil, nil
		}
		action := strings.ToLower(strings.TrimSpace(args.Action))
		if action == "" {
			action = "ack"
		}
		if action != "ack" && action != "unack" {
			return utils.ToolErrorResult("action must be ack or unack"), nil, nil
		}
		if args.MuteUntil < 0 {
			return utils.ToolErrorResult("mute_until must be a Unix epoch in seconds, or 0/omitted for none"), nil, nil
		}
		if args.MuteDurationMinutes < 0 {
			return utils.ToolErrorResult("mute_duration_minutes must be non-negative"), nil, nil
		}
		if action == "unack" && (args.MuteUntil != 0 || args.MuteDurationMinutes != 0 || strings.TrimSpace(args.Note) != "") {
			return utils.ToolErrorResult("mute_until, mute_duration_minutes and note apply only to action ack"), nil, nil
		}
		api := last9api.NewClient(client, cfg)
		if action == "unack" {
			return handleUnackAlert(ctx, api, cfg, args)
		}
		if refusal, err := requireFiringAlert(ctx, api, alertEpisode{AlertGroupID: args.AlertGroupID, RuleID: args.RuleID, RuleType: args.RuleType}); refusal != nil || err != nil {
			return refusal, nil, err
		}
		muteUntil := args.MuteUntil
		if args.MuteDurationMinutes > 0 {
			muteUntil = utils.Now().Unix() + args.MuteDurationMinutes*60
		}
		claim, err := alerts.ClaimAlertEpisode(ctx, api, alerts.ClaimAlertEpisodeInput{
			AlertGroupID: args.AlertGroupID,
			RuleID:       args.RuleID,
			RuleType:     args.RuleType,
			Severity:     strings.TrimSpace(args.Severity),
			LabelHash:    strings.TrimSpace(args.LabelHash),
			MuteUntil:    muteUntil,
			Note:         strings.TrimSpace(args.Note),
		})
		if err != nil {
			return acknowledgeErrorResult(err, action)
		}
		if args.MuteDurationMinutes > 0 {
			if err := entities.PatchAlertRule(ctx, api, entities.AlertRuleInput{
				EntityID: args.AlertGroupID,
				RuleID:   args.RuleID,
				Body:     alertPatchBody{MuteUntil: &muteUntil},
			}); err != nil {
				return utils.ToolErrorResult("the acknowledgement was recorded, but the rule could not be muted; run get_alerts to verify the claim and mute_alert_group if suppression is still needed"), nil, nil
			}
		}
		raw, err := json.Marshal(claim)
		if err != nil {
			return nil, nil, err
		}
		return alertMutationResult(cfg, raw, ""), nil, nil
	}
}

func handleUnackAlert(ctx context.Context, api *last9api.Client, cfg models.Config, args AcknowledgeAlertArgs) (*mcp.CallToolResult, any, error) {
	var existingMuteUntil int64
	if existing, lookupErr := alerts.LookupAlertEpisode(ctx, api, alerts.LookupAlertEpisodeInput{
		AlertGroupID: args.AlertGroupID,
		RuleID:       args.RuleID,
		RuleType:     args.RuleType,
		Severity:     strings.TrimSpace(args.Severity),
		LabelHash:    strings.TrimSpace(args.LabelHash),
	}); lookupErr == nil && existing != nil {
		existingMuteUntil = existing.MutedUntil
	}
	err := alerts.UnackAlertEpisode(ctx, api, alerts.UnackAlertEpisodeInput{
		AlertGroupID: args.AlertGroupID,
		RuleID:       args.RuleID,
		RuleType:     args.RuleType,
		Severity:     strings.TrimSpace(args.Severity),
		LabelHash:    strings.TrimSpace(args.LabelHash),
	})
	if err != nil {
		return acknowledgeErrorResult(err, "unack")
	}
	if existingMuteUntil > utils.Now().Unix() {
		zero := int64(0)
		if err := entities.PatchAlertRule(ctx, api, entities.AlertRuleInput{
			EntityID: args.AlertGroupID,
			RuleID:   args.RuleID,
			Body:     alertPatchBody{MuteUntil: &zero},
		}); err != nil {
			return utils.ToolErrorResult("the acknowledgement was released, but the rule is still muted; use mute_alert_group with until 0 to unmute it"), nil, nil
		}
	}
	return alertMutationResult(cfg, nil, `{"released":true}`), nil, nil
}

func acknowledgeErrorResult(err error, action string) (*mcp.CallToolResult, any, error) {
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) {
		return nil, nil, err
	}
	switch {
	case upstream.StatusCode == http.StatusConflict && action == "ack":
		return utils.ToolErrorResult("this alert is already acknowledged by another user; check the claim field on the alert in get_alerts for the owner. Only that owner or an org admin can hand it off with reassign_alert"), nil, nil
	case upstream.StatusCode == http.StatusForbidden && action == "ack":
		return utils.ToolErrorResult("acknowledging requires a write-scope token whose owner has the editor or admin role (viewers only if the org enables viewer acknowledgement)"), nil, nil
	case upstream.StatusCode == http.StatusForbidden:
		return utils.ToolErrorResult("releasing requires a write-scope token and being an org admin or the alert's current owner"), nil, nil
	case upstream.StatusCode == http.StatusNotFound && action == "unack":
		return utils.ToolErrorResult("this alert has no acknowledgement to release; it may already be unacknowledged or resolved. Re-run get_alerts to check"), nil, nil
	case upstream.StatusCode == http.StatusNotFound:
		return utils.ToolErrorResult("the acknowledgement disappeared while updating (the alert likely resolved); re-run get_alerts and retry if it is still firing"), nil, nil
	}
	return nil, nil, withUpstreamBody(err)
}
