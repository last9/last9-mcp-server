package alerting

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/entities"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	kpiLookupConcurrency = 6

	alertGroupEntityClassGrafanaAlerts = "grafana-alerts"
	alertGroupEntityClassAlertManager  = "alert-manager"

	alertConfigRuleTypeStatic   = "static"
	alertConfigRuleTypeAnomaly  = "anomaly"
	alertConfigRuleTypeAdaptive = "adaptive"

	entityFilterContains    = "contains"
	entityFilterEqual       = "equal"
	entityFilterEntityClass = "entity_class"
	entityFilterEntityName  = "entity_name"
	entityFilterEntityType  = "entity_type"
	entityFilterDataSource  = "data_source_name"
	entityFilterTags        = "tags"
	entityFilterTeam        = "team"
	entityFilterTier        = "tier"
)

type alertGroupEntity struct {
	ID             string                   `json:"id"`
	Name           string                   `json:"name"`
	Type           string                   `json:"type"`
	EntityClass    string                   `json:"entity_class"`
	Tier           string                   `json:"tier"`
	DataSourceName string                   `json:"data_source_name"`
	Metadata       alertGroupEntityMetadata `json:"metadata"`
}

type alertGroupEntityMetadata struct {
	Tags   []string          `json:"tags"`
	Team   string            `json:"team"`
	Labels map[string]string `json:"labels"`
}

type alertGroupEntityQuery struct {
	AlertGroupName   string
	AlertGroupType   string
	DataSourceName   string
	Tags             []string
	Team             string
	Tier             string
	LabelKey         string
	LabelValue       string
	normalizedFields bool
}

func (q alertGroupEntityQuery) normalized() alertGroupEntityQuery {
	q.AlertGroupName = strings.TrimSpace(q.AlertGroupName)
	q.AlertGroupType = strings.TrimSpace(q.AlertGroupType)
	q.DataSourceName = strings.TrimSpace(q.DataSourceName)
	q.Tags = normalizeStringSlice(q.Tags)
	q.Team = strings.TrimSpace(q.Team)
	q.Tier = strings.TrimSpace(q.Tier)
	q.LabelKey = strings.TrimSpace(q.LabelKey)
	q.LabelValue = strings.TrimSpace(q.LabelValue)
	q.normalizedFields = true
	return q
}

func alertGroupEntityQueryFromConfig(args GetAlertConfigArgs) alertGroupEntityQuery {
	return alertGroupEntityQuery{
		AlertGroupName: args.AlertGroupName,
		AlertGroupType: args.AlertGroupType,
		DataSourceName: args.DataSourceName,
		Tags:           args.Tags,
	}
}

func (q alertGroupEntityQuery) hasTypedFilters() bool {
	if q.normalizedFields {
		return q.AlertGroupName != "" ||
			q.AlertGroupType != "" ||
			q.DataSourceName != "" ||
			len(q.Tags) > 0 ||
			q.Team != "" ||
			q.Tier != "" ||
			q.LabelKey != "" ||
			q.LabelValue != ""
	}
	return strings.TrimSpace(q.AlertGroupName) != "" ||
		strings.TrimSpace(q.AlertGroupType) != "" ||
		strings.TrimSpace(q.DataSourceName) != "" ||
		len(normalizeStringSlice(q.Tags)) > 0 ||
		strings.TrimSpace(q.Team) != "" ||
		strings.TrimSpace(q.Tier) != "" ||
		strings.TrimSpace(q.LabelKey) != "" ||
		strings.TrimSpace(q.LabelValue) != ""
}

type groupedAlertGroupEntitiesResponse struct {
	Entities []alertGroupEntity `json:"entities"`
}

type alertGroupEntityFilter struct {
	FilterType  string `json:"filter_type"`
	FilterKey   string `json:"key"`
	FilterValue string `json:"value"`
	Operator    string `json:"operator"`
	Conjunction string `json:"conjunction,omitempty"`
}

type filterAlertGroupEntitiesRequest struct {
	Filters []alertGroupEntityFilter `json:"filters"`
	Groups  []any                    `json:"groups"`
	Orders  []any                    `json:"orders"`
}

func validateGetAlertConfigArgs(args GetAlertConfigArgs) error {
	for _, severity := range normalizeNotificationChannelSeverities(args.NotificationChannelSeverities) {
		if severity != "breach" && severity != "threat" {
			return fmt.Errorf("notification_channel_severities entries must be %q or %q", "breach", "threat")
		}
	}

	ruleType := strings.ToLower(strings.TrimSpace(args.RuleType))
	if ruleType == "" {
		return nil
	}

	if ruleType != alertConfigRuleTypeStatic && ruleType != alertConfigRuleTypeAnomaly && ruleType != alertConfigRuleTypeAdaptive {
		return fmt.Errorf("rule_type must be one of %q, %q, or %q", alertConfigRuleTypeStatic, alertConfigRuleTypeAnomaly, alertConfigRuleTypeAdaptive)
	}

	return nil
}

type kpiDefinition struct {
	Query string `json:"query"`
	Unit  string `json:"unit"`
}

type kpiResponse struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Definition kpiDefinition `json:"definition"`
}

func fetchKPI(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
	entityID, kpiID string,
) (kpiResponse, error) {
	fullURL := cfg.APIBaseURL + fmt.Sprintf(constants.EndpointEntityKPI, entityID, kpiID)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return kpiResponse{}, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	resp, err := client.Do(httpReq)
	if err != nil {
		return kpiResponse{}, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return kpiResponse{}, utils.NewUpstreamHTTPError(resp, "kpi lookup")
	}

	body, err := utils.ReadResponseBody(resp.Body, utils.DefaultMaxResponseBytes)
	if err != nil {
		return kpiResponse{}, fmt.Errorf("failed to read response: %w", err)
	}

	var kpi kpiResponse
	if err := json.Unmarshal(body, &kpi); err != nil {
		return kpiResponse{}, fmt.Errorf("failed to parse response: %w", err)
	}

	return kpi, nil
}

type entityKPIJob struct {
	entityID string
	kpiIDs   []string
	kpiSet   map[string]struct{}
}

type resolvedEntityKPIs struct {
	kpis map[string]kpiResponse
	errs map[string]string
}

type kpiFetchDeps struct {
	client *http.Client
	api    *last9api.Client
	cfg    models.Config
}

func resolveAlertConfigKPIs(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
	alertConfig AlertConfigResponse,
) {
	if len(alertConfig) == 0 {
		return
	}
	if ctx.Err() != nil {
		markAllKPILookupError(alertConfig, "context cancelled")
		return
	}

	jobs, jobIndex := collectEntityKPIJobs(alertConfig)
	if len(jobs) == 0 {
		return
	}

	results := runEntityKPIJobs(ctx, client, cfg, jobs)
	applyEntityKPIResults(ctx, alertConfig, jobIndex, results)
}

func collectEntityKPIJobs(alertConfig AlertConfigResponse) ([]entityKPIJob, map[string]int) {
	var jobs []entityKPIJob
	jobIndex := make(map[string]int)
	for i := range alertConfig {
		rule := &alertConfig[i]
		for _, arg := range rule.ExpressionArgs {
			idx, ok := jobIndex[rule.EntityID]
			if !ok {
				idx = len(jobs)
				jobIndex[rule.EntityID] = idx
				jobs = append(jobs, entityKPIJob{
					entityID: rule.EntityID,
					kpiSet:   make(map[string]struct{}),
				})
			}
			if _, seen := jobs[idx].kpiSet[arg.ID]; !seen {
				jobs[idx].kpiSet[arg.ID] = struct{}{}
				jobs[idx].kpiIDs = append(jobs[idx].kpiIDs, arg.ID)
			}
		}
	}
	return jobs, jobIndex
}

func runEntityKPIJobs(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
	jobs []entityKPIJob,
) []resolvedEntityKPIs {
	deps := kpiFetchDeps{
		client: client,
		api:    last9api.NewClient(client, cfg),
		cfg:    cfg,
	}
	results := make([]resolvedEntityKPIs, len(jobs))
	if len(jobs) == 1 {
		results[0] = fetchEntityKPIJob(ctx, deps, jobs[0])
		return results
	}

	workers := min(kpiLookupConcurrency, len(jobs))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				idx := int(next.Add(1) - 1)
				if idx >= len(jobs) {
					return
				}
				results[idx] = fetchEntityKPIJob(ctx, deps, jobs[idx])
			}
		})
	}
	wg.Wait()
	return results
}

func fetchEntityKPIJob(ctx context.Context, deps kpiFetchDeps, job entityKPIJob) resolvedEntityKPIs {
	res := resolvedEntityKPIs{
		kpis: make(map[string]kpiResponse, len(job.kpiIDs)),
		errs: make(map[string]string),
	}
	if ctx.Err() != nil {
		for _, id := range job.kpiIDs {
			res.errs[id] = "context cancelled"
		}
		return res
	}

	// Single KPI avoids pulling an entire entity's KPI catalog when only one is referenced.
	if len(job.kpiIDs) == 1 {
		id := job.kpiIDs[0]
		kpi, err := fetchKPI(ctx, deps.client, deps.cfg, job.entityID, id)
		if err != nil {
			res.errs[id] = kpiLookupErrorMessage(ctx, err)
			return res
		}
		res.kpis[id] = kpi
		return res
	}

	kpis, err := entities.ListEntityKPIs(ctx, deps.api, job.entityID)
	if err != nil {
		msg := kpiLookupErrorMessage(ctx, err)
		for _, id := range job.kpiIDs {
			res.errs[id] = msg
		}
		return res
	}

	for _, kpi := range kpis {
		if _, needed := job.kpiSet[kpi.ID]; needed {
			res.kpis[kpi.ID] = kpiResponse{
				ID:   kpi.ID,
				Name: kpi.Name,
				Definition: kpiDefinition{
					Query: kpi.Definition.Query,
					Unit:  kpi.Definition.Unit,
				},
			}
		}
	}
	for _, id := range job.kpiIDs {
		if _, found := res.kpis[id]; !found {
			res.errs[id] = "kpi not found"
		}
	}
	return res
}

func kpiLookupErrorMessage(ctx context.Context, err error) string {
	if ctx.Err() != nil {
		return "context cancelled"
	}
	return err.Error()
}

func markAllKPILookupError(alertConfig AlertConfigResponse, msg string) {
	for i := range alertConfig {
		rule := &alertConfig[i]
		for indicatorName, arg := range rule.ExpressionArgs {
			arg.LookupError = msg
			rule.ExpressionArgs[indicatorName] = arg
		}
	}
}

func applyEntityKPIResults(
	ctx context.Context,
	alertConfig AlertConfigResponse,
	jobIndex map[string]int,
	results []resolvedEntityKPIs,
) {
	for i := range alertConfig {
		rule := &alertConfig[i]
		if len(rule.ExpressionArgs) == 0 {
			continue
		}
		res := results[jobIndex[rule.EntityID]]
		for indicatorName, arg := range rule.ExpressionArgs {
			if kpi, ok := res.kpis[arg.ID]; ok {
				arg.PromQL = kpi.Definition.Query
				arg.Unit = kpi.Definition.Unit
			} else if errMsg, ok := res.errs[arg.ID]; ok {
				arg.LookupError = errMsg
			} else if ctx.Err() != nil {
				arg.LookupError = "context cancelled"
			}
			rule.ExpressionArgs[indicatorName] = arg
		}
	}
}

// pageKPIResolver batches a page's lookups by entity but fetches them as rules join, so a
// page the byte cap cuts short wastes at most one batch of kpiLookupConcurrency entities.
type pageKPIResolver struct {
	client   *http.Client
	cfg      models.Config
	rules    AlertConfigResponse
	jobs     []entityKPIJob
	jobIndex map[string]int
	results  []resolvedEntityKPIs
	fetched  []bool
}

func newPageKPIResolver(client *http.Client, cfg models.Config, rules AlertConfigResponse) *pageKPIResolver {
	jobs, jobIndex := collectEntityKPIJobs(rules)
	return &pageKPIResolver{
		client:   client,
		cfg:      cfg,
		rules:    rules,
		jobs:     jobs,
		jobIndex: jobIndex,
		results:  make([]resolvedEntityKPIs, len(jobs)),
		fetched:  make([]bool, len(jobs)),
	}
}

func (r *pageKPIResolver) resolve(ctx context.Context, i int) {
	if len(r.rules[i].ExpressionArgs) == 0 {
		return
	}
	if !r.fetched[r.jobIndex[r.rules[i].EntityID]] {
		r.fetchBatchFrom(ctx, i)
	}
	applyEntityKPIResults(ctx, r.rules[i:i+1], r.jobIndex, r.results)
}

func (r *pageKPIResolver) fetchBatchFrom(ctx context.Context, i int) {
	var batch []int
	for _, rule := range r.rules[i:] {
		if len(batch) == kpiLookupConcurrency {
			break
		}
		if idx, ok := r.jobIndex[rule.EntityID]; ok && !r.fetched[idx] && !slices.Contains(batch, idx) {
			batch = append(batch, idx)
		}
	}
	jobs := make([]entityKPIJob, len(batch))
	for k, idx := range batch {
		jobs[k] = r.jobs[idx]
	}
	for k, res := range runEntityKPIJobs(ctx, r.client, r.cfg, jobs) {
		r.results[batch[k]] = res
		r.fetched[batch[k]] = true
	}
}

func fetchAlertConfig(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
) (AlertConfigResponse, error) {
	baseURL := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointAlertRules)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "alert config")
	}

	body, err := utils.ReadResponseBody(resp.Body, utils.DefaultMaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var alertConfig AlertConfigResponse
	if err := json.Unmarshal(body, &alertConfig); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return alertConfig, nil
}

func fetchAlertGroupEntities(
	ctx context.Context,
	client *http.Client,
	cfg models.Config,
	query alertGroupEntityQuery,
) (map[string]alertGroupEntity, error) {
	requestBody := filterAlertGroupEntitiesRequest{
		Filters: buildAlertGroupEntityLookupFilters(query),
		Groups:  []any{},
		Orders:  []any{},
	}

	bodyBytes, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("failed to encode entity filters: %w", err)
	}

	fullURL := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointEntitiesList)
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		fullURL,
		bytes.NewBuffer(bodyBytes),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	httpReq.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	httpReq.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	httpReq.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("failed to make request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, utils.NewUpstreamHTTPError(resp, "entity lookup")
	}

	body, err := utils.ReadResponseBody(resp.Body, utils.DefaultMaxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}

	var groups []groupedAlertGroupEntitiesResponse
	if err := json.Unmarshal(body, &groups); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	entitiesByID := make(map[string]alertGroupEntity)
	for _, group := range groups {
		for _, entity := range group.Entities {
			entitiesByID[entity.ID] = entity
		}
	}

	return entitiesByID, nil
}

func buildAlertGroupEntityLookupFilters(query alertGroupEntityQuery) []alertGroupEntityFilter {
	explicitFilters := make([]alertGroupEntityFilter, 0, 4+len(normalizeStringSlice(query.Tags)))

	if alertGroupName := strings.TrimSpace(query.AlertGroupName); alertGroupName != "" {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterEntityName,
			alertGroupName,
			entityFilterContains,
		))
	}

	if alertGroupType := strings.TrimSpace(query.AlertGroupType); alertGroupType != "" {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterEntityType,
			alertGroupType,
			entityFilterContains,
		))
	}

	if dataSourceName := strings.TrimSpace(query.DataSourceName); dataSourceName != "" {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterDataSource,
			dataSourceName,
			entityFilterContains,
		))
	}

	for _, tag := range normalizeStringSlice(query.Tags) {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterTags,
			tag,
			entityFilterContains,
		))
	}

	if team := strings.TrimSpace(query.Team); team != "" {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterTeam,
			team,
			entityFilterEqual,
		))
	}

	if tier := strings.TrimSpace(query.Tier); tier != "" {
		explicitFilters = append(explicitFilters, newAlertGroupEntityFilter(
			entityFilterTier,
			tier,
			entityFilterEqual,
		))
	}

	return scopeAlertGroupEntityFiltersToSupportedClasses(explicitFilters)
}

func newAlertGroupEntityFilter(filterType, value, operator string) alertGroupEntityFilter {
	return alertGroupEntityFilter{
		FilterType:  filterType,
		FilterKey:   value,
		FilterValue: value,
		Operator:    operator,
	}
}

func scopeAlertGroupEntityFiltersToSupportedClasses(
	explicitFilters []alertGroupEntityFilter,
) []alertGroupEntityFilter {
	classes := []string{
		alertGroupEntityClassGrafanaAlerts,
		alertGroupEntityClassAlertManager,
	}

	filters := make([]alertGroupEntityFilter, 0, len(classes)*(len(explicitFilters)+1))
	for i, class := range classes {
		classFilter := newAlertGroupEntityFilter(entityFilterEntityClass, class, entityFilterEqual)
		if i > 0 {
			classFilter.Conjunction = "or"
		}

		filters = append(filters, classFilter)
		for _, filter := range explicitFilters {
			filters = append(filters, filter)
		}
	}

	return filters
}

func filterAlertConfigByRuleFields(
	alertConfig AlertConfigResponse,
	args GetAlertConfigArgs,
) AlertConfigResponse {
	filtered := make(AlertConfigResponse, 0, len(alertConfig))
	groupID := strings.TrimSpace(args.AlertGroupID)
	for _, rule := range alertConfig {
		if groupID != "" && !strings.EqualFold(rule.EntityID, groupID) {
			continue
		}
		if ruleID := strings.TrimSpace(args.RuleID); ruleID != "" && !strings.EqualFold(rule.ID, ruleID) {
			continue
		}

		if ruleName := strings.TrimSpace(args.RuleName); ruleName != "" && !containsFold(rule.RuleName, ruleName) {
			continue
		}

		if severity := strings.TrimSpace(args.Severity); severity != "" && !strings.EqualFold(rule.Severity, severity) {
			continue
		}

		if ruleType := strings.TrimSpace(args.RuleType); ruleType != "" && !strings.EqualFold(alertConfigRuleType(rule), ruleType) {
			continue
		}

		filtered = append(filtered, rule)
	}

	return filtered
}

func filterAlertConfigByEntityFieldsAndSearch(
	alertConfig AlertConfigResponse,
	entitiesByID map[string]alertGroupEntity,
	args GetAlertConfigArgs,
) AlertConfigResponse {
	if !requiresAlertGroupEntityLookup(args) {
		return alertConfig
	}

	searchTerm := strings.TrimSpace(args.SearchTerm)
	query := alertGroupEntityQueryFromConfig(args).normalized()
	filtered := make(AlertConfigResponse, 0, len(alertConfig))
	for _, rule := range alertConfig {
		entity, entityFound := entitiesByID[rule.EntityID]

		if !matchesAlertGroupEntityFilters(entity, entityFound, query) {
			continue
		}

		if searchTerm != "" && !matchesAlertConfigSearchTerm(rule, entity, entityFound, searchTerm) {
			continue
		}

		filtered = append(filtered, rule)
	}

	return filtered
}

func requiresAlertGroupEntityLookup(args GetAlertConfigArgs) bool {
	return strings.TrimSpace(args.SearchTerm) != "" ||
		alertGroupEntityQueryFromConfig(args).hasTypedFilters()
}

func matchesAlertGroupEntityFilters(
	entity alertGroupEntity,
	entityFound bool,
	query alertGroupEntityQuery,
) bool {
	if !query.hasTypedFilters() {
		return true
	}

	if !entityFound {
		return false
	}

	if alertGroupName := strings.TrimSpace(query.AlertGroupName); alertGroupName != "" && !containsFold(entity.Name, alertGroupName) {
		return false
	}

	if alertGroupType := strings.TrimSpace(query.AlertGroupType); alertGroupType != "" && !containsFold(entity.Type, alertGroupType) {
		return false
	}

	if dataSourceName := strings.TrimSpace(query.DataSourceName); dataSourceName != "" && !containsFold(entity.DataSourceName, dataSourceName) {
		return false
	}

	if team := strings.TrimSpace(query.Team); team != "" && !strings.EqualFold(entity.Metadata.Team, team) {
		return false
	}

	if tier := strings.TrimSpace(query.Tier); tier != "" && !strings.EqualFold(entity.Tier, tier) {
		return false
	}

	if labelKey := strings.TrimSpace(query.LabelKey); labelKey != "" {
		labelValue := strings.TrimSpace(query.LabelValue)
		matched := false
		for k, v := range entity.Metadata.Labels {
			if strings.EqualFold(k, labelKey) && strings.EqualFold(v, labelValue) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}

	tags := query.Tags
	if !query.normalizedFields {
		tags = normalizeStringSlice(query.Tags)
	}
	for _, tagFilter := range tags {
		matched := false
		for _, tag := range entity.Metadata.Tags {
			if containsFold(tag, tagFilter) {
				matched = true
				break
			}
		}

		if !matched {
			return false
		}
	}

	return true
}

func matchesAlertConfigSearchTerm(
	rule AlertRule,
	entity alertGroupEntity,
	entityFound bool,
	searchTerm string,
) bool {
	if containsFold(rule.RuleName, searchTerm) {
		return true
	}

	if !entityFound {
		return false
	}

	if containsFold(entity.Name, searchTerm) ||
		containsFold(entity.Type, searchTerm) ||
		containsFold(entity.DataSourceName, searchTerm) ||
		containsFold(entity.Metadata.Team, searchTerm) ||
		containsFold(entity.Tier, searchTerm) {
		return true
	}

	for _, tag := range entity.Metadata.Tags {
		if containsFold(tag, searchTerm) {
			return true
		}
	}

	for key, value := range entity.Metadata.Labels {
		if containsFold(key, searchTerm) || containsFold(value, searchTerm) {
			return true
		}
	}

	return false
}

func alertConfigRuleType(rule AlertRule) string {
	algorithm := strings.ToLower(rule.Algorithm)
	if strings.Contains(algorithm, alertConfigRuleTypeAdaptive) {
		return alertConfigRuleTypeAdaptive
	}
	if strings.Contains(algorithm, alertConfigRuleTypeStatic) {
		return alertConfigRuleTypeStatic
	}

	return alertConfigRuleTypeAnomaly
}

func normalizeStringSlice(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		normalized = append(normalized, value)
	}

	return normalized
}

func containsFold(value, substring string) bool {
	if strings.TrimSpace(substring) == "" {
		return true
	}

	return strings.Contains(strings.ToLower(value), strings.ToLower(substring))
}

func formatAlertGroupLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return ""
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, fmt.Sprintf("%s=%s", key, labels[key]))
	}
	return strings.Join(parts, ", ")
}

// writeAlertRuleProperties renders the properties patch_alert sets, so a patch can be read
// back; it writes nothing when no property has a value. Values longer than a non-negative
// textCap are shortened, and properties past a non-negative propertyCap are counted, not listed.
func writeAlertRuleProperties(b *strings.Builder, rule AlertRule, textCap, propertyCap int) {
	if len(rule.Properties) == 0 {
		return
	}
	propKeys := make([]string, 0, len(rule.Properties))
	for k := range rule.Properties {
		propKeys = append(propKeys, k)
	}
	sort.Strings(propKeys)
	written, omitted := 0, 0
	for _, k := range propKeys {
		value, ok := formatAlertRuleProperty(rule.Properties[k])
		if !ok {
			continue
		}
		if propertyCap >= 0 && written >= propertyCap {
			omitted++
			continue
		}
		if written == 0 {
			b.WriteString("  Properties:\n")
		}
		written++
		fmt.Fprintf(b, "    %s: %s\n", k, clipAlertRuleText(value, textCap))
	}
	if omitted > 0 {
		if written == 0 {
			b.WriteString("  Properties:\n")
		}
		fmt.Fprintf(b, "    [truncated %d properties]\n", omitted)
	}
}

// formatAlertRuleProperty renders a property value, nested ones as JSON. ok is false for the
// null and empty values the API returns for unset properties.
func formatAlertRuleProperty(v any) (value string, ok bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, strings.TrimSpace(v) != ""
	case map[string]any:
		if len(v) == 0 {
			return "", false
		}
	case []any:
		if len(v) == 0 {
			return "", false
		}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v), true
	}
	return string(b), true
}

func formatAlertConfigCount(total int, onlyWithoutNotificationChannel bool) string {
	if onlyWithoutNotificationChannel {
		return fmt.Sprintf(
			"Found %d alert rule(s) with no per-entity notification channel configured:\n\n",
			total,
		)
	}
	return fmt.Sprintf("Found %d alert rules:\n\n", total)
}

type alertConfigRuleDetails struct {
	entitiesByID map[string]alertGroupEntity
	channelsByID map[string][]NotificationChannel
	channelsErr  string
}

// formatAlertConfigRule renders one rule. A rule longer than maxBytes (when positive) has its free
// text shortened, longest first, then its trailing properties counted instead of listed, so its
// structured fields survive and a page's cursor never points past a cut rule.
func formatAlertConfigRule(position int, rule AlertRule, details alertConfigRuleDetails, maxBytes int) string {
	render := func(textCap, propertyCap int) string {
		return renderAlertConfigRule(position, rule, details, textCap, propertyCap)
	}
	entry := render(-1, -1)
	if maxBytes <= 0 || len(entry) <= maxBytes {
		return entry
	}
	// The longest value each free-text field may keep; rendering grows with it.
	textCap := sort.Search(len(entry), func(c int) bool {
		return len(render(c, -1)) > maxBytes
	}) - 1
	entry = render(max(textCap, 0), -1)
	// Marker digits make the length not quite monotonic in textCap; settle any overshoot.
	for textCap > 0 && len(entry) > maxBytes {
		textCap /= 2
		entry = render(textCap, -1)
	}
	if len(entry) <= maxBytes {
		return entry
	}
	// Many short properties leave no text to shorten; list as many as fit.
	propertyCap := sort.Search(len(rule.Properties), func(n int) bool {
		return len(render(0, n)) > maxBytes
	}) - 1
	return render(0, max(propertyCap, 0))
}

// clipAlertRuleText keeps the first textCap bytes of s (on a rune boundary) and says how many
// it dropped; a negative textCap keeps s whole.
func clipAlertRuleText(s string, textCap int) string {
	if textCap < 0 || len(s) <= textCap {
		return s
	}
	cut := textCap
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	// A value shorter than its marker stays whole: clipping it would only grow the rule.
	if clipped := fmt.Sprintf("%s [truncated %d bytes]", s[:cut], len(s)-cut); len(clipped) < len(s) {
		return clipped
	}
	return s
}

func renderAlertConfigRule(position int, rule AlertRule, details alertConfigRuleDetails, textCap, propertyCap int) string {
	clip := func(s string) string { return clipAlertRuleText(s, textCap) }
	var b strings.Builder
	fmt.Fprintf(&b, "Alert Rule %d:\n", position)
	fmt.Fprintf(&b, "  ID: %s\n", rule.ID)
	fmt.Fprintf(&b, "  Rule Name: %s\n", clip(rule.RuleName))
	fmt.Fprintf(&b, "  Primary Indicator: %s\n", clip(rule.PrimaryIndicator))
	if rule.Expression != "" {
		fmt.Fprintf(&b, "  Expression: %s\n", clip(rule.Expression))
	}
	if rule.Condition != "" {
		fmt.Fprintf(&b, "  Condition: %s\n", clip(rule.Condition))
	}
	if rule.AlertCondition != "" {
		fmt.Fprintf(&b, "  Alert Condition: %s\n", clip(rule.AlertCondition))
	}
	if rule.EvalWindow > 0 {
		fmt.Fprintf(&b, "  Eval Window: %d minutes\n", rule.EvalWindow)
	}
	if len(rule.ExpressionArgs) > 0 {
		b.WriteString("  Indicators:\n")
		indicatorNames := make([]string, 0, len(rule.ExpressionArgs))
		for name := range rule.ExpressionArgs {
			indicatorNames = append(indicatorNames, name)
		}
		sort.Strings(indicatorNames)
		for _, indicatorName := range indicatorNames {
			arg := rule.ExpressionArgs[indicatorName]
			fmt.Fprintf(&b, "    %s (KPI ID: %s)\n", clip(indicatorName), arg.ID)
			if arg.LookupError != "" {
				fmt.Fprintf(&b, "      PromQL: [lookup failed: %s]\n", clip(arg.LookupError))
			} else if arg.PromQL != "" {
				fmt.Fprintf(&b, "      PromQL: %s\n", clip(arg.PromQL))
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
				fmt.Fprintf(&b, "      Variable %s: %s\n", k, clip(arg.Variables[k]))
			}
		}
	}
	fmt.Fprintf(&b, "  State: %s\n", rule.State)
	b.WriteString(formatRuleLifecycle(rule))
	b.WriteString(formatRecentEvaluations(rule))
	fmt.Fprintf(&b, "  Severity: %s\n", rule.Severity)
	fmt.Fprintf(&b, "  Algorithm: %s\n", rule.Algorithm)
	fmt.Fprintf(&b, "  Entity ID: %s\n", rule.EntityID)

	if entity, ok := details.entitiesByID[rule.EntityID]; ok {
		fmt.Fprintf(&b, "  Alert Group: %s\n", clip(entity.Name))
		if entity.DataSourceName != "" {
			fmt.Fprintf(&b, "  Data Source: %s\n", clip(entity.DataSourceName))
		}
		if len(entity.Metadata.Tags) > 0 {
			fmt.Fprintf(&b, "  Tags: %s\n", clip(strings.Join(entity.Metadata.Tags, ", ")))
		}
		if team := strings.TrimSpace(entity.Metadata.Team); team != "" {
			fmt.Fprintf(&b, "  Team: %s\n", clip(team))
		}
		if tier := strings.TrimSpace(entity.Tier); tier != "" {
			fmt.Fprintf(&b, "  Tier: %s\n", tier)
		}
		if formatted := formatAlertGroupLabels(entity.Metadata.Labels); formatted != "" {
			fmt.Fprintf(&b, "  Labels: %s\n", clip(formatted))
		}
	}

	if details.channelsErr != "" {
		fmt.Fprintf(&b,
			"  Notification Channels: [lookup failed: %s]\n",
			details.channelsErr,
		)
	} else {
		bindings := details.channelsByID[rule.EntityID]
		fmt.Fprintf(&b,
			"  Notification Channels: %s\n",
			formatNotificationChannelSummary(bindings),
		)
		b.WriteString(formatNotificationChannelBindingDetails(bindings))
	}

	if rule.ErrorSince != nil {
		errorTime := time.Unix(*rule.ErrorSince, 0).UTC().Format("2006-01-02 15:04:05 UTC")
		fmt.Fprintf(&b, "  Error Since: %s\n", errorTime)
	}

	writeAlertRuleProperties(&b, rule, textCap, propertyCap)

	createdTime := time.Unix(rule.CreatedAt, 0).UTC().Format("2006-01-02 15:04:05 UTC")
	updatedTime := time.Unix(rule.UpdatedAt, 0).UTC().Format("2006-01-02 15:04:05 UTC")
	fmt.Fprintf(&b, "  Created: %s\n", createdTime)
	fmt.Fprintf(&b, "  Updated: %s\n", updatedTime)
	fmt.Fprintf(&b, "  Group Timeseries Notifications: %v\n", rule.GroupTimeseriesNotifications)
	if rule.OnNoData != nil && *rule.OnNoData == "alert" {
		b.WriteString("  On No Data: alert\n")
	}
	b.WriteByte('\n')
	return b.String()
}
