package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

const alertRuleStateDisabled = "disabled"

type GetAlertGroupsArgs struct {
	AlertGroupName string `json:"alert_group_name,omitempty" jsonschema:"Group name substring, case-insensitive"`
	AlertGroupType string `json:"alert_group_type,omitempty" jsonschema:"Group type substring, case-insensitive"`
	DataSourceName string `json:"data_source_name,omitempty" jsonschema:"Datasource substring, case-insensitive"`
	Team           string `json:"team,omitempty" jsonschema:"Exact team, case-insensitive"`
	Tier           string `json:"tier,omitempty" jsonschema:"Exact tier, case-insensitive"`
	LabelKey       string `json:"label_key,omitempty" jsonschema:"Exact label key with label_value, case-insensitive"`
	LabelValue     string `json:"label_value,omitempty" jsonschema:"Exact label value with label_key, case-insensitive"`
}

type alertGroupsResponse struct {
	Count  int                `json:"count"`
	Groups []alertGroupResult `json:"groups"`
}

type alertGroupResult struct {
	ID                 string                   `json:"id"`
	Name               string                   `json:"name"`
	Type               string                   `json:"type"`
	EntityClass        string                   `json:"entity_class"`
	Team               string                   `json:"team"`
	Tier               string                   `json:"tier"`
	Metadata           alertGroupResultMetadata `json:"metadata"`
	RulesCount         int                      `json:"rules_count"`
	EnabledRulesCount  int                      `json:"enabled_rules_count"`
	DisabledRulesCount int                      `json:"disabled_rules_count"`
	URL                string                   `json:"url,omitempty"`
}

type alertGroupResultMetadata struct {
	Labels map[string]string `json:"labels"`
}

type alertRuleCounts struct {
	Total    int
	Enabled  int
	Disabled int
}

func NewGetAlertGroupsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertGroupsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetAlertGroupsArgs) (*mcp.CallToolResult, any, error) {
		if err := validateGetAlertGroupsArgs(args); err != nil {
			return nil, nil, err
		}

		query := alertGroupEntityQueryFromGroups(args)
		var (
			entitiesByID map[string]alertGroupEntity
			entitiesErr  error
			rules        AlertConfigResponse
			rulesErr     error
		)
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() error {
			entitiesByID, entitiesErr = fetchAlertGroupEntities(gctx, client, cfg, query)
			return entitiesErr
		})
		g.Go(func() error {
			rules, rulesErr = fetchAlertConfig(gctx, client, cfg)
			return rulesErr
		})
		_ = g.Wait()

		if entitiesErr != nil && !causedBySiblingFailure(ctx, entitiesErr, rulesErr) {
			return nil, nil, fmt.Errorf("failed to fetch alert groups: %w", entitiesErr)
		}
		if rulesErr != nil {
			return nil, nil, fmt.Errorf("failed to fetch alert rules: %w", rulesErr)
		}

		counts := countAlertRulesByEntity(rules)
		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		matched := matchingAlertGroups(entitiesByID, query)
		groups := make([]alertGroupResult, 0, len(matched))
		for _, entity := range matched {
			item := projectAlertGroupResult(entity, counts[entity.ID])
			if item.Name != "" {
				item.URL = dlBuilder.BuildAlertGroupLink(item.Name)
			}
			groups = append(groups, item)
		}
		sort.Slice(groups, func(i, j int) bool {
			if groups[i].Name != groups[j].Name {
				return groups[i].Name < groups[j].Name
			}
			return groups[i].ID < groups[j].ID
		})

		body, err := json.Marshal(alertGroupsResponse{
			Count:  len(groups),
			Groups: groups,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode alert groups: %w", err)
		}

		indexURL := dlBuilder.BuildAlertingGroupsLink()
		if len(groups) == 1 && groups[0].URL != "" {
			indexURL = groups[0].URL
		}
		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(indexURL),
			Content: []mcp.Content{
				&mcp.TextContent{Text: string(body)},
			},
		}, nil, nil
	}
}

// CountAlertGroups returns the count get_alert_groups reports with no filters.
// It skips get_alert_groups' rule fetch, which only adds per-group rule counts.
func CountAlertGroups(ctx context.Context, client *http.Client, cfg models.Config) (int, error) {
	query := alertGroupEntityQueryFromGroups(GetAlertGroupsArgs{})
	entities, err := fetchAlertGroupEntities(ctx, client, cfg, query)
	if err != nil {
		return 0, err
	}
	return len(matchingAlertGroups(entities, query)), nil
}

// matchingAlertGroups applies get_alert_groups' client-side filters; the API
// lookup does not enforce all of them.
func matchingAlertGroups(entitiesByID map[string]alertGroupEntity, query alertGroupEntityQuery) []alertGroupEntity {
	matched := make([]alertGroupEntity, 0, len(entitiesByID))
	for _, entity := range entitiesByID {
		if matchesAlertGroupEntityFilters(entity, true, query) {
			matched = append(matched, entity)
		}
	}
	return matched
}

func validateGetAlertGroupsArgs(args GetAlertGroupsArgs) error {
	key := strings.TrimSpace(args.LabelKey)
	value := strings.TrimSpace(args.LabelValue)
	if (key == "") != (value == "") {
		return fmt.Errorf("label_key and label_value must be set together")
	}
	return nil
}

func alertGroupEntityQueryFromGroups(args GetAlertGroupsArgs) alertGroupEntityQuery {
	return alertGroupEntityQuery{
		AlertGroupName: args.AlertGroupName,
		AlertGroupType: args.AlertGroupType,
		DataSourceName: args.DataSourceName,
		Team:           args.Team,
		Tier:           args.Tier,
		LabelKey:       args.LabelKey,
		LabelValue:     args.LabelValue,
	}
}

func countAlertRulesByEntity(rules AlertConfigResponse) map[string]alertRuleCounts {
	counts := make(map[string]alertRuleCounts)
	for _, rule := range rules {
		current := counts[rule.EntityID]
		current.Total++
		if strings.EqualFold(rule.State, alertRuleStateDisabled) {
			current.Disabled++
		} else {
			current.Enabled++
		}
		counts[rule.EntityID] = current
	}
	return counts
}

func projectAlertGroupResult(entity alertGroupEntity, counts alertRuleCounts) alertGroupResult {
	labels := entity.Metadata.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	return alertGroupResult{
		ID:          entity.ID,
		Name:        entity.Name,
		Type:        entity.Type,
		EntityClass: entity.EntityClass,
		Team:        entity.Metadata.Team,
		Tier:        entity.Tier,
		Metadata: alertGroupResultMetadata{
			Labels: labels,
		},
		RulesCount:         counts.Total,
		EnabledRulesCount:  counts.Enabled,
		DisabledRulesCount: counts.Disabled,
	}
}
