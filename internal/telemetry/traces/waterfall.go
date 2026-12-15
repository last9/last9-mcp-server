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
// names the sanitizer it went through and carries a waterfall in data, reading
// keys exactly as readEvidenceEnvelope does.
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
	// The shared schema leaves data optional; the tool promises the waterfall there.
	if top["data"] == nil {
		return newTraceInvalidResponseError(fmt.Errorf("response missing required data"))
	}
	if err := validateSchema(waterfallDataSchema, top["data"]); err != nil {
		return newTraceInvalidResponseError(fmt.Errorf("data: %w", err))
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

func newTraceWaterfallToolResult(body []byte, meta mcp.Meta) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Meta:              meta,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(body)}},
		StructuredContent: json.RawMessage(body),
	}
}
