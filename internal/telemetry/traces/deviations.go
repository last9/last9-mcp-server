package traces

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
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
	deviationRankedResultsDefault = 5
	deviationRankedResultsMax     = 10
	deviationReturnedResultsMax   = 5
	deviationMinimumCohortDefault = 100
	deviationMinimumCohortMin     = 20
	deviationValueSupportDefault  = 20
	deviationValueSupportMin      = 10
	deviationLookbackMaxMinutes   = 15
	deviationMaxResponseBodyBytes = 4 << 20
)

type GetTraceAttributeDeviationsArgs struct {
	ComparisonMode      string                   `json:"comparison_mode" jsonschema:"(Required) Cohort comparison: latency, errors, or time"`
	ServiceName         string                   `json:"service_name" jsonschema:"(Required) Exact service name to analyze"`
	Environment         string                   `json:"environment" jsonschema:"(Required) Exact deployment.environment value"`
	Operation           string                   `json:"operation,omitempty" jsonschema:"Optional exact span/operation name"`
	Population          string                   `json:"population,omitempty" jsonschema:"Population scope: service when operation is absent, operation when operation is present; the default is derived from operation"`
	Filters             []map[string]interface{} `json:"filters,omitempty" jsonschema:"Optional additional trace filter conditions in trace JSON operator form"`
	CandidateAttributes []string                 `json:"candidate_attributes,omitempty" jsonschema:"Candidate attributes from get_trace_attributes_for_pipeline; maximum 8. Omit for bounded safe discovery."`
	LatencyThresholdMs  *float64                 `json:"latency_threshold_ms,omitempty" jsonschema:"Latency split in milliseconds; use exactly one latency selector in latency mode"`
	LatencyPercentile   *float64                 `json:"latency_percentile,omitempty" jsonschema:"Whole-number latency percentile in the same scoped population; greater than 0 and less than 100; use exactly one latency selector in latency mode"`
	StartTimeISO        string                   `json:"start_time_iso,omitempty" jsonschema:"Current/analysis window start in RFC3339"`
	EndTimeISO          string                   `json:"end_time_iso,omitempty" jsonschema:"Current/analysis window end in RFC3339"`
	LookbackMinutes     int                      `json:"lookback_minutes,omitempty" jsonschema:"Lookback ending now; default 15, maximum 15"`
	BaselineStartISO    string                   `json:"baseline_start_time_iso,omitempty" jsonschema:"(Required for time mode) Equal-duration baseline start in RFC3339"`
	BaselineEndISO      string                   `json:"baseline_end_time_iso,omitempty" jsonschema:"(Required for time mode) Equal-duration baseline end in RFC3339"`
	MinimumCohortSize   int                      `json:"minimum_cohort_size,omitempty" jsonschema:"Minimum spans required in each cohort; default 100, minimum 20"`
	MinimumValueSupport int                      `json:"minimum_value_support,omitempty" jsonschema:"Minimum pooled observations for a ranked value; default 20, minimum 10"`
	Limit               int                      `json:"limit,omitempty" jsonschema:"Requested ranked deviations; default 5. Values 6-10 are accepted for legacy compatibility, but at most 5 are returned with truncation metadata."`
}

type deviationAPIRequest struct {
	ContractVersion string                 `json:"contract_version"`
	Scope           deviationAPIScope      `json:"scope"`
	Comparison      deviationAPIComparison `json:"comparison"`
	Candidates      deviationAPICandidates `json:"candidates"`
	Limits          deviationAPILimits     `json:"limits"`
}

type deviationAPIScope struct {
	ServiceName string `json:"service_name"`
	Environment string `json:"environment"`
	Operation   string `json:"operation,omitempty"`
	// The deployed endpoint rejects population as an unknown scope key. Keep it
	// local until the backend accepts the advertised forward-compatible field.
	Population string                   `json:"-"`
	Filters    []map[string]interface{} `json:"filters,omitempty"`
}

type deviationAPIComparison struct {
	Mode               string             `json:"mode"`
	Target             deviationAPIWindow `json:"target"`
	Control            deviationAPIWindow `json:"control"`
	LatencyThresholdMs *float64           `json:"latency_threshold_ms,omitempty"`
	LatencyPercentile  *float64           `json:"latency_percentile,omitempty"`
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

type AttributeDeviation struct {
	Attribute            string  `json:"attribute"`
	Value                any     `json:"value"`
	TargetCount          float64 `json:"target_count"`
	ControlCount         float64 `json:"control_count"`
	PercentagePointDelta float64 `json:"percentage_point_delta"`
	Rank                 int     `json:"rank"`
	Interpretation       string  `json:"interpretation,omitempty"`
}

type AttributeDeviations struct {
	Deviations []AttributeDeviation
	Warnings   []string
}

func NewGetTraceAttributeDeviationsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTraceAttributeDeviationsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetTraceAttributeDeviationsArgs) (*mcp.CallToolResult, any, error) {
		request, err := buildDeviationAPIRequest(args, utils.Now())
		if err != nil {
			return nil, nil, err
		}
		body, err := callAttributeDeviationsAPI(ctx, client, cfg, request)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{
			Meta:              deeplink.ToMeta(deviationTracesLink(cfg, request)),
			Content:           []mcp.Content{&mcp.TextContent{Text: string(body)}},
			StructuredContent: json.RawMessage(body),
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
	return deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildTracesLink(target.Start.UnixMilli(), target.End.UnixMilli(), pipeline, "", "")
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
	population, err := deviationPopulation(args)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	for _, filter := range args.Filters {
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
	threshold, percentile, err := deviationLatencySelectors(mode, args.LatencyThresholdMs, args.LatencyPercentile)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	limits, err := deviationLimits(args)
	if err != nil {
		return deviationAPIRequest{}, err
	}
	return newDeviationAPIRequest(args, population, mode, target, control, threshold, percentile, limits), nil
}

func deviationPopulation(args GetTraceAttributeDeviationsArgs) (string, error) {
	population := strings.ToLower(strings.TrimSpace(args.Population))
	operationPresent := strings.TrimSpace(args.Operation) != ""
	if population == "" {
		if operationPresent {
			return "operation", nil
		}
		return "service", nil
	}
	switch population {
	case "service":
		if operationPresent {
			return "", fmt.Errorf("operation must be omitted when population is service")
		}
	case "operation":
		if !operationPresent {
			return "", fmt.Errorf("operation is required when population is operation")
		}
	default:
		return "", fmt.Errorf("population must be service or operation")
	}
	return population, nil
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

func deviationLatencySelectors(mode string, thresholdValue, percentileValue *float64) (*float64, *float64, error) {
	if mode == "latency" {
		if (thresholdValue != nil) == (percentileValue != nil) {
			return nil, nil, fmt.Errorf("latency mode requires exactly one of latency_threshold_ms or latency_percentile")
		}
		if thresholdValue != nil && *thresholdValue <= 0 {
			return nil, nil, fmt.Errorf("latency_threshold_ms must be positive for latency mode")
		}
		if percentileValue != nil && (*percentileValue <= 0 || *percentileValue >= 100) {
			return nil, nil, fmt.Errorf("latency_percentile must be greater than 0 and less than 100")
		}
		if percentileValue != nil && math.Trunc(*percentileValue) != *percentileValue {
			return nil, nil, fmt.Errorf("latency_percentile must be a whole number")
		}
		if thresholdValue != nil {
			return thresholdValue, nil, nil
		}
		return nil, percentileValue, nil
	}
	if thresholdValue != nil || percentileValue != nil {
		return nil, nil, fmt.Errorf("latency threshold selectors are only valid for latency mode")
	}
	return nil, nil, nil
}

func newDeviationAPIRequest(args GetTraceAttributeDeviationsArgs, population, mode string, target, control deviationAPIWindow, threshold, percentile *float64, limits deviationAPILimits) deviationAPIRequest {
	return deviationAPIRequest{
		ContractVersion: attributeDeviationsVersion,
		Scope:           deviationAPIScope{ServiceName: args.ServiceName, Environment: args.Environment, Operation: args.Operation, Population: population, Filters: args.Filters},
		Comparison:      deviationAPIComparison{Mode: mode, Target: target, Control: control, LatencyThresholdMs: threshold, LatencyPercentile: percentile},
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
	responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, deviationMaxResponseBodyBytes+1))
	if readErr != nil {
		return nil, newTraceInvalidResponseError(readErr)
	}
	if len(responseBody) > deviationMaxResponseBodyBytes {
		return nil, newTraceInvalidResponseError(fmt.Errorf("attribute-deviations response exceeds %d bytes", deviationMaxResponseBodyBytes))
	}
	if !json.Valid(responseBody) {
		return nil, newTraceInvalidResponseError(nil)
	}
	if err := checkEvidenceContract(responseBody, attributeDeviationsVersion); err != nil {
		return nil, err
	}
	if err := checkDeviationResponseContract(responseBody); err != nil {
		return nil, err
	}
	return responseBody, nil
}

// The handler forwards this body verbatim, so a payload that is not the promised
// envelope would have the model reasoning over fields that do not exist.
func checkDeviationResponseContract(body []byte) error {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return newTraceInvalidResponseError(err)
	}
	request, requestOK := rawObject(envelope["request"])
	if !requestOK || !rawJSONObject(request["scope"]) || !rawJSONObject(request["requested_window"]) || !rawJSONObject(request["effective_window"]) {
		return newTraceInvalidResponseError(fmt.Errorf("response request must contain object scope and windows"))
	}
	evidence, evidenceOK := rawObject(envelope["evidence"])
	if !evidenceOK || !rawBool(evidence["partial"]) || !rawBool(evidence["truncated"]) || !rawJSONArray(evidence["warnings"]) || !rawJSONObject(evidence["provenance"]) {
		return newTraceInvalidResponseError(fmt.Errorf("response evidence is missing required typed fields"))
	}
	interpretation, interpretationOK := rawObject(envelope["interpretation"])
	if !interpretationOK ||
		!rawEnum(interpretation["evidence_quality"], "high", "medium", "low", "insufficient") ||
		!rawEnum(interpretation["claim_type"], "observation", "correlation", "contribution") ||
		!rawString(interpretation["summary"]) || !rawJSONArray(interpretation["limitations"]) {
		return newTraceInvalidResponseError(fmt.Errorf("response interpretation is missing required typed fields"))
	}
	data, dataOK := rawObject(envelope["data"])
	var deviations []json.RawMessage
	if !dataOK || json.Unmarshal(data["deviations"], &deviations) != nil || deviations == nil {
		return newTraceInvalidResponseError(fmt.Errorf("response missing required data.deviations array"))
	}
	if len(deviations) > deviationReturnedResultsMax {
		return newTraceInvalidResponseError(fmt.Errorf(
			"response returned %d deviations; maximum supported is %d", len(deviations), deviationReturnedResultsMax))
	}
	return nil
}

func rawObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var object map[string]json.RawMessage
	err := json.Unmarshal(raw, &object)
	return object, len(raw) > 0 && err == nil && object != nil
}

func rawJSONObject(raw json.RawMessage) bool {
	_, ok := rawObject(raw)
	return ok
}

func rawJSONArray(raw json.RawMessage) bool {
	var array []json.RawMessage
	return len(raw) > 0 && json.Unmarshal(raw, &array) == nil && array != nil
}

// Token checks rather than plain Unmarshal: JSON null decodes into any Go scalar
// without error, and the schema does not allow null here.
func rawBool(raw json.RawMessage) bool {
	token := string(bytes.TrimSpace(raw))
	return token == "true" || token == "false"
}

func rawString(raw json.RawMessage) bool {
	_, ok := rawStringValue(raw)
	return ok
}

func rawStringValue(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

func rawEnum(raw json.RawMessage, allowed ...string) bool {
	value, ok := rawStringValue(raw)
	return ok && slices.Contains(allowed, value)
}
