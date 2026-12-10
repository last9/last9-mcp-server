package alerting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type CreateAlertGroupArgs struct {
	Name         string `json:"name" jsonschema:"(Required) Alert group name; trimmed and checked case-insensitively against existing alert groups"`
	DataSourceID string `json:"data_source_id,omitempty" jsonschema:"Data source UUID for the alert group (optional; defaults to the organization's default data source when omitted)"`
}

type createAlertGroupResult struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	EntityClass  string `json:"entity_class"`
	DataSourceID string `json:"data_source_id,omitempty"`
}

func NewCreateAlertGroupHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, CreateAlertGroupArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateAlertGroupArgs) (*mcp.CallToolResult, any, error) {
		name := strings.TrimSpace(args.Name)
		dataSourceID := strings.TrimSpace(args.DataSourceID)
		if name == "" {
			return utils.ToolErrorResult("name is required"), nil, nil
		}

		writeCtx, cancel := newAlertWriteContext(ctx)
		defer cancel()
		if refusal, err := refuseDuplicateAlertGroup(writeCtx, client, cfg, name); refusal != nil || err != nil {
			return refusal, nil, err
		}

		resp, err := entities.CreateEntity(writeCtx, last9api.NewClient(client, cfg), entities.CreateEntityInput{
			Name: name, EntityClass: alertGroupEntityClassAlertManager, DataSourceID: dataSourceID,
		})
		if err != nil {
			return createAlertGroupError(err)
		}
		if strings.TrimSpace(resp.ID) == "" {
			return nil, nil, utils.MarkUnusableWriteResponse(errors.New("invalid create alert group response: API response is missing id"))
		}

		body, err := json.Marshal(createAlertGroupResult{
			ID: resp.ID, Name: name, EntityClass: alertGroupEntityClassAlertManager, DataSourceID: dataSourceID,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode alert group: %w", err)
		}
		text := string(body) + "\n\nKeep this id and pass it as entity_id to create_kpi, create_alert and attach_notification_channel; do not call create_alert_group again for the same group."
		link := deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildAlertingGroupsLink() + "?" + url.Values{"alertGroupNames": {name}}.Encode()
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMetaWithLink(link, "Open alert group"),
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, nil, nil
	}
}

// refuseDuplicateAlertGroup returns a tool error when a group with this name already exists.
// The API accepts duplicate names, so a repeated create would add a second group.
func refuseDuplicateAlertGroup(ctx context.Context, client *http.Client, cfg models.Config, name string) (*mcp.CallToolResult, error) {
	lookupCtx, cancel := newAlertWriteLookupContext(ctx)
	defer cancel()
	groups, err := fetchAlertGroupEntities(lookupCtx, client, cfg, alertGroupEntityQuery{AlertGroupName: name})
	if err != nil {
		if result, lookupErr := alertWriteLookupResult("create_alert_group", lookupCtx, err); result != nil {
			return result, lookupErr
		}
		return nil, fmt.Errorf("%w Nothing was created.", withUpstreamBody(err))
	}
	for _, group := range groups {
		if strings.EqualFold(strings.TrimSpace(group.Name), name) {
			return utils.ToolErrorResult(fmt.Sprintf("an alert group named %q already exists (id %s); nothing was created. Reuse that id as entity_id instead of creating a duplicate.", strings.TrimSpace(group.Name), group.ID)), nil
		}
	}
	return nil, nil
}

func createAlertGroupError(err error) (*mcp.CallToolResult, any, error) {
	var unknown *utils.WriteOutcomeUnknownError
	var apiErr *utils.UpstreamHTTPError
	if errors.As(err, &unknown) || !errors.As(err, &apiErr) {
		return nil, nil, err
	}
	switch apiErr.StatusCode {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return utils.ToolErrorResult("the API rejected the alert group; nothing was created. Check the name for unsupported characters and that data_source_id is a data source UUID from list_datasources. " + withUpstreamBody(err).Error()), nil, nil
	case http.StatusForbidden:
		return utils.ToolErrorResult("not permitted to create alert groups; nothing was created. This needs an API token with write scope for a user with the editor or admin role. " + withUpstreamBody(err).Error()), nil, nil
	}
	return nil, nil, withUpstreamBody(err)
}
