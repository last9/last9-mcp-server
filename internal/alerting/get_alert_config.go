package alerting

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/errgroup"
)

const (
	// maxAlertConfigPageRules bounds the KPI lookups and evaluation history of one call.
	maxAlertConfigPageRules = 25
	// alertConfigResponseBound is the response size agents work within.
	alertConfigResponseBound = 32 * 1024
	// alertConfigPagingNoteReserve covers the note that carries the cursor.
	alertConfigPagingNoteReserve = 256
)

type GetAlertConfigArgs struct {
	RuleID                         string   `json:"rule_id,omitempty" jsonschema:"Preferred exact rule ID, case-insensitive. Ignores surrounding spaces."`
	AlertRuleID                    string   `json:"alert_rule_id,omitempty" jsonschema:"Alias, must agree with rule_id"`
	SearchTerm                     string   `json:"search_term,omitempty" jsonschema:"Rule/group metadata substring, case-insensitive"`
	RuleName                       string   `json:"rule_name,omitempty" jsonschema:"Rule substring, case-insensitive"`
	Severity                       string   `json:"severity,omitempty" jsonschema:"Exact severity, case-insensitive"`
	RuleType                       string   `json:"rule_type,omitempty" jsonschema:"Derived rule type: static, anomaly, or adaptive"`
	AlertGroupID                   string   `json:"alert_group_id,omitempty" jsonschema:"Exact alert group ID from get_alert_groups"`
	AlertGroupName                 string   `json:"alert_group_name,omitempty" jsonschema:"Group name substring, case-insensitive"`
	AlertGroupType                 string   `json:"alert_group_type,omitempty" jsonschema:"Group type substring, case-insensitive"`
	DataSourceName                 string   `json:"data_source_name,omitempty" jsonschema:"Datasource substring, case-insensitive"`
	Tags                           []string `json:"tags,omitempty" jsonschema:"All group tags must match"`
	OnlyWithoutNotificationChannel bool     `json:"only_without_notification_channel,omitempty" jsonschema:"Groups without per-entity bindings, OR with notification_channel_types"`
	NotificationChannelTypes       []string `json:"notification_channel_types,omitempty" jsonschema:"Per-entity channel types (case-insensitive), OR with only_without_notification_channel"`
	NotificationChannelNames       []string `json:"notification_channel_names,omitempty" jsonschema:"Exact channel names (case-insensitive), same binding"`
	NotificationChannelSeverities  []string `json:"notification_channel_severities,omitempty" jsonschema:"Binding severities (breach or threat), same row"`
	Limit                          *int     `json:"limit,omitempty" jsonschema:"Rules per page (1–25, default 25). 32 KB cap."`
	Cursor                         string   `json:"cursor,omitempty" jsonschema:"Cursor from the previous page, with the same filters. Omit initially."`
}

func NewGetAlertConfigHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetAlertConfigArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetAlertConfigArgs) (*mcp.CallToolResult, any, error) {
		if err := validateGetAlertConfigArgs(args); err != nil {
			return nil, nil, err
		}
		limit, err := alertConfigLimit(args.Limit)
		if err != nil {
			return nil, nil, err
		}
		filterKey := alertConfigFilterKey(args)
		afterID, err := decodeAlertConfigCursor(args.Cursor, filterKey)
		if err != nil {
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
			channels    []NotificationChannel
			chErr       error
			alertConfig AlertConfigResponse
		)
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() error {
			var err error
			channels, err = fetchNotificationChannels(gctx, client, cfg)
			if err != nil {
				if requiresNotificationChannelJoin(args) {
					return fmt.Errorf("failed to fetch notification channels: %w", err)
				}
				chErr = err
			}
			return nil
		})
		g.Go(func() error {
			var err error
			alertConfig, err = fetchAlertConfig(gctx, client, cfg)
			return err
		})
		if err := g.Wait(); err != nil {
			return nil, nil, err
		}

		if chErr != nil {
			notificationChannelsErr = chErr.Error()
		} else {
			channelIndex = buildEntityNotificationChannelIndex(channels)
			entityChannelsByID = groupPerEntityNotificationChannels(channels)
			globalChannelAdvisory = formatGlobalNotificationChannelAdvisory(channels)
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

		page := paginateAlertConfig(filteredAlertConfig, afterID, limit)
		heading := attachRecentEvaluations(ctx, last9api.NewClient(client, cfg), page.rules, utils.Now())
		if unconfiguredOnly {
			heading += globalChannelAdvisory + "\n"
		}
		heading += formatAlertConfigCount(page.total, unconfiguredOnly)

		// Rules join one at a time, looking up KPIs as they join, so a page the byte cap cuts short
		// wastes one lookup batch at most. The first always joins (shortened to fit) so paging
		// advances; a later rule that does not fit starts the next page whole.
		details := alertConfigRuleDetails{entitiesByID: entitiesByID, channelsByID: entityChannelsByID, channelsErr: notificationChannelsErr}
		kpis := newPageKPIResolver(client, cfg, page.rules)
		budget := alertConfigPageBound(ctx) - alertConfigPagingNoteReserve - len(heading)
		entries := make([]string, 0, len(page.rules))
		for i := range page.rules {
			if !unconfiguredOnly {
				kpis.resolve(ctx, i)
			}
			maxBytes := 0
			if i == 0 {
				maxBytes = max(budget, 1)
			}
			entry := formatAlertConfigRule(page.start+i+1, page.rules[i], details, maxBytes)
			if budget -= len(entry); budget < 0 && i > 0 {
				break
			}
			entries = append(entries, entry)
		}
		formattedResponse := heading + formatAlertConfigPagingNote(page, len(entries), filterKey) + strings.Join(entries, "")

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

// alertConfigPageBound keeps each page inside the server's response budget: the paging
// note precedes the rules, so a page the budget cut would carry a cursor past the rules
// it dropped.
func alertConfigPageBound(ctx context.Context) int {
	if budget, ok := utils.ResponseBudget(ctx); ok {
		return min(alertConfigResponseBound, budget)
	}
	return alertConfigResponseBound
}

// alertConfigPage is the run of matching rules one call returns, in rule ID order.
type alertConfigPage struct {
	rules AlertConfigResponse
	start int
	total int
}

func alertConfigLimit(limit *int) (int, error) {
	if limit == nil {
		return maxAlertConfigPageRules, nil
	}
	if *limit < 1 || *limit > maxAlertConfigPageRules {
		return 0, fmt.Errorf("limit must be between 1 and %d, got %d", maxAlertConfigPageRules, *limit)
	}
	return *limit, nil
}

// Pages continue after a rule ID, not an offset: agents patch and delete the rules they
// list, and an offset would then skip the rules that moved up.
func paginateAlertConfig(matched AlertConfigResponse, afterID string, limit int) alertConfigPage {
	sort.SliceStable(matched, func(i, j int) bool { return matched[i].ID < matched[j].ID })
	start := 0
	if afterID != "" {
		start = sort.Search(len(matched), func(i int) bool { return matched[i].ID > afterID })
	}
	end := min(start+limit, len(matched))
	return alertConfigPage{rules: matched[start:end], start: start, total: len(matched)}
}

func formatAlertConfigPagingNote(page alertConfigPage, shown int, filterKey string) string {
	end := page.start + shown
	switch {
	case page.start == 0 && end == page.total:
		return ""
	case shown == 0:
		return "No rules follow this cursor.\n\n"
	case end == page.total:
		return fmt.Sprintf("Showing rules %d-%d in rule ID order, the last page.\n\n", page.start+1, end)
	}
	return fmt.Sprintf(
		"Showing rules %d-%d in rule ID order. For the next page, repeat the same filters with cursor=%q, or narrow the filters.\n\n",
		page.start+1, end, encodeAlertConfigCursor(page.rules[shown-1].ID, filterKey),
	)
}

var (
	errMalformedAlertConfigCursor = errors.New("cursor is malformed: pass the cursor from the previous get_alert_config page unchanged, or omit cursor to start from the first page")
	errForeignAlertConfigCursor   = errors.New("cursor was issued for different filters: repeat the filters used on the page that returned it, or omit cursor to start from the first page")
)

func encodeAlertConfigCursor(lastID, filterKey string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(filterKey + ":" + lastID))
}

func decodeAlertConfigCursor(cursor, filterKey string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", errMalformedAlertConfigCursor
	}
	key, lastID, ok := strings.Cut(string(raw), ":")
	if !ok || lastID == "" {
		return "", errMalformedAlertConfigCursor
	}
	if key != filterKey {
		return "", errForeignAlertConfigCursor
	}
	return lastID, nil
}

// alertConfigFilterKey canonicalizes case, whitespace, and unordered slice
// filters so equivalent filter spellings share one cursor key.
func alertConfigFilterKey(args GetAlertConfigArgs) string {
	args.Limit, args.Cursor = nil, ""
	args.RuleID = normalizeFilterString(args.RuleID)
	args.AlertRuleID = normalizeFilterString(args.AlertRuleID)
	if args.RuleID == "" && args.AlertRuleID != "" {
		args.RuleID = args.AlertRuleID
	}
	args.AlertRuleID = ""
	args.SearchTerm = normalizeFilterString(args.SearchTerm)
	args.RuleName = normalizeFilterString(args.RuleName)
	args.Severity = normalizeFilterString(args.Severity)
	args.RuleType = normalizeFilterString(args.RuleType)
	args.AlertGroupID = normalizeFilterString(args.AlertGroupID)
	args.AlertGroupName = normalizeFilterString(args.AlertGroupName)
	args.AlertGroupType = normalizeFilterString(args.AlertGroupType)
	args.DataSourceName = normalizeFilterString(args.DataSourceName)
	args.Tags = canonicalizeFilterSlice(args.Tags)
	args.NotificationChannelTypes = canonicalizeFilterSlice(args.NotificationChannelTypes)
	args.NotificationChannelNames = canonicalizeFilterSlice(args.NotificationChannelNames)
	args.NotificationChannelSeverities = canonicalizeFilterSlice(args.NotificationChannelSeverities)
	filters, _ := json.Marshal(args)
	h := fnv.New32a()
	_, _ = h.Write(filters)
	return strconv.FormatUint(uint64(h.Sum32()), 36)
}

func normalizeFilterString(s string) string {
	return strings.ToLower(strings.TrimSpace(s))
}

func canonicalizeFilterSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if norm := normalizeFilterString(item); norm != "" {
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	dedup := out[:1]
	for _, item := range out[1:] {
		if item != dedup[len(dedup)-1] {
			dedup = append(dedup, item)
		}
	}
	return dedup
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
