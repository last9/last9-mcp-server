package alerting

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type UpdateAlertArgs struct {
	EntityID string `json:"entity_id" jsonschema:"(Required) Alert group/entity UUID that owns the rule"`
	ID       string `json:"id" jsonschema:"(Required) Alert rule UUID returned by get_alert_config; update may return a replacement UUID"`
	AlertRuleMutation
}

func NewUpdateAlertHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, UpdateAlertArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args UpdateAlertArgs) (*mcp.CallToolResult, any, error) {
		if strings.TrimSpace(args.EntityID) == "" {
			return utils.ToolErrorResult("entity_id is required"), nil, nil
		}
		if err := validateAlertRuleID(args.ID); err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		if err := validateAlertRulePayload(args.AlertRule); err != nil {
			return utils.ToolErrorResult(err.Error()), nil, nil
		}
		ctx, cancel := newAlertWriteContext(ctx)
		defer cancel()
		unlock, err := lockAlertRule(ctx, args.EntityID, args.ID)
		if err != nil {
			return nil, nil, err
		}
		defer unlock()
		api := last9api.NewClient(client, cfg)
		lookupCtx, cancelLookup := newAlertWriteLookupContext(ctx)
		stored, refusal, err := requireRuleInGroup(lookupCtx, api, args.EntityID, args.ID)
		cancelLookup()
		if refusal != nil || err != nil {
			if err != nil {
				if result, lookupErr := alertWriteLookupResult("update_alert", lookupCtx, err); result != nil {
					return result, nil, lookupErr
				}
			}
			return refusal, nil, err
		}
		marker, err := storedCreatedViaMarker(stored)
		if err != nil {
			return unreadableStoredPropertiesResult(args.ID, err), nil, nil
		}
		if args.AlertRule.OnNoData == nil {
			args.AlertRule.OnNoData = stored.OnNoData
		}
		args.AlertRule.Properties = withCreatedViaAnnotations(args.AlertRule.Properties, marker)
		body, err := entities.UpdateAlertRule(ctx, api,
			entities.AlertRuleInput{EntityID: args.EntityID, RuleID: args.ID, Body: args.AlertRule})
		if err != nil {
			return alertRuleWriteError(err)
		}
		response, err := parseMutationIDResponse(body)
		if err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("invalid update alert response: %w", err))
		}
		if strings.TrimSpace(response.GroupName) == "" {
			response.GroupName = stored.GroupName
		}
		return alertRuleMutationResult(cfg, strings.TrimSpace(string(body)), deeplink.AlertRuleReference{RuleID: response.ID, GroupID: args.EntityID, GroupName: response.GroupName}), nil, nil
	}
}
