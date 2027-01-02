package alerting

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetEntityAlertRulesArgs holds the input arguments for get_entity_alert_rules.
type GetEntityAlertRulesArgs struct {
	EntityID string `json:"entity_id" jsonschema:"(Required) Entity or alert-group UUID from get_alert_config"`
	Severity string `json:"severity,omitempty" jsonschema:"Severity, case-insensitive"`
}

// NewGetEntityAlertRulesHandler returns the MCP tool handler for get_entity_alert_rules.
func NewGetEntityAlertRulesHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetEntityAlertRulesArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetEntityAlertRulesArgs) (*mcp.CallToolResult, any, error) {
		entityID := strings.TrimSpace(args.EntityID)
		if entityID == "" {
			return utils.ToolErrorResult("entity_id is required"), nil, nil
		}

		rules, err := fetchEntityAlertRules(ctx, client, cfg, entityID)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to fetch entity alert rules: %w", err)
		}

		if severity := strings.TrimSpace(args.Severity); severity != "" {
			filtered := make(AlertConfigResponse, 0, len(rules))
			for _, r := range rules {
				if strings.EqualFold(r.Severity, severity) {
					filtered = append(filtered, r)
				}
			}
			rules = filtered
		}

		resolveAlertConfigKPIs(ctx, client, cfg, rules)

		dlBuilder := deeplink.NewBuilderForConfig(cfg)
		ruleID := ""
		if len(rules) == 1 {
			ruleID = rules[0].ID
		}
		dashboardURL := dlBuilder.BuildAlertRuleLink(ruleID, entityID)

		return &mcp.CallToolResult{
			Meta: deeplink.ToMeta(dashboardURL),
			Content: []mcp.Content{
				&mcp.TextContent{Text: formatEntityAlertRulesResponse(rules)},
			},
		}, nil, nil
	}
}

func fetchEntityAlertRules(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
	entityID string,
) (AlertConfigResponse, error) {
	fullURL := cfg.APIBaseURL + fmt.Sprintf(constants.EndpointEntityAlertRules, entityID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "entity alert rules")
	}

	body, err := utils.ReadResponseBody(resp.Body, utils.DefaultMaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var wrapper struct {
		Rules AlertConfigResponse `json:"rules"`
	}
	if err := json.Unmarshal(body, &wrapper); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return wrapper.Rules, nil
}

// formatEntityAlertRulesResponse formats entity-scoped rules showing expression/indicator
// fields and the fields patch_alert changes (pause/mute/schedule state and properties, whose
// description and runbook the org-wide list behind get_alert_config omits). Basic metadata
// (state, severity, timestamps, etc.) is omitted because callers already have it from get_alert_config.
func formatEntityAlertRulesResponse(rules AlertConfigResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Found %d alert rules for entity:\n\n", len(rules))
	for i, rule := range rules {
		fmt.Fprintf(&b, "Rule %d:\n", i+1)
		fmt.Fprintf(&b, "  ID: %s\n", rule.ID)
		fmt.Fprintf(&b, "  Rule Name: %s\n", rule.RuleName)
		b.WriteString(formatRuleLifecycle(rule))
		fmt.Fprintf(&b, "  Created Via: %s\n", formatRuleCreatedVia(rule))
		if rule.Expression != "" {
			fmt.Fprintf(&b, "  Expression: %s\n", rule.Expression)
		}
		if rule.Condition != "" {
			fmt.Fprintf(&b, "  Condition: %s\n", rule.Condition)
		}
		if rule.AlertCondition != "" {
			fmt.Fprintf(&b, "  Alert Condition: %s\n", rule.AlertCondition)
		}
		if rule.EvalWindow > 0 {
			fmt.Fprintf(&b, "  Eval Window: %d minutes\n", rule.EvalWindow)
		}
		if rule.OnNoData != nil && *rule.OnNoData == "alert" {
			b.WriteString("  On No Data: alert\n")
		}
		if len(rule.ExpressionArgs) > 0 {
			b.WriteString("  Indicators:\n")
			indicatorNames := make([]string, 0, len(rule.ExpressionArgs))
			for name := range rule.ExpressionArgs {
				indicatorNames = append(indicatorNames, name)
			}
			sort.Strings(indicatorNames)
			for _, name := range indicatorNames {
				arg := rule.ExpressionArgs[name]
				fmt.Fprintf(&b, "    %s (KPI ID: %s)\n", name, arg.ID)
				if arg.LookupError != "" {
					fmt.Fprintf(&b, "      PromQL: [lookup failed: %s]\n", arg.LookupError)
				} else if arg.PromQL != "" {
					fmt.Fprintf(&b, "      PromQL: %s\n", arg.PromQL)
					if arg.Unit != "" {
						fmt.Fprintf(&b, "      Unit: %s\n", arg.Unit)
					}
				}
				varKeys := make([]string, 0, len(arg.Variables))
				for k := range arg.Variables {
					varKeys = append(varKeys, k)
				}
				sort.Strings(varKeys)
				for _, k := range varKeys {
					fmt.Fprintf(&b, "      Variable %s: %s\n", k, arg.Variables[k])
				}
			}
		}
		writeAlertRuleProperties(&b, rule, -1, -1)
		b.WriteByte('\n')
	}
	return b.String()
}
