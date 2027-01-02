package deeplink

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultAppHost is the production Last9 UI host used when no APIHost is configured.
const DefaultAppHost = "app.last9.io"

// Route constants matching dashboard routes
const (
	RouteLogs                 = "logs"
	RouteTraces               = "traces"
	RouteExceptions           = "exceptions"
	RouteServiceCatalog       = "service-catalog"
	RouteDatabases            = "databases"
	RouteAlerting             = "alerting/monitor"
	RouteAlertingGroups       = "alerting/groups"
	RouteNotificationChannels = "alerting/notification-channels"
	RouteDropRules            = "control-plane/%s/drop" // requires clusterId
	RouteRemapping            = "control-plane/%s/remapping"
	RouteDashboards           = "dashboards"
	RouteLoops                = "loops"
	RouteMetrics              = "metrics"
	RouteProfiles             = "profiles"
	RouteGrafana              = "grafana"
	RouteOverview             = "overview"
	RouteRUMApplications      = "applications"
	RouteRUM                  = "rum"
	RouteKubernetes           = "k8s"
	RouteHosts                = "hosts"
)

// grafanaProxyPrefix starts the Grafana page's url param.
const grafanaProxyPrefix = "/api/gp"

// Builder helps construct deep links
type Builder struct {
	host      string
	orgSlug   string
	clusterID string
}

// NewBuilder creates a deep link builder targeting DefaultAppHost.
func NewBuilder(orgSlug, clusterID string) *Builder {
	return NewBuilderWithHost(DefaultAppHost, orgSlug, clusterID)
}

// NewBuilderWithHost creates a deep link builder targeting host.
func NewBuilderWithHost(host, orgSlug, clusterID string) *Builder {
	return &Builder{host: normalizeHost(host), orgSlug: orgSlug, clusterID: clusterID}
}

// NewBuilderForConfig creates a deep link builder using cfg's API host and org/cluster scope.
func NewBuilderForConfig(cfg models.Config) *Builder {
	return NewBuilderWithHost(hostFromConfig(cfg), cfg.OrgSlug, cfg.ClusterID)
}

func hostFromConfig(cfg models.Config) string {
	if host := normalizeHostCandidate(cfg.APIHost); host != "" {
		return host
	}
	if u, err := url.Parse(strings.TrimSpace(cfg.APIBaseURL)); err == nil &&
		strings.EqualFold(u.Scheme, "https") && u.User == nil && u.Host != "" {
		if host := normalizeHostCandidate(u.Host); host != "" {
			return host
		}
	}
	return DefaultAppHost
}

func normalizeHost(raw string) string {
	if host := normalizeHostCandidate(raw); host != "" {
		return host
	}
	return DefaultAppHost
}

func normalizeHostCandidate(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil || u.User != nil || u.Host == "" {
			return ""
		}
		s = u.Host
	}
	s = strings.TrimRight(s, "/")
	if s == "" || strings.ContainsAny(s, "/?#@\\") || strings.IndexFunc(s, unicode.IsSpace) >= 0 {
		return ""
	}
	return s
}

func (b *Builder) orgURL(route string) string {
	return fmt.Sprintf("https://%s/v2/organizations/%s/%s", b.host, b.orgSlug, route)
}

// BuildLogsLink creates a logs dashboard deep link
func (b *Builder) BuildLogsLink(fromMs, toMs int64, pipeline any, index string) string {
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000)) // convert ms to seconds
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if index != "" {
		params.Set("index", index)
	}
	if pipeline != nil {
		if pipelineJSON, err := json.Marshal(pipeline); err == nil {
			params.Set("pipeline", string(pipelineJSON))
		}
	}
	return b.orgURL(RouteLogs) + "?" + params.Encode()
}

// BuildTracesLink creates a traces dashboard deep link
func (b *Builder) BuildTracesLink(fromMs, toMs int64, pipeline any, traceID, spanID string) string {
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if pipeline != nil {
		if pipelineJSON, err := json.Marshal(pipeline); err == nil {
			params.Set("pipeline", string(pipelineJSON))
		}
	}
	if traceID != "" {
		params.Set("trace", traceID)
		params.Set("queryMode", "trace")
	}
	if spanID != "" {
		params.Set("span", spanID)
	}
	return b.orgURL(RouteTraces) + "?" + params.Encode()
}

// ExceptionRow names one row of the exceptions page. The link narrows the page to Env (empty is
// the dashboard's Not Set), so ID is the row's id without the env suffix the All view adds.
type ExceptionRow struct {
	ID  string
	Env string
}

// BuildExceptionLink creates an exceptions deep link that opens one row's detail panel. The page
// opens it only if the row is among those it loads for the window. The env filter is always set:
// without one the page applies the environment the reader last picked, which can hide the row.
func (b *Builder) BuildExceptionLink(fromMs, toMs int64, row ExceptionRow) string {
	if row.Env != "" && safeFilterValue(row.Env) == "" {
		return ""
	}
	params := b.exceptionsParams(fromMs, toMs)
	params.Set("exception_id", row.ID)
	if filterValue, err := json.Marshal([]string{fmt.Sprintf(`deployment_environment="%s"`, row.Env)}); err == nil {
		params.Set("filter", string(filterValue))
	}
	return b.exceptionsLink(params)
}

type ExceptionsLinkOptions struct {
	FromMs      int64
	ToMs        int64
	ServiceName string
	Env         string
}

// BuildExceptionsLink creates an exceptions dashboard deep link.
func (b *Builder) BuildExceptionsLink(options ExceptionsLinkOptions) string {
	if options.ServiceName != "" && safeFilterValue(options.ServiceName) == "" ||
		options.Env != "" && safeFilterValue(options.Env) == "" {
		return ""
	}
	params := b.exceptionsParams(options.FromMs, options.ToMs)
	var filters []string
	if service := safeFilterValue(options.ServiceName); service != "" {
		filters = append(filters, fmt.Sprintf(`service_name="%s"`, service))
	}
	if exceptionEnv := safeFilterValue(options.Env); exceptionEnv != "" {
		filters = append(filters, fmt.Sprintf(`deployment_environment="%s"`, exceptionEnv))
	}
	if len(filters) > 0 {
		if filterValue, err := json.Marshal(filters); err == nil {
			params.Set("filter", string(filterValue))
		}
	}
	return b.exceptionsLink(params)
}

func (b *Builder) exceptionsParams(fromMs, toMs int64) url.Values {
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	return params
}

func (b *Builder) exceptionsLink(params url.Values) string {
	return b.orgURL(RouteExceptions) + "?" + params.Encode()
}

// BuildMetricsLink creates a Metrics explorer deep link that opens the query in
// code mode over the window.
func (b *Builder) BuildMetricsLink(fromMs, toMs int64, query string) string {
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if query != "" {
		params.Set("mode", "code")
		params.Set("query", query)
	}
	return b.orgURL(RouteMetrics) + "?" + params.Encode()
}

// BuildAlertingLink creates an alerting dashboard deep link
func (b *Builder) BuildAlertingLink(fromMs, toMs int64, severity, ruleID string) string {
	params := url.Values{}
	if fromMs > 0 {
		params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	}
	if toMs > 0 {
		params.Set("to", fmt.Sprintf("%d", toMs/1000))
	}
	if severity != "" {
		params.Set("severity", severity)
	}
	if ruleID != "" {
		params.Set("rule_id", ruleID)
	}
	if len(params) == 0 {
		return b.orgURL(RouteAlerting)
	}
	return b.orgURL(RouteAlerting) + "?" + params.Encode()
}

// BuildRemappingLink creates a remapping rules dashboard deep link.
func (b *Builder) BuildRemappingLink() string {
	clusterID := b.clusterID
	if clusterID == "" {
		clusterID = "default"
	}
	route := fmt.Sprintf(RouteRemapping, url.PathEscape(clusterID))
	return b.orgURL(route)
}

// BuildDropRulesLink creates a drop rules dashboard deep link
func (b *Builder) BuildDropRulesLink() string {
	clusterID := b.clusterID
	if clusterID == "" {
		clusterID = "default"
	}
	route := fmt.Sprintf(RouteDropRules, url.PathEscape(clusterID))
	return b.orgURL(route)
}

// apmCatalogEnvRegexMeta are characters that make an env argument a pattern,
// not a single catalog filter value.
const apmCatalogEnvRegexMeta = `.*+?()[]{}|\^$`

func safeFilterValue(value string) string {
	if value == "" || strings.ContainsRune(value, '"') || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return ""
	}
	return value
}

// APMCatalogEnvExact returns a catalog filter for callers that pass an exact
// environment name (not a PromQL regex). Only empty and ".*" are screened out;
// names with "." or other metacharacters (e.g. k8s.prod) pass through as literals.
func APMCatalogEnvExact(env string) string {
	env = strings.TrimSpace(env)
	if env == "" || env == ".*" {
		return ""
	}
	return env
}

// APMCatalogEnvFromRegex returns a catalog filter for callers whose env is a
// PromQL regex. Only anchored exact matches (^name$ with a meta-free name)
// become a literal; wildcards, unanchored tokens, and patterns yield "".
func APMCatalogEnvFromRegex(env string) string {
	env = strings.TrimSpace(env)
	if len(env) < 3 || !strings.HasPrefix(env, "^") || !strings.HasSuffix(env, "$") {
		return ""
	}
	inner := env[1 : len(env)-1]
	if inner == "" || strings.ContainsAny(inner, apmCatalogEnvRegexMeta) {
		return ""
	}
	return inner
}

// BuildAPMServiceLink creates a deep link to the APM service catalog page with the service name in the path
// and environment filter as a JSON array. env is treated as an exact environment
// name (see APMCatalogEnvExact). Regex callers must pre-sanitize with
// APMCatalogEnvFromRegex and pass the resulting literal (or "").
func (b *Builder) BuildAPMServiceLink(fromMs, toMs int64, serviceName, env, tab string) string {
	params := url.Values{}
	params.Set("live", "true")
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if catalogEnv := APMCatalogEnvExact(env); catalogEnv != "" {
		if filterValue, err := json.Marshal([]string{fmt.Sprintf(`deployment_environment="%s"`, catalogEnv)}); err == nil {
			params.Set("filter", string(filterValue))
		}
	}
	if tab != "" {
		params.Set("activeServicePanelTab", tab)
	}
	if serviceName != "" {
		return b.orgURL(RouteServiceCatalog+"/"+url.PathEscape(serviceName)) + "?" + params.Encode()
	}
	return b.orgURL(RouteServiceCatalog) + "?" + params.Encode()
}

// BuildDatabasesLink creates a deep link to the databases discovery page
func (b *Builder) BuildDatabasesLink() string {
	return b.orgURL(RouteDatabases)
}

// BuildDatabaseLink creates a deep link to a single database page by ID.
func (b *Builder) BuildDatabaseLink(databaseID string) string {
	if strings.TrimSpace(databaseID) == "" {
		return b.BuildDatabasesLink()
	}
	base := b.orgURL(RouteDatabases + "/" + url.PathEscape(databaseID))
	if b.clusterID != "" {
		params := url.Values{}
		params.Set("cluster", b.clusterID)
		return base + "?" + params.Encode()
	}
	return base
}

// BuildAlertingGroupsLink creates a deep link to the alerting groups page
func (b *Builder) BuildAlertingGroupsLink() string {
	return b.orgURL(RouteAlertingGroups)
}

// BuildAlertRuleLink creates a deep link to a specific alert rule inside its alert group.
func (b *Builder) BuildAlertRuleLink(ruleID, groupID string) string {
	params := url.Values{}
	if ruleID != "" {
		params.Set("rule", ruleID)
	}
	if groupID != "" {
		params.Set("group_id", groupID)
	}
	if len(params) == 0 {
		return b.BuildAlertingGroupsLink()
	}
	return b.BuildAlertingGroupsLink() + "?" + params.Encode()
}

// BuildAlertGroupLink creates a deep link to the alert groups page filtered by group name.
func (b *Builder) BuildAlertGroupLink(groupName string) string {
	if strings.TrimSpace(groupName) == "" {
		return b.BuildAlertingGroupsLink()
	}
	return b.BuildAlertingGroupsLink() + "?" + url.Values{"alertGroupNames": {groupName}}.Encode()
}

// BuildRUMApplicationsLink creates a deep link to the RUM applications list;
// zero bounds leave the page on its default window.
func (b *Builder) BuildRUMApplicationsLink(fromMs, toMs int64) string {
	if fromMs == 0 && toMs == 0 {
		return b.orgURL(RouteRUMApplications)
	}
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	return b.orgURL(RouteRUMApplications) + "?" + params.Encode()
}

// RUMLinkParams scopes a RUM application page; empty fields are left off the link.
type RUMLinkParams struct {
	App, Env, Platform string
	// Tab is the page tab, such as performance or sessions.
	Tab       string
	SessionID string
}

// BuildRUMLink creates a deep link to one RUM application's page.
func (b *Builder) BuildRUMLink(fromMs, toMs int64, p RUMLinkParams) string {
	params := url.Values{}
	params.Set("application", p.App)
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	for key, value := range map[string]string{"environment": p.Env, "platform": p.Platform, "rumTab": p.Tab, "sessionId": p.SessionID} {
		if value != "" {
			params.Set(key, value)
		}
	}
	return b.orgURL(RouteRUM) + "?" + params.Encode()
}

// BuildWorkspaceOverviewLink creates a deep link to the workspace overview page.
func (b *Builder) BuildWorkspaceOverviewLink() string {
	return b.orgURL(RouteOverview)
}

type AlertRuleReference struct {
	RuleID    string
	GroupID   string
	GroupName string
}

func (b *Builder) AlertRuleMeta(rule AlertRuleReference) mcp.Meta {
	params := url.Values{"rule": {rule.RuleID}, "group_id": {rule.GroupID}}
	meta := ToMetaWithLink(b.BuildAlertingGroupsLink()+"?"+params.Encode(), "Open alert")
	if strings.TrimSpace(rule.GroupName) != "" {
		groupParams := url.Values{"alertGroupNames": {rule.GroupName}}
		meta["links"] = append(meta["links"].([]map[string]string), map[string]string{
			"label": "Open group",
			"url":   b.BuildAlertingGroupsLink() + "?" + groupParams.Encode(),
		})
	}
	return meta
}

// BuildNotificationChannelsLink creates a deep link to the notification channels settings page
func (b *Builder) BuildNotificationChannelsLink() string {
	return b.orgURL(RouteNotificationChannels)
}

// BuildDashboardsIndexLink creates a deep link to the custom dashboards list in the Last9 UI.
func (b *Builder) BuildDashboardsIndexLink() string {
	return b.orgURL(RouteDashboards)
}

// BuildDashboardLink creates a deep link to a single custom dashboard by ID.
func (b *Builder) BuildDashboardLink(dashboardID string) string {
	return b.orgURL(RouteDashboards + "/" + url.PathEscape(dashboardID))
}

// BuildDashboardSnapshotLink creates a deep link to a frozen dashboard snapshot by ID.
func (b *Builder) BuildDashboardSnapshotLink(snapshotID string) string {
	return b.orgURL(RouteDashboards + "/snapshots/" + url.PathEscape(snapshotID))
}

// BuildLoopsLink creates a deep link to the Loops list in the Last9 UI.
func (b *Builder) BuildLoopsLink() string {
	return b.orgURL(RouteLoops)
}

// BuildLoopLink creates a deep link to a single Loop by id.
func (b *Builder) BuildLoopLink(loopID string) string {
	return b.orgURL(RouteLoops + "/" + url.PathEscape(loopID))
}

// BuildLoopsConnectorsLink creates a deep link to Loops Connectors (or one connector slug).
func (b *Builder) BuildLoopsConnectorsLink(slug string) string {
	if strings.TrimSpace(slug) == "" {
		return b.orgURL(RouteLoops + "/connectors")
	}
	return b.orgURL(RouteLoops + "/connectors/" + url.PathEscape(slug))
}

// ProfilesLinkParams are the Profiles page filters. Cluster is the k8s cluster
// name (resources['k8s.cluster.name']), not the Last9 cluster ID.
type ProfilesLinkParams struct {
	Service     string
	Env         string
	Cluster     string
	Namespace   string
	Runtime     string
	ProfileType string
	ProfileTab  string
}

// BuildProfilesLink creates a deep link to the Profiles page. Only non-empty
// params are set; the builder's cluster ID is never used here.
func (b *Builder) BuildProfilesLink(fromMs, toMs int64, p ProfilesLinkParams) string {
	params := url.Values{}
	params.Set("from", fmt.Sprintf("%d", fromMs/1000))
	params.Set("to", fmt.Sprintf("%d", toMs/1000))
	for key, value := range map[string]string{
		"service":     p.Service,
		"env":         p.Env,
		"cluster":     p.Cluster,
		"namespace":   p.Namespace,
		"runtime":     p.Runtime,
		"profileType": p.ProfileType,
		"profileTab":  p.ProfileTab,
	} {
		if value != "" {
			params.Set(key, value)
		}
	}
	return b.orgURL(RouteProfiles) + "?" + params.Encode()
}

// BuildKubernetesLink creates a deep link to the Kubernetes workloads view.
// The dashboard takes the Last9 cluster ID as cluster and the K8s cluster as
// clusterName.
func (b *Builder) BuildKubernetesLink(cluster, namespace string) string {
	params := url.Values{}
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if strings.TrimSpace(cluster) != "" {
		params.Set("clusterName", strings.TrimSpace(cluster))
	}
	if strings.TrimSpace(namespace) != "" {
		params.Set("namespace", strings.TrimSpace(namespace))
	}
	u := b.orgURL(RouteKubernetes)
	if encoded := params.Encode(); encoded != "" {
		return u + "?" + encoded
	}
	return u
}

// HostLinkParams identifies one host for BuildHostLink. The zero value links
// to the Hosts list.
type HostLinkParams struct {
	Name     string // path segment, e.g. the nodename
	Instance string // instance label; the detail page queries by it (hostIP)
	Job      string // scrape job; the detail page picks its queries by it
}

// BuildHostLink creates a deep link to Hosts or Host Details.
func (b *Builder) BuildHostLink(h HostLinkParams, fromMs, toMs int64) string {
	route := RouteHosts
	if name := strings.TrimSpace(h.Name); name != "" {
		route += "/" + url.PathEscape(name)
	}
	params := url.Values{}
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if inst := strings.TrimSpace(h.Instance); inst != "" {
		params.Set("hostIP", inst)
	}
	if job := strings.TrimSpace(h.Job); job != "" {
		params.Set("job", job)
	}
	if fromMs > 0 && toMs > 0 {
		params.Set("from", fmt.Sprintf("%d", fromMs/1000))
		params.Set("to", fmt.Sprintf("%d", toMs/1000))
	}
	u := b.orgURL(route)
	if encoded := params.Encode(); encoded != "" {
		return u + "?" + encoded
	}
	return u
}

// BuildGrafanaLink creates a deep link to the embedded Grafana page at the
// given Grafana path (e.g. /dashboards or /d/<uid>).
func (b *Builder) BuildGrafanaLink(grafanaPath string) string {
	params := url.Values{}
	params.Set("url", grafanaProxyPrefix+grafanaPath)
	return b.orgURL(RouteGrafana) + "?" + params.Encode()
}

// ToMeta converts a dashboard URL to MCP Meta format
func ToMeta(dashboardURL string) mcp.Meta {
	return mcp.Meta{
		"reference_url": dashboardURL,
	}
}
