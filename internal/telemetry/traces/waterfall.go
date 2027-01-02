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
	TraceID         string `json:"trace_id" jsonschema:"(Required) 32-hex trace ID"`
	Environment     string `json:"environment,omitempty" jsonschema:"Optional exact deployment.environment value"`
	StartTimeISO    string `json:"start_time_iso,omitempty" jsonschema:"Start time in RFC3339"`
	EndTimeISO      string `json:"end_time_iso,omitempty" jsonschema:"End time in RFC3339"`
	LookbackMinutes int    `json:"lookback_minutes,omitempty" jsonschema:"Lookback ending now; default 4320 minutes"`
	SelectedSpanID  string `json:"selected_span_id,omitempty" jsonschema:"16-hex span ID for attributes, events and links"`
	MaxSpans        int    `json:"max_spans,omitempty" jsonschema:"Maximum spans; default 500, maximum 1000"`
	Region          string `json:"region,omitempty" jsonschema:"Region to query (optional). Defaults to configured region."`
}

// NewGetTraceWaterfallHandler relays the trace service's sanitized waterfall
// evidence verbatim; building and redaction happen server-side.
func NewGetTraceWaterfallHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetTraceWaterfallArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, args GetTraceWaterfallArgs) (*mcp.CallToolResult, any, error) {
		cfg, err := cfg.ResolveRegion(args.Region)
		if err != nil {
			return nil, nil, err
		}
		in, err := waterfallInput(args)
		if err != nil {
			return nil, nil, err
		}
		defaultWindow := args.StartTimeISO == "" && args.EndTimeISO == "" && args.LookbackMinutes == 0
		body, err := apitraces.GetWaterfall(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			return nil, nil, waterfallAPIError(err, in, defaultWindow)
		}
		if err := checkWaterfallEvidence(body); err != nil {
			return nil, nil, err
		}
		dl := deeplink.NewBuilderForConfig(cfg).BuildTracesLink(in.Start*1000, in.End*1000, nil, in.TraceID, in.SelectedSpanID)
		return newTraceWaterfallToolResult(body, deeplink.ToMeta(dl)), nil, nil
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
	return apitraces.GetWaterfallInput{TraceID: traceID, Start: start.Unix(), End: end.Unix(), MaxSpans: maxSpans, SelectedSpanID: spanID, Environment: args.Environment}, nil
}

// A *url.Error carries the request URL, so transport failures keep the trace
// tools' generic message.
func waterfallAPIError(err error, in apitraces.GetWaterfallInput, defaultWindow bool) error {
	var tooLarge *last9api.ResponseTooLargeError
	if errors.As(err, &tooLarge) {
		return &waterfallRefusedError{Reason: refusalTooLarge}
	}
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusGatewayTimeout || upstream.StatusCode == http.StatusRequestTimeout) {
		windowDesc := formatWaterfallWindow(in, defaultWindow)
		return &traceUpstreamError{
			statusCode: upstream.StatusCode,
			cause:      err,
			system:     true,
			message: fmt.Sprintf(
				"The trace waterfall query timed out over %s. Pass a narrow start_time_iso and end_time_iso around the trace timestamp (or a smaller lookback_minutes and environment), or call get_service_traces with trace_id and a narrow window. Do not retry unchanged.",
				windowDesc,
			),
		}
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

func formatWaterfallWindow(in apitraces.GetWaterfallInput, defaultWindow bool) string {
	if defaultWindow {
		return "the default 72h lookback"
	}
	span := in.End - in.Start
	switch {
	case span >= 86400 && span%86400 == 0:
		return fmt.Sprintf("%dd", span/86400)
	case span >= 3600 && span%3600 == 0:
		return fmt.Sprintf("%dh", span/3600)
	case span >= 60 && span%60 == 0:
		return fmt.Sprintf("%dm", span/60)
	case span > 0:
		return fmt.Sprintf("%ds", span)
	default:
		return "the requested window"
	}
}

// checkWaterfallEvidence fails closed unless the body is waterfall evidence that
// names the sanitizer it went through and satisfies the waterfall response
// schema, reading keys exactly as readEvidenceEnvelope does.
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
	// The shared schema leaves data, span counts and sanitizer metadata open;
	// typed clients rely on all of them.
	if err := validateSchema(waterfallResponseSchema, body); err != nil {
		return newTraceInvalidResponseError(err)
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

// The text keeps the service bytes, the ones clients hash; MCP re-encodes
// StructuredContent compactly, so it carries the same value, not the same bytes.
func newTraceWaterfallToolResult(body []byte, meta mcp.Meta) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Meta:              meta,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(body)}},
		StructuredContent: json.RawMessage(body),
	}
}
