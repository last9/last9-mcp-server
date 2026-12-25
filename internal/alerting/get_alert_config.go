package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

type GetAlertConfigArgs struct {
	RuleID                         string   `json:"rule_id,omitempty" jsonschema:"Preferred exact rule ID, case-insensitive. Ignores surrounding spaces."`
	AlertRuleID                    string   `json:"alert_rule_id,omitempty" jsonschema:"Alias, must agree with rule_id"`
	SearchTerm                     string   `json:"search_term,omitempty" jsonschema:"Rule/group metadata substring, case-insensitive"`
	RuleName                       string   `json:"rule_name,omitempty" jsonschema:"Rule substring, case-insensitive"`
	Severity                       string   `json:"severity,omitempty" jsonschema:"Exact severity, case-insensitive"`
	RuleType                       string   `json:"rule_type,omitempty" jsonschema:"Derived rule type filter (optional, allowed values: static, anomaly, or adaptive)"`
	AlertGroupID                   string   `json:"alert_group_id,omitempty" jsonschema:"Exact alert group ID from get_alert_groups (optional; omit to include all groups)"`
	AlertGroupName                 string   `json:"alert_group_name,omitempty" jsonschema:"Group name substring, case-insensitive"`
	AlertGroupType                 string   `json:"alert_group_type,omitempty" jsonschema:"Group type substring, case-insensitive"`
	DataSourceName                 string   `json:"data_source_name,omitempty" jsonschema:"Datasource substring, case-insensitive"`
	Tags                           []string `json:"tags,omitempty" jsonschema:"All group tags must match"`
	OnlyWithoutNotificationChannel bool     `json:"only_without_notification_channel,omitempty" jsonschema:"Include groups without per-entity bindings, OR with notification_channel_types. Ignore global channels."`
	NotificationChannelTypes       []string `json:"notification_channel_types,omitempty" jsonschema:"Any per-entity channel type (case-insensitive), OR with only_without_notification_channel."`
	NotificationChannelNames       []string `json:"notification_channel_names,omitempty" jsonschema:"Any exact channel name, case-insensitive. Match the same binding as other channel filters."`
	NotificationChannelSeverities  []string `json:"notification_channel_severities,omitempty" jsonschema:"Any binding severity (breach or threat, case-insensitive). Match the same row as other channel filters."`
}

func NewGetAlertConfigHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertConfigArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetAlertConfigArgs) (*mcp.CallToolResult, any, error) {
		if err := validateGetAlertConfigArgs(args); err != nil {
			return nil, nil, err
		}

		var (
			channelIndex            map[string][]perEntityChannelBinding
			entityChannelsByID      map[string][]NotificationChannel
			globalChannelAdvisory   string
			notificationChannelsErr string
		)

		// See isUnconfiguredOnlyRequest for the semantics. A channel-fetch
		// failure returns early below whenever this is true (the flag implies
		// requiresNotificationChannelJoin), so the advisory is always populated
		// when it is prepended.
		unconfiguredOnly := isUnconfiguredOnlyRequest(args)

		var (
			channels       []NotificationChannel
			chErr          error
			alertConfig    AlertConfigResponse
			alertConfigErr error
		)
		requireChannels := requiresNotificationChannelJoin(args)
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() error {
			channels, chErr = fetchNotificationChannels(gctx, client, cfg)
			if requireChannels {
				return chErr
			}
			return nil
		})
		g.Go(func() error {
			alertConfig, alertConfigErr = fetchAlertConfig(gctx, client, cfg)
			return alertConfigErr
		})
		_ = g.Wait()

		if chErr != nil && !causedBySiblingFailure(ctx, chErr, alertConfigErr) {
			if requireChannels {
				return nil, nil, fmt.Errorf("failed to fetch notification channels: %w", chErr)
			}
			notificationChannelsErr = chErr.Error()
		} else if chErr == nil {
			channelIndex = buildEntityNotificationChannelIndex(channels)
			entityChannelsByID = groupPerEntityNotificationChannels(channels)
			globalChannelAdvisory = formatGlobalNotificationChannelAdvisory(channels)
		}

		if alertConfigErr != nil {
			return nil, nil, alertConfigErr
		}

		filteredAlertConfig := filterAlertConfigByRuleFields(alertConfig, args)
		if requiresNotificationChannelJoin(args) && channelIndex != nil {
			filteredAlertConfig = filterAlertRulesByNotificationChannels(
				filteredAlertConfig,
				channelIndex,
				args.NotificationChannelTypes,
				args.NotificationChannelNames,
				args.NotificationChannelSeverities,
				args.OnlyWithoutNotificationChannel,
			)
		}

		entitiesByID := make(map[string]alertGroupEntity)
		if len(filteredAlertConfig) > 0 {
			fetchedEntities, ferr := fetchAlertGroupEntities(ctx, client, cfg, alertGroupEntityQueryFromConfig(args))
			if ferr != nil && requiresAlertGroupEntityLookup(args) {
				return nil, nil, fmt.Errorf("failed to fetch alert group entities: %w", ferr)
			}
			if ferr == nil {
				entitiesByID = fetchedEntities
			}

			filteredAlertConfig = filterAlertConfigByEntityFieldsAndSearch(
				filteredAlertConfig,
				entitiesByID,
				args,
			)
		}

		if !unconfiguredOnly {
			resolveAlertConfigKPIs(ctx, client, cfg, filteredAlertConfig)
		}

		evaluationNote := attachRecentEvaluations(ctx, last9api.NewClient(client, cfg), filteredAlertConfig, utils.Now())

		formattedResponse := formatAlertConfigResponse(
			filteredAlertConfig,
			entitiesByID,
			entityChannelsByID,
			notificationChannelsErr,
			unconfiguredOnly,
		)
		if unconfiguredOnly {
			formattedResponse = globalChannelAdvisory + "\n" + formattedResponse
		}
		formattedResponse = evaluationNote + formattedResponse

		// Build deep link URL to alerting groups page
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		dashboardURL := dlBuilder.BuildAlertingGroupsLink()

		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{
					Text: formattedResponse,
				},
			},
		}, nil, nil
	}
}

func PrepareAlertConfigArguments(raw json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return raw, nil
	}
	if _, ok := fields["alert_id"]; ok {
		return nil, errors.New(`get_alert_config does not take "alert_id": it looks up rules, not alert instances. Pass the triggering rule's rule_id, shown as Rule ID by get_alerts.`)
	}
	alias, ok := fields["alert_rule_id"]
	if !ok {
		return raw, nil
	}
	var id string
	if err := json.Unmarshal(alias, &id); err != nil || strings.TrimSpace(id) == "" {
		return nil, errors.New("alert_rule_id must be a nonempty string")
	}
	if canonical, ok := fields["rule_id"]; ok {
		var current *string
		if err := json.Unmarshal(canonical, &current); err != nil || current == nil || strings.TrimSpace(*current) == "" {
			return nil, errors.New("rule_id must be a nonempty string when alert_rule_id is also supplied")
		}
		// Same equivalence as the rule_id filter, so two spellings of one rule never conflict.
		if !strings.EqualFold(strings.TrimSpace(*current), strings.TrimSpace(id)) {
			return nil, errors.New("conflicting rule_id and alert_rule_id: supply one rule ID")
		}
	}
	fields["rule_id"] = alias
	delete(fields, "alert_rule_id")
	return json.Marshal(fields)
}
