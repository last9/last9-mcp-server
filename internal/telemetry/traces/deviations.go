package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	attributeDeviationsEndpoint = "/cat/api/traces/v2/attribute-deviations"
	attributeDeviationsVersion  = "trace-attribute-deviations/v1"
	maxDeviationWindow          = 15 * time.Minute
)

// Request bounds, mirroring the endpoint's v1 limits so bad values fail here by name.
const (
	deviationMaxCandidates        = 8
	deviationRankedResultsDefault = 10
	deviationRankedResultsMax     = 10
	deviationMinimumCohortDefault = 100
	deviationMinimumCohortMin     = 20
	deviationValueSupportDefault  = 20
	deviationValueSupportMin      = 10
	deviationLookbackMaxMinutes   = 15
)

type GetTraceAttributeDeviationsArgs struct {
	ComparisonMode      string                   `json:"comparison_mode" jsonschema:"(Required) Cohort comparison: latency, errors, or time"`
	ServiceName         string                   `json:"service_name" jsonschema:"(Required) Exact service name to analyze"`
	Environment         string                   `json:"environment" jsonschema:"(Required) Exact deployment.environment value"`
	Operation           string                   `json:"operation,omitempty" jsonschema:"Optional exact span/operation name"`
	Filters             []map[string]interface{} `json:"filters,omitempty" jsonschema:"Additional trace JSON conditions"`
	CandidateAttributes []string                 `json:"candidate_attributes,omitempty" jsonschema:"Up to 8 discovered fields, omit for safe discovery"`
	LatencyThresholdMs  float64                  `json:"latency_threshold_ms,omitempty" jsonschema:"Latency split in milliseconds; required for latency mode"`
	StartTimeISO        string                   `json:"start_time_iso,omitempty" jsonschema:"Current/analysis window start in RFC3339"`
	EndTimeISO          string                   `json:"end_time_iso,omitempty" jsonschema:"Current/analysis window end in RFC3339"`
	LookbackMinutes     int                      `json:"lookback_minutes,omitempty" jsonschema:"Lookback ending now; default 15, maximum 15"`
	BaselineStartISO    string                   `json:"baseline_start_time_iso,omitempty" jsonschema:"(Required for time mode) Equal-duration baseline start in RFC3339"`
	BaselineEndISO      string                   `json:"baseline_end_time_iso,omitempty" jsonschema:"(Required for time mode) Equal-duration baseline end in RFC3339"`
	MinimumCohortSize   int                      `json:"minimum_cohort_size,omitempty" jsonschema:"Minimum spans required in each cohort; default 100, minimum 20"`
	MinimumValueSupport int                      `json:"minimum_value_support,omitempty" jsonschema:"Minimum pooled observations for a ranked value; default 20, minimum 10"`
	Limit               int                      `json:"limit,omitempty" jsonschema:"Maximum ranked deviations; default 10, maximum 10"`
	Region              string                   `json:"region,omitempty" jsonschema:"Region to query (optional). Defaults to configured region."`
}

type deviationAPIRequest struct {
	ContractVersion string                 `json:"contract_version"`
	Scope           deviationAPIScope      `json:"scope"`
	Comparison      deviationAPIComparison `json:"comparison"`
	Candidates      deviationAPICandidates `json:"candidates"`
	Limits          deviationAPILimits     `json:"limits"`
}

type deviationAPIScope struct {
	ServiceName string                   `json:"service_name"`
	Environment string                   `json:"environment"`
	Operation   string                   `json:"operation,omitempty"`
	Filters     []map[string]interface{} `json:"filters,omitempty"`
}

type deviationAPIComparison struct {
	Mode               string             `json:"mode"`
	Target             deviationAPIWindow `json:"target"`
	Control            deviationAPIWindow `json:"control"`
	LatencyThresholdMs *float64           `json:"latency_threshold_ms"`
}

type deviationAPIWindow struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type deviationAPICandidates struct {
	Attributes   []string `json:"attributes"`
	AutoDiscover bool     `json:"auto_discover"`
}

// Candidate, per-attribute value, and representative budgets are omitted so the
// endpoint applies its own defaults.
type deviationAPILimits struct {
	MinimumCohortSize    int `json:"minimum_cohort_size"`
	MinimumValueSupport  int `json:"minimum_value_support"`
	MaximumRankedResults int `json:"maximum_ranked_results"`
}

// AttributeDeviation is one ranked attribute value from the deviations endpoint.
type AttributeDeviation struct {
	Attribute            string  `json:"attribute"`
	Value                any     `json:"value"`
	TargetCount          float64 `json:"target_count"`
	ControlCount         float64 `json:"control_count"`
	PercentagePointDelta float64 `json:"percentage_point_delta"`
	Rank                 int     `json:"rank"`
	Interpretation       string  `json:"interpretation,omitempty"`
}

// AttributeDeviations is the ranked part of an attribute-deviations response.
type AttributeDeviations struct {
	Deviations []AttributeDeviation
	Warnings   []string
}

func NewGetTraceAttributeDeviationsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTraceAttributeDeviationsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetTraceAttributeDeviationsArgs) (*mcp.CallToolResult, any, error) {
		cfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		request, err := buildDeviationAPIRequest(args, utils.Now())
		if err != nil {
			return nil, nil, err
		}
		body, err := callAttributeDeviationsAPI(ctx, client, cfg, request)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Meta:    deeplink.ToMeta(deviationTracesLink(cfg, request)),
			Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		}, nil, nil
	}
}

// deviationTracesLink opens the Traces explorer over the analysis window,
// scoped to the same service, environment, operation, and filters.
func deviationTracesLink(cfg models.Config, request deviationAPIRequest) string {
	scope := request.Scope
	conditions := []interface{}{
		map[string]interface{}{"$eq": []interface{}{"ServiceName", scope.ServiceName}},
		map[string]interface{}{"$eq": []interface{}{ResourceAttributeField("deployment.environment"), scope.Environment}},
	}
	if scope.Operation != "" {
		conditions = append(conditions, map[string]interface{}{"$eq": []interface{}{"SpanName", scope.Operation}})
	}
	for _, filter := range scope.Filters {
		conditions = append(conditions, filter)
	}
	pipeline := []map[string]interface{}{
		{"type": "filter", "query": map[string]interface{}{"$and": conditions}},
	}
	target := request.Comparison.Target
	return deeplink.NewBuilderForConfig(cfg).BuildTracesLink(target.Start.UnixMilli(), target.End.UnixMilli(), pipeline, "", "")
}

// QueryTraceAttributeDeviations runs the get_trace_attribute_deviations analysis
// and returns its ranked values and evidence warnings.
func QueryTraceAttributeDeviations(ctx context.Context, client *http.Client, cfg models.Config, args GetTraceAttributeDeviationsArgs) (AttributeDeviations, error) {
	body, err := fetchAttributeDeviations(ctx, client, cfg, args)
	if err != nil {
		return AttributeDeviations{}, err
	}
	var envelope struct {
		Evidence struct {
			Warnings []string `json:"warnings"`
		} `json:"evidence"`
		Data struct {
			Deviations []AttributeDeviation `json:"deviations"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return AttributeDeviations{}, newTraceInvalidResponseError(err)
	}
	result := AttributeDeviations{Deviations: envelope.Data.Deviations, Warnings: envelope.Evidence.Warnings}
	if result.Warnings == nil {
		result.Warnings = []string{}
	}
	return result, nil
}

func fetchAttributeDeviations(ctx context.Context, client *http.Client, cfg models.Config, args GetTraceAttributeDeviationsArgs) ([]byte, error) {
	request, err := buildDeviationAPIRequest(args, utils.Now())
	if err != nil {
		return nil, err
	}
	return callAttributeDeviationsAPI(ctx, client, cfg, request)
}

func buildDeviationAPIRequest(args GetTraceAttributeDeviationsArgs, now time.Time) (deviationAPIRequest, error) {
	if strings.TrimSpace(args.ServiceName) == "" || strings.TrimSpace(args.Environment) == "" {
		return deviationAPIRequest{}, fmt.Errorf("service_name and environment are required")
	}
	mode := strings.ToLower(strings.TrimSpace(args.ComparisonMode))
	if mode != "latency" && mode != "errors" && mode != "time" {
		return deviationAPIRequest{}, fmt.Errorf("comparison_mode must be latency, errors, or time")
	}
	for i, filter := range args.Filters {
		// Normalize operator casing first: the policy walk only descends into
		// canonical logical operators, so $AND would hide its operands from it.
		if err := normalizeTraceFilterOperators(filter, fmt.Sprintf("filters[%d]", i)); err != nil {
			return deviationAPIRequest{}, err
		}
		rewriteLegacyDotNotationFields(filter)
	}
	if err := validateDeviationFilterFields(args.Filters, "filters"); err != nil {
		return deviationAPIRequest{}, err
	}
	sanitizedFilters, err := SanitizeTraceFilterConditions(args.Filters, "filters")
	if err != nil {
		return deviationAPIRequest{}, err
	}
	args.Filters = sanitizedFilters
	target, err := deviationTargetWindow(args, now)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	control, err := deviationControlWindow(args, mode, target)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	threshold, err := deviationLatencyThreshold(mode, args.LatencyThresholdMs)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	limits, err := deviationLimits(args)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	return newDeviationAPIRequest(args, mode, target, control, threshold, limits), nil
}

var deviationAllowedFilterFields = map[string]struct{}{
	"ServiceName": {}, "SpanName": {}, "SpanKind": {}, "StatusCode": {},
	"StatusMessage": {}, "Duration": {}, "Environment": {},
}

var deviationUnsafeFilterTokens = []string{
	"authorization", "cookie", "password", "secret", "token", "body", "statement",
	"query_string", "url.full", "user.", "account", "session", "device", "client.address",
	"ip.address", "client.ip", "source.ip", "destination.ip", "process.command", "process.executable",
	"trace_id", "traceid", "span_id", "spanid", "pod", "instance", "container.id", "host.name",
	"process.pid", "end_time", "start_time", "timestamp", "deployment.environment", "service.name",
	"process.", "os.type", "telemetry.distro", "deployment.segment", "telemetry.sdk", "code.function",
	"code.lineno", "org.", "organization", "net.sock.peer", "net.peer", "os.description",
}

func validateDeviationFilterFields(value interface{}, path string) error {
	switch typed := value.(type) {
	case []map[string]interface{}:
		for i, item := range typed {
			if err := validateDeviationFilterFields(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case []interface{}:
		for i, item := range typed {
			if err := validateDeviationFilterFields(item, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for key, item := range typed {
			if _, isLogical := traceFilterLogicalOperators[key]; isLogical {
				if err := validateDeviationFilterFields(item, path+"."+key); err != nil {
					return err
				}
				continue
			}
			if args, ok := item.([]interface{}); ok && len(args) > 0 {
				if field, ok := args[0].(string); ok {
					if err := validateDeviationFilterField(field, path+"."+key+"[0]"); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func validateDeviationFilterField(field, path string) error {
	if _, ok := deviationAllowedFilterFields[field]; ok {
		return nil
	}
	attribute, bracketed := deviationFilterAttribute(field)
	if bracketed && !deviationUnsafeFilterAttribute(attribute) {
		return nil
	}
	reason := "the deviations endpoint accepts ServiceName, SpanName, SpanKind, StatusCode, StatusMessage, Duration, Environment, and safe attributes['…']/resources['…'] fields"
	if bracketed {
		reason = "this discovered field is excluded by the deviations endpoint's sensitive or high-cardinality policy"
	}
	return fmt.Errorf("invalid filter field %q at %s: %s; use get_traces to filter on this field and aggregate the result instead", field, path, reason)
}

func deviationFilterAttribute(field string) (string, bool) {
	for _, prefix := range []string{"attributes['", "resources['"} {
		if strings.HasPrefix(field, prefix) && strings.HasSuffix(field, "']") {
			attribute := field[len(prefix) : len(field)-2]
			return attribute, attribute != "" && len(attribute) <= 128 && !strings.Contains(attribute, "'")
		}
	}
	return "", false
}

func deviationUnsafeFilterAttribute(attribute string) bool {
	attribute = strings.ToLower(strings.TrimSpace(attribute))
	for _, token := range deviationUnsafeFilterTokens {
		if strings.Contains(token, ".") || strings.Contains(token, "_") {
			if strings.Contains(attribute, token) {
				return true
			}
			continue
		}
		if attribute == token || strings.HasPrefix(attribute, token+".") || strings.HasSuffix(attribute, "."+token) || strings.Contains(attribute, "."+token+".") {
			return true
		}
	}
	return false
}

// deviationLimits defaults zero values and rejects out-of-range ones instead of clamping.
func deviationLimits(args GetTraceAttributeDeviationsArgs) (deviationAPILimits, error) {
	if len(args.CandidateAttributes) > deviationMaxCandidates {
		return deviationAPILimits{}, fmt.Errorf("candidate_attributes accepts at most %d attributes, got %d", deviationMaxCandidates, len(args.CandidateAttributes))
	}
	cohort := args.MinimumCohortSize
	if cohort == 0 {
		cohort = deviationMinimumCohortDefault
	} else if cohort < deviationMinimumCohortMin {
		return deviationAPILimits{}, fmt.Errorf("minimum_cohort_size must be at least %d", deviationMinimumCohortMin)
	}
	support := args.MinimumValueSupport
	if support == 0 {
		support = deviationValueSupportDefault
	} else if support < deviationValueSupportMin {
		return deviationAPILimits{}, fmt.Errorf("minimum_value_support must be at least %d", deviationValueSupportMin)
	}
	limit := args.Limit
	if limit == 0 {
		limit = deviationRankedResultsDefault
	} else if limit < 1 || limit > deviationRankedResultsMax {
		return deviationAPILimits{}, fmt.Errorf("limit must be between 1 and %d", deviationRankedResultsMax)
	}
	return deviationAPILimits{
		MinimumCohortSize:    cohort,
		MinimumValueSupport:  support,
		MaximumRankedResults: limit,
	}, nil
}

func deviationTargetWindow(args GetTraceAttributeDeviationsArgs, now time.Time) (deviationAPIWindow, error) {
	params := map[string]interface{}{}
	if args.StartTimeISO != "" {
		params["start_time_iso"] = args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		params["end_time_iso"] = args.EndTimeISO
	}
	if args.LookbackMinutes != 0 {
		if args.LookbackMinutes < 0 || args.LookbackMinutes > deviationLookbackMaxMinutes {
			return deviationAPIWindow{}, fmt.Errorf("lookback_minutes must be between 1 and %d, got %d", deviationLookbackMaxMinutes, args.LookbackMinutes)
		}
		params["lookback_minutes"] = args.LookbackMinutes
	}
	start, end, err := utils.GetTimeRangeAt(params, deviationLookbackMaxMinutes, now)
	if err != nil {
		return deviationAPIWindow{}, err
	}
	if end.Sub(start) > maxDeviationWindow {
		return deviationAPIWindow{}, fmt.Errorf("the effective window from start_time_iso/end_time_iso must not exceed %d minutes, got %s", deviationLookbackMaxMinutes, end.Sub(start))
	}
	return deviationAPIWindow{Start: start, End: end}, nil
}

func deviationControlWindow(args GetTraceAttributeDeviationsArgs, mode string, target deviationAPIWindow) (deviationAPIWindow, error) {
	if mode != "time" {
		return target, nil
	}
	// Same parser as the target window: a format valid in start_time_iso must not
	// be rejected in its baseline sibling.
	start, err := utils.ParseToolTimestamp(args.BaselineStartISO)
	if err != nil {
		return deviationAPIWindow{}, fmt.Errorf("baseline_start_time_iso %q is not a supported timestamp: %w", args.BaselineStartISO, err)
	}
	end, err := utils.ParseToolTimestamp(args.BaselineEndISO)
	if err != nil {
		return deviationAPIWindow{}, fmt.Errorf("baseline_end_time_iso %q is not a supported timestamp: %w", args.BaselineEndISO, err)
	}
	if !end.After(start) {
		return deviationAPIWindow{}, fmt.Errorf("baseline_end_time_iso %q must be after baseline_start_time_iso %q", args.BaselineEndISO, args.BaselineStartISO)
	}
	control := deviationAPIWindow{Start: start, End: end}
	if end.Sub(start) != target.End.Sub(target.Start) {
		return deviationAPIWindow{}, fmt.Errorf("baseline and target windows must be equal in duration")
	}
	if start.Before(target.End) && target.Start.Before(end) {
		return deviationAPIWindow{}, fmt.Errorf("baseline and target windows must not overlap")
	}
	return control, nil
}

func deviationLatencyThreshold(mode string, value float64) (*float64, error) {
	if mode == "latency" {
		if value <= 0 {
			return nil, fmt.Errorf("latency_threshold_ms must be positive for latency mode")
		}
		return &value, nil
	}
	if value != 0 {
		return nil, fmt.Errorf("latency_threshold_ms is only valid for latency mode")
	}
	return nil, nil
}

func newDeviationAPIRequest(args GetTraceAttributeDeviationsArgs, mode string, target, control deviationAPIWindow, threshold *float64, limits deviationAPILimits) deviationAPIRequest {
	return deviationAPIRequest{
		ContractVersion: attributeDeviationsVersion,
		Scope:           deviationAPIScope{ServiceName: args.ServiceName, Environment: args.Environment, Operation: args.Operation, Filters: args.Filters},
		Comparison:      deviationAPIComparison{Mode: mode, Target: target, Control: control, LatencyThresholdMs: threshold},
		Candidates:      deviationAPICandidates{Attributes: args.CandidateAttributes, AutoDiscover: len(args.CandidateAttributes) == 0},
		Limits:          limits,
	}
}

func callAttributeDeviationsAPI(ctx context.Context, client *http.Client, cfg models.Config, payload deviationAPIRequest) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	query := url.Values{}
	query.Set("region", cfg.Region)
	endpoint := cfg.APIBaseURL + attributeDeviationsEndpoint + "?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	request.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	request.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))
	request.Header.Set(constants.HeaderUserAgent, constants.UserAgentLast9MCP)
	response, err := client.Do(request)
	if err != nil {
		return nil, newTraceTransportError(err)
	}
	defer response.Body.Close()
	// Status before body: newTraceHTTPError echoes only 400/422 (sanitized), drains 5xx.
	if response.StatusCode != http.StatusOK {
		return nil, newTraceHTTPError(response)
	}
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if readErr != nil {
		return nil, newTraceInvalidResponseError(readErr)
	}
	if !json.Valid(responseBody) {
		return nil, newTraceInvalidResponseError(nil)
	}
	if err := checkEvidenceContract(responseBody, attributeDeviationsVersion); err != nil {
		return nil, err
	}
	return responseBody, nil
}
