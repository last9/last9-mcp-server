package deeplink

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// OpenV1Version is the current public deep-link contract version.
	OpenV1Version = "v1"
	// OpenV1RoutePrefix is the org-scoped dashboard entry route for stable deep links.
	OpenV1RoutePrefix = "open/v1"
	// MaxAttachedLinks caps how many labeled links are attached in Meta["links"].
	MaxAttachedLinks = 10

	openV1MillisThreshold int64 = 1_000_000_000_000
)

//go:embed v1/catalog.json
var catalogV1JSON []byte

// CatalogV1 describes the embedded public-safe v1 deep-link contract.
type CatalogV1 struct {
	Version string                    `json:"version"`
	Targets map[string]TargetV1Schema `json:"targets"`
}

// TargetV1Schema describes one stable deep-link target and its allowed parameters.
type TargetV1Schema struct {
	Required          []string                 `json:"required"`
	Optional          []string                 `json:"optional"`
	Parent            string                   `json:"parent,omitempty"`
	Charts            map[string]ChartV1Schema `json:"charts,omitempty"`
	SyntheticExamples []string                 `json:"synthetic_examples,omitempty"`
}

// ChartV1Schema lists the allowed signal keys for a chart inside a target.
type ChartV1Schema struct {
	Signals []string `json:"signals"`
}

// OpenV1Request holds typed inputs for building a versioned /open/v1 deep link.
type OpenV1Request struct {
	Target string
	Params map[string]string
	Series []string
	FromMs int64
	ToMs   int64
}

// OperationIdentity holds structured operation fields observed from APM queries.
type OperationIdentity struct {
	Service        string
	Env            string
	Operation      string
	OperationType  string
	OperationName  string
	OperationValue string
	NetPeerName    string
}

// LinkEntry is a single labeled link attached in MCP Meta["links"].
type LinkEntry struct {
	Label  string
	URL    string
	Target string
}

// ValidationError reports why an /open/v1 link request failed closed.
type ValidationError struct {
	Reason  string
	Message string
}

func (e *ValidationError) Error() string {
	return fmt.Sprintf("%s: %s", e.Reason, e.Message)
}

func newValidationError(reason, message string) error {
	return &ValidationError{Reason: reason, Message: message}
}

// ValidationReasonOf returns the stable reason code from a ValidationError.
func ValidationReasonOf(err error) string {
	var vErr *ValidationError
	if errors.As(err, &vErr) {
		return vErr.Reason
	}
	return ""
}

var (
	catalogV1Once sync.Once
	catalogV1Val  *CatalogV1
	catalogV1Err  error
)

// LoadCatalogV1 parses and caches the embedded v1 deep-link catalog.
func LoadCatalogV1() (*CatalogV1, error) {
	catalogV1Once.Do(func() {
		var cat CatalogV1
		if err := json.Unmarshal(catalogV1JSON, &cat); err != nil {
			catalogV1Err = fmt.Errorf("parse deeplink catalog v1: %w", err)
			return
		}
		if cat.Version != OpenV1Version {
			catalogV1Err = fmt.Errorf("unexpected catalog version %q", cat.Version)
			return
		}
		catalogV1Val = &cat
	})
	return catalogV1Val, catalogV1Err
}

// BuildOpenV1Link validates req against the embedded v1 catalog and encodes an
// org-scoped /open/v1 URL. It never accepts raw redirect URLs or emits live=true.
func (b *Builder) BuildOpenV1Link(req OpenV1Request) (string, error) {
	cat, err := LoadCatalogV1()
	if err != nil {
		return "", err
	}
	target := strings.TrimSpace(req.Target)
	spec, ok := cat.Targets[target]
	if !ok {
		return "", newValidationError("unknown_target", target)
	}
	allowed := allowedOpenV1Params(spec)
	query := url.Values{}
	query.Set("target", target)

	if err := encodeOpenV1Params(query, req.Params, allowed); err != nil {
		return "", err
	}
	if err := encodeOpenV1Cluster(query, allowed, b.clusterID); err != nil {
		return "", err
	}
	if err := encodeOpenV1TimeWindow(query, req.FromMs, req.ToMs); err != nil {
		return "", err
	}
	if err := encodeOpenV1Series(query, req.Series, allowed); err != nil {
		return "", err
	}
	for _, requiredKey := range spec.Required {
		if strings.TrimSpace(query.Get(requiredKey)) == "" {
			return "", newValidationError("missing_required_param", requiredKey)
		}
	}
	if err := validateOpenV1Chart(spec, query); err != nil {
		return "", err
	}
	return b.orgURL(OpenV1RoutePrefix) + "?" + query.Encode(), nil
}

func allowedOpenV1Params(spec TargetV1Schema) map[string]struct{} {
	allowed := make(map[string]struct{}, len(spec.Required)+len(spec.Optional))
	for _, k := range spec.Required {
		allowed[k] = struct{}{}
	}
	for _, k := range spec.Optional {
		allowed[k] = struct{}{}
	}
	return allowed
}

func isUnsafeControlRune(r rune) bool {
	return unicode.IsControl(r) || r == '\\'
}

// absoluteURLPrefix matches values that start like an absolute or
// scheme-relative URL. Param values name telemetry, never destinations.
var absoluteURLPrefix = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:)?//`)

func validateOpenV1Value(key, raw string) error {
	if strings.ContainsFunc(raw, isUnsafeControlRune) {
		return newValidationError("invalid_value", key+" contains control character")
	}
	if absoluteURLPrefix.MatchString(strings.TrimSpace(raw)) {
		return newValidationError("invalid_value", key+" must not be a URL")
	}
	return nil
}

func encodeOpenV1Params(query url.Values, params map[string]string, allowed map[string]struct{}) error {
	for rawKey, rawVal := range params {
		key := strings.TrimSpace(rawKey)
		if key == "target" {
			continue
		}
		if _, ok := allowed[key]; !ok {
			return newValidationError("unknown_param", key)
		}
		if err := validateOpenV1Value(key, rawVal); err != nil {
			return err
		}
		if val := strings.TrimSpace(rawVal); val != "" {
			if key == "from" || key == "to" {
				if err := validateOpenV1EpochSeconds(val); err != nil {
					return err
				}
			}
			query.Set(key, val)
		}
	}
	return nil
}

func encodeOpenV1Cluster(query url.Values, allowed map[string]struct{}, clusterID string) error {
	if query.Get("cluster") != "" || strings.TrimSpace(clusterID) == "" {
		return nil
	}
	if _, ok := allowed["cluster"]; !ok {
		return nil
	}
	if strings.ContainsFunc(clusterID, isUnsafeControlRune) {
		return newValidationError("invalid_value", "cluster contains control character")
	}
	query.Set("cluster", strings.TrimSpace(clusterID))
	return nil
}

func validateOpenV1EpochSeconds(raw string) error {
	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 || parsed >= openV1MillisThreshold {
		return newValidationError("invalid_time_window", "timestamps must be positive epoch seconds")
	}
	return nil
}

func encodeOpenV1TimeWindow(query url.Values, fromMs, toMs int64) error {
	rawFrom, rawTo := query.Get("from"), query.Get("to")
	if rawFrom != "" || rawTo != "" {
		if rawFrom == "" || rawTo == "" {
			return newValidationError("invalid_time_window", "both from and to are required")
		}
		fromSec, err := strconv.ParseInt(rawFrom, 10, 64)
		if err != nil {
			return newValidationError("invalid_time_window", "invalid from timestamp")
		}
		toSec, err := strconv.ParseInt(rawTo, 10, 64)
		if err != nil {
			return newValidationError("invalid_time_window", "invalid to timestamp")
		}
		if fromSec >= toSec {
			return newValidationError("invalid_time_window", "from must be less than to")
		}
		return nil
	}
	if fromMs == 0 && toMs == 0 {
		return nil
	}
	if fromMs <= 0 || toMs <= 0 || fromMs >= toMs {
		return newValidationError("invalid_time_window", "from must be less than to")
	}
	fromSec := fromMs / 1000
	toSec := toMs / 1000
	if fromSec <= 0 || toSec <= fromSec || toSec >= openV1MillisThreshold {
		return newValidationError("invalid_time_window", "invalid epoch seconds window")
	}
	query.Set("from", strconv.FormatInt(fromSec, 10))
	query.Set("to", strconv.FormatInt(toSec, 10))
	return nil
}

func encodeOpenV1Series(query url.Values, series []string, allowed map[string]struct{}) error {
	if len(series) == 0 {
		return nil
	}
	if _, ok := allowed["series"]; !ok {
		return newValidationError("unknown_param", "series")
	}
	for _, item := range series {
		if err := validateOpenV1Value("series", item); err != nil {
			return err
		}
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			query.Add("series", trimmed)
		}
	}
	return nil
}

func validateOpenV1Chart(spec TargetV1Schema, query url.Values) error {
	chart := query.Get("chart")
	signal := query.Get("signal")
	if chart == "" && signal == "" {
		return nil
	}
	chartSchema, ok := spec.Charts[chart]
	if !ok {
		return newValidationError("unknown_chart", chart)
	}
	if signal != "" && !slices.Contains(chartSchema.Signals, signal) {
		return newValidationError("unknown_signal", signal)
	}
	return nil
}

// BuildServiceOverviewLink returns an /open/v1 overview link, falling back to legacy if invalid.
func (b *Builder) BuildServiceOverviewLink(fromMs, toMs int64, service, env string) string {
	if strings.TrimSpace(service) != "" {
		if link, err := b.BuildOpenV1Link(OpenV1Request{
			Target: "service.overview",
			Params: nonEmptyMap(map[string]string{"service": service, "env": APMCatalogEnvExact(env)}),
			FromMs: fromMs,
			ToMs:   toMs,
		}); err == nil {
			return link
		}
	}
	return b.BuildAPMServiceLink(fromMs, toMs, service, env, "")
}

// BuildServiceOperationsLink returns an /open/v1 operations link, falling back to legacy if invalid.
func (b *Builder) BuildServiceOperationsLink(fromMs, toMs int64, service, env string) string {
	if strings.TrimSpace(service) != "" {
		if link, err := b.BuildOpenV1Link(OpenV1Request{
			Target: "service.operations",
			Params: nonEmptyMap(map[string]string{"service": service, "env": APMCatalogEnvExact(env)}),
			FromMs: fromMs,
			ToMs:   toMs,
		}); err == nil {
			return link
		}
	}
	return b.BuildAPMServiceLink(fromMs, toMs, service, env, "operations")
}

// BuildServiceChartLink returns an /open/v1 service.chart link, falling back to legacy if invalid.
func (b *Builder) BuildServiceChartLink(fromMs, toMs int64, service, env, chart, signal string) string {
	if strings.TrimSpace(service) != "" && strings.TrimSpace(chart) != "" {
		if link, err := b.BuildOpenV1Link(OpenV1Request{
			Target: "service.chart",
			Params: nonEmptyMap(map[string]string{
				"service": service,
				"env":     APMCatalogEnvExact(env),
				"chart":   chart,
				"signal":  signal,
			}),
			FromMs: fromMs,
			ToMs:   toMs,
		}); err == nil {
			return link
		}
	}
	return b.BuildAPMServiceLink(fromMs, toMs, service, env, "")
}

// BuildOperationDetailLink returns an /open/v1 operation.detail link,
// falling back to a legacy /service-catalog/{service}/{operation} URL if validation fails.
func (b *Builder) BuildOperationDetailLink(fromMs, toMs int64, op OperationIdentity) string {
	service := strings.TrimSpace(op.Service)
	operation := strings.TrimSpace(op.Operation)
	env := APMCatalogEnvExact(op.Env)
	if service == "" || operation == "" {
		return b.BuildServiceOperationsLink(fromMs, toMs, service, env)
	}
	if link, err := b.BuildOpenV1Link(OpenV1Request{
		Target: "operation.detail",
		Params: nonEmptyMap(map[string]string{
			"service":         service,
			"env":             env,
			"operation":       operation,
			"operation_type":  op.OperationType,
			"operation_name":  op.OperationName,
			"operation_value": op.OperationValue,
			"net_peer_name":   op.NetPeerName,
		}),
		FromMs: fromMs,
		ToMs:   toMs,
	}); err == nil {
		return link
	}
	params := url.Values{}
	if fromMs > 0 && toMs > fromMs {
		params.Set("from", strconv.FormatInt(fromMs/1000, 10))
		params.Set("to", strconv.FormatInt(toMs/1000, 10))
	}
	if b.clusterID != "" {
		params.Set("cluster", b.clusterID)
	}
	if env != "" {
		if filterValue, err := json.Marshal([]string{fmt.Sprintf(`deployment_environment="%s"`, env)}); err == nil {
			params.Set("filter", string(filterValue))
		}
	}
	for k, v := range map[string]string{
		"operation_type":  op.OperationType,
		"operation_name":  op.OperationName,
		"operation_value": op.OperationValue,
		"op_npn":          op.NetPeerName,
	} {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			params.Set(k, trimmed)
		}
	}
	params.Set("activeOperationPanelTab", "summary")
	route := RouteServiceCatalog + "/" + url.PathEscape(service) + "/" + url.PathEscape(operation)
	return b.orgURL(route) + "?" + params.Encode()
}

// ToMetaWithLinks returns MCP Meta containing reference_url and up to MaxAttachedLinks
// entries, keeping the first entry for each URL and skipping blank ones.
func ToMetaWithLinks(primaryURL string, links []LinkEntry) mcp.Meta {
	meta := ToMeta(primaryURL)
	attached := make([]map[string]string, 0, min(len(links), MaxAttachedLinks))
	seen := make(map[string]struct{}, len(links))
	for _, entry := range links {
		if len(attached) == MaxAttachedLinks {
			break
		}
		if strings.TrimSpace(entry.URL) == "" {
			continue
		}
		if _, dup := seen[entry.URL]; dup {
			continue
		}
		seen[entry.URL] = struct{}{}
		item := map[string]string{
			"label": entry.Label,
			"url":   entry.URL,
		}
		if strings.TrimSpace(entry.Target) != "" {
			item["target"] = entry.Target
		}
		attached = append(attached, item)
	}
	if len(attached) > 0 {
		meta["links"] = attached
	}
	return meta
}

func nonEmptyMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out[k] = trimmed
		}
	}
	return out
}
