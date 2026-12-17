package traces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apitraces "last9-mcp/internal/last9api/traces"
	"last9-mcp/internal/models"
	"last9-mcp/internal/otelids"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	traceWaterfallAnalysisVersion = "trace-waterfall/v1"
	traceEvidenceSanitizerVersion = "trace-evidence-sanitizer/v1"
	traceWaterfallMaxSpansDefault = 500
	traceWaterfallMaxSpansCeiling = 1000
)

type GetTraceWaterfallArgs struct {
	TraceID         string `json:"trace_id" jsonschema:"(Required) Exact 32-character hexadecimal OpenTelemetry trace ID."`
	Environment     string `json:"environment,omitempty" jsonschema:"Optional exact deployment.environment value"`
	StartTimeISO    string `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339"`
	EndTimeISO      string `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339"`
	LookbackMinutes int    `json:"lookback_minutes,omitempty" jsonschema:"Lookback ending now; default 4320 minutes"`
	SelectedSpanID  string `json:"selected_span_id,omitempty" jsonschema:"Optional 16-character hexadecimal OpenTelemetry span ID whose attributes, events, and links should be returned."`
	MaxSpans        int    `json:"max_spans,omitempty" jsonschema:"Maximum spans; default 500, maximum 1000"`
}

type TraceWaterfallResult struct {
	ContractVersion string                  `json:"contract_version"`
	AnalysisVersion string                  `json:"analysis_version"`
	Request         WaterfallRequest        `json:"request"`
	Evidence        WaterfallEvidence       `json:"evidence"`
	Interpretation  WaterfallInterpretation `json:"interpretation"`
	Data            WaterfallData           `json:"data"`
	FollowUps       []string                `json:"follow_ups,omitempty"`
	Sanitizer       *WaterfallSanitizer     `json:"sanitizer,omitempty"`
}

type WaterfallWindow struct {
	Start    string `json:"start"`
	End      string `json:"end"`
	Boundary string `json:"boundary"`
}

type WaterfallScope struct {
	ServiceName string  `json:"service_name,omitempty"`
	Environment string  `json:"environment,omitempty"`
	Operation   *string `json:"operation,omitempty"`
	TraceID     string  `json:"trace_id,omitempty"`
}

type WaterfallRequest struct {
	Scope           WaterfallScope  `json:"scope"`
	RequestedWindow WaterfallWindow `json:"requested_window"`
	EffectiveWindow WaterfallWindow `json:"effective_window"`
	TraceID         string          `json:"trace_id,omitempty"`
	MaxSpans        int             `json:"max_spans,omitempty"`
	SelectedSpanID  string          `json:"selected_span_id,omitempty"`
}

type WaterfallProvenance struct {
	Source     string  `json:"source"`
	ObservedAt string  `json:"observed_at"`
	QueryID    *string `json:"query_id,omitempty"`
}

type WaterfallSanitizationLimits struct {
	MaxStringBytes     int `json:"max_string_bytes,omitempty"`
	MaxCollectionItems int `json:"max_collection_items,omitempty"`
	MaxDepth           int `json:"max_depth,omitempty"`
	MaxSerializedBytes int `json:"max_serialized_bytes,omitempty"`
}

type WaterfallSanitization struct {
	Version     string                       `json:"version"`
	Redacted    bool                         `json:"redacted"`
	Truncated   bool                         `json:"truncated"`
	Redactions  []map[string]any             `json:"redactions"`
	Truncations []map[string]any             `json:"truncations"`
	Limits      *WaterfallSanitizationLimits `json:"limits,omitempty"`
}

type WaterfallEvidence struct {
	Partial       bool                   `json:"partial"`
	Truncated     bool                   `json:"truncated"`
	Warnings      []string               `json:"warnings"`
	PartialErrors []map[string]any       `json:"partial_errors,omitempty"`
	ReturnedSpans int                    `json:"returned_spans,omitempty"`
	AppliedLimit  int                    `json:"applied_limit,omitempty"`
	Provenance    WaterfallProvenance    `json:"provenance"`
	Sanitization  *WaterfallSanitization `json:"sanitization,omitempty"`
}

type WaterfallInterpretation struct {
	EvidenceQuality string   `json:"evidence_quality"`
	ClaimType       string   `json:"claim_type"`
	Summary         string   `json:"summary"`
	Limitations     []string `json:"limitations"`
}

type WaterfallSummary struct {
	Start        string   `json:"start"`
	End          string   `json:"end"`
	DurationMs   int64    `json:"duration_ms"`
	SpanCount    int      `json:"span_count"`
	ServiceCount int      `json:"service_count"`
	ErrorCount   int      `json:"error_count"`
	MaxDepth     int      `json:"max_depth"`
	RootSpanIDs  []string `json:"root_span_ids"`
}

type WaterfallSpan struct {
	SpanID        string `json:"span_id"`
	ParentSpanID  string `json:"parent_span_id,omitempty"`
	Service       string `json:"service"`
	Operation     string `json:"operation"`
	Kind          string `json:"kind"`
	Status        string `json:"status"`
	StartOffsetMs int64  `json:"start_offset_ms"`
	DurationMs    int64  `json:"duration_ms"`
	SelfTimeMs    int64  `json:"self_time_ms"`
	Depth         int    `json:"depth"`
}

type WaterfallSelectedSpan struct {
	SpanID             string           `json:"span_id"`
	ParentSpanID       string           `json:"parent_span_id,omitempty"`
	Service            string           `json:"service"`
	Operation          string           `json:"operation"`
	Kind               string           `json:"kind"`
	Status             string           `json:"status"`
	StartOffsetMs      int64            `json:"start_offset_ms"`
	DurationMs         int64            `json:"duration_ms"`
	SelfTimeMs         int64            `json:"self_time_ms"`
	Depth              int              `json:"depth"`
	Attributes         map[string]any   `json:"attributes,omitempty"`
	ResourceAttributes map[string]any   `json:"resource_attributes,omitempty"`
	Events             []map[string]any `json:"events,omitempty"`
	Links              []map[string]any `json:"links,omitempty"`
}

type WaterfallData struct {
	Summary                    WaterfallSummary       `json:"summary"`
	Spans                      []WaterfallSpan        `json:"spans"`
	SlowestSpans               []WaterfallSpan        `json:"slowest_spans,omitempty"`
	LargestSelfTimeContributors []WaterfallSpan       `json:"largest_self_time_contributors,omitempty"`
	SelectedSpan               *WaterfallSelectedSpan `json:"selected_span,omitempty"`
}

type WaterfallSanitizerLimits struct {
	MaxSpans      int  `json:"max_spans,omitempty"`
	MaxBytes      int  `json:"max_bytes,omitempty"`
	MaxDepth      int  `json:"max_depth,omitempty"`
	IncludeEvents bool `json:"include_events,omitempty"`
	IncludeLinks  bool `json:"include_links,omitempty"`
}

type WaterfallSanitizer struct {
	Version           string                    `json:"version"`
	CategoriesApplied []string                  `json:"categories_applied,omitempty"`
	Truncated         bool                      `json:"truncated"`
	Partial           bool                      `json:"partial"`
	Limits            *WaterfallSanitizerLimits `json:"limits,omitempty"`
}

// NewGetTraceWaterfallHandler relays the trace service's sanitized waterfall
// evidence verbatim; building and redaction happen server-side.
func NewGetTraceWaterfallHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTraceWaterfallArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetTraceWaterfallArgs) (*mcp.CallToolResult, any, error) {
		in, err := waterfallInput(args)
		if err != nil {
			return nil, nil, err
		}
		body, err := apitraces.GetWaterfall(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			return nil, nil, waterfallAPIError(err)
		}
		if err := checkWaterfallEvidence(body); err != nil {
			return nil, nil, err
		}
		dl := deeplink.NewBuilder(cfg.OrgSlug, cfg.ClusterID).BuildTracesLink(in.Start*1000, in.End*1000, nil, in.TraceID, "")
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(dl), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func waterfallInput(args GetTraceWaterfallArgs) (apitraces.GetWaterfallInput, error) {
	traceID, err := otelids.NormalizeTraceID(args.TraceID)
	if err != nil {
		return apitraces.GetWaterfallInput{}, rejectOTelID("get_trace_waterfall", err)
	}
	spanID := ""
	if args.SelectedSpanID != "" {
		if spanID, err = otelids.NormalizeSpanID(args.SelectedSpanID); err != nil {
			return apitraces.GetWaterfallInput{}, rejectOTelID("get_trace_waterfall", err)
		}
	}
	maxSpans := args.MaxSpans
	if maxSpans == 0 {
		maxSpans = traceWaterfallMaxSpansDefault
	}
	if maxSpans < 1 || maxSpans > traceWaterfallMaxSpansCeiling {
		return apitraces.GetWaterfallInput{}, fmt.Errorf("max_spans must be between 1 and %d", traceWaterfallMaxSpansCeiling)
	}
	lookback := args.LookbackMinutes
	if lookback == 0 {
		lookback = TraceIDLookbackMinutesDefault
	}
	params := map[string]interface{}{}
	if args.StartTimeISO != "" {
		params["start_time_iso"] = args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		params["end_time_iso"] = args.EndTimeISO
	}
	start, end, err := utils.GetTimeRange(params, lookback)
	if err != nil {
		return apitraces.GetWaterfallInput{}, err
	}
	return apitraces.GetWaterfallInput{
		TraceID:        traceID,
		Start:          start.Unix(),
		End:            end.Unix(),
		MaxSpans:       maxSpans,
		SelectedSpanID: spanID,
		Environment:    args.Environment,
	}, nil
}

// A *url.Error carries the request URL, so transport failures keep the trace
// tools' generic message.
func waterfallAPIError(err error) error {
	var tooLarge *last9api.ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return &waterfallRefusedError{Reason: refusalTooLarge}
	}
	var transport *url.Error
	if errors.As(err, &transport) {
		return newTraceTransportError(err)
	}
	var readErr *last9api.ResponseReadError
	if errors.As(err, &readErr) {
		return newTraceInvalidResponseError(err)
	}
	return err
}

// checkWaterfallEvidence fails closed unless the body is waterfall evidence that
// names the sanitizer it went through, reading keys exactly as readEvidenceEnvelope does.
func checkWaterfallEvidence(body []byte) error {
	top, err := readEvidenceEnvelope(body, traceWaterfallAnalysisVersion)
	if err != nil {
		return err
	}
	var sanitizer map[string]json.RawMessage
	if err := json.Unmarshal(top["sanitizer"], &sanitizer); err != nil || sanitizer == nil {
		return &waterfallRefusedError{Reason: refusalSanitizerMissing}
	}
	var version string
	if err := json.Unmarshal(sanitizer["version"], &version); err != nil || version != traceEvidenceSanitizerVersion {
		return &waterfallRefusedError{Reason: refusalSanitizerVersion}
	}
	return nil
}

type waterfallRefusal string

const (
	refusalSanitizerMissing waterfallRefusal = "sanitizer_missing"
	refusalSanitizerVersion waterfallRefusal = "sanitizer_version_unsupported"
	refusalTooLarge         waterfallRefusal = "evidence_too_large"
)

type waterfallRefusedError struct{ Reason waterfallRefusal }

// SystemError marks sanitizer refusals as trace-service faults; the caller can
// shrink an oversized waterfall.
func (e *waterfallRefusedError) SystemError() bool { return e.Reason != refusalTooLarge }

func (e *waterfallRefusedError) Error() string {
	switch e.Reason {
	case refusalTooLarge:
		return fmt.Sprintf("The trace waterfall exceeds the %d-byte output cap. Lower max_spans, or omit selected_span_id.", apitraces.MaxWaterfallBytes)
	case refusalSanitizerVersion:
		return fmt.Sprintf("The trace service's waterfall was not redacted by %s, so it was withheld. Retrying will not help.", traceEvidenceSanitizerVersion)
	default:
		return "The trace service's waterfall carries no sanitizer block, so it may be unredacted and was withheld. Retrying will not help."
	}
}
