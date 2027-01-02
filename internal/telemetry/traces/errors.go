package traces

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const tracePipelineSchemaHint = `Pipeline stage schema: every stage needs "type" (filter | where | parse | transform | aggregate | window_aggregate). filter conditions use $and/$or/$not with field operators like $eq, $neq, $contains; $regex patterns are RE2 (no lookaround or backreferences). transform "as" is an array: ` + transformShapeExample + `. Field names are exact: ServiceName, TraceId, SpanName; use attributes['name'] / resources['name'] for others. To discover attribute keys present for your scope, call get_trace_attributes_for_pipeline with your filter stages.`

var traceRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

var traceAPIStatusPattern = regexp.MustCompile(`^[a-z_]{1,32}$`)

type traceUpstreamError struct {
	statusCode int
	requestID  string
	message    string
	cause      error
	system     bool
}

type traceHTTPErrorOptions struct {
	advice         utils.UpstreamAdvice
	recoveryRegion *string
}

var tracePipelineAdvice = utils.UpstreamAdvice{
	SchemaHint:    tracePipelineSchemaHint,
	DiscoveryTool: "get_trace_attributes_for_pipeline",
}

func (e *traceUpstreamError) SystemError() bool {
	return e.system || utils.IsSystemStatus(e.statusCode)
}

func (e *traceUpstreamError) Error() string {
	message := e.message
	if message == "" {
		if e.statusCode > 0 {
			message = traceUpstreamStatusMessage(e.statusCode)
		} else {
			return "trace service error"
		}
	}
	if e.statusCode > 0 {
		message = fmt.Sprintf("Trace data request failed with HTTP %d. %s", e.statusCode, message)
	}
	if e.requestID != "" {
		message += fmt.Sprintf(" Request ID: %s.", e.requestID)
	}
	return message
}

func (e *traceUpstreamError) Unwrap() error {
	return e.cause
}

func isTraceClientRequestError(err error) bool {
	var upstream *traceUpstreamError
	return errors.As(err, &upstream) &&
		(upstream.statusCode == http.StatusBadRequest || upstream.statusCode == http.StatusUnprocessableEntity)
}

func traceUpstreamStatusMessage(statusCode int) string {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return utils.UpstreamAuthAdvice(statusCode)
	case http.StatusNotFound:
		return "The trace capability may be unavailable or disabled."
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "Request timed out. Try narrowing the time range, such as a smaller time window, or adding a service filter. Do not retry the same request unchanged."
	case http.StatusTooManyRequests:
		return "Rate limited; wait for a short delay before retrying, then use a narrower time range or more selective filters. Do not retry immediately unchanged."
	case http.StatusNotImplemented:
		return "The trace service does not support this operation; retrying will not help."
	default:
		if statusCode >= http.StatusInternalServerError {
			return "The trace service is temporarily unavailable; retry later."
		}
		return "Review the tool arguments and retry."
	}
}

func newTraceHTTPError(response *http.Response) error {
	return newTraceHTTPErrorWithOptions(response, traceHTTPErrorOptions{})
}

func newTraceHTTPErrorForRegion(response *http.Response, region string) error {
	return newTraceHTTPErrorWithOptions(response, traceHTTPErrorOptions{recoveryRegion: &region})
}

func newTracePipelineHTTPError(response *http.Response) error {
	return newTraceHTTPErrorWithOptions(response, traceHTTPErrorOptions{advice: tracePipelineAdvice})
}

func newTracePipelineHTTPErrorForRegion(response *http.Response, region string) error {
	return newTraceHTTPErrorWithOptions(response, traceHTTPErrorOptions{advice: tracePipelineAdvice, recoveryRegion: &region})
}

func newTraceHTTPErrorWithOptions(response *http.Response, options traceHTTPErrorOptions) error {
	status := response.StatusCode
	err := &traceUpstreamError{
		statusCode: status,
		requestID:  traceRequestID(response.Header),
	}
	if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
		body := utils.ReadLimitedResponseBody(response.Body, 4<<10)
		next := utils.UnknownFieldNextAction(body, options.advice.DiscoveryTool)
		if next == "" {
			next = "Review the tool arguments and retry."
		}
		err.message = fmt.Sprintf("%s Upstream response: %s", next, body)
		if options.advice.SchemaHint != "" {
			err.message += "\n\n" + options.advice.SchemaHint
		}
		return err
	}
	if status >= http.StatusInternalServerError {
		if code := utils.ReadUpstreamConfigurationCode(response.Body); code != "" {
			err.message = fmt.Sprintf("The backend reported %s. This is a configuration error; retrying will not help.", code)
			if options.recoveryRegion != nil {
				err.message = utils.UpstreamConfigurationErrorMessage(code, *options.recoveryRegion)
			}
			return err
		}
	} else {
		utils.DrainResponseBody(response.Body)
	}
	return err
}

func newTraceNotFoundTraceError() error {
	return &traceUpstreamError{
		statusCode: http.StatusNotFound,
		message:    "No trace found for the given trace_id in this time window; widen the time range or verify the trace ID.",
	}
}

func newTraceAPIStatusError(status string) error {
	status = strings.ToLower(strings.TrimSpace(status))
	if !traceAPIStatusPattern.MatchString(status) {
		return newTraceInvalidResponseError(nil)
	}
	return &traceUpstreamError{
		message: fmt.Sprintf("The trace API returned status %q; review the tool arguments and retry.", status),
	}
}

func isTraceUpstreamError(err error) bool {
	var upstreamErr *traceUpstreamError
	return errors.As(err, &upstreamErr)
}

func newTraceTransportError(cause error) error {
	return &traceUpstreamError{
		cause:   cause,
		message: "The trace service could not be reached. If the request timed out, try narrowing the time range or adding a service filter; otherwise retry later.",
		system:  true,
	}
}

func newTraceInvalidResponseError(cause error) error {
	return &traceUpstreamError{
		cause:   cause,
		message: "The trace service returned an invalid response; retry later.",
		system:  true,
	}
}

func traceRequestID(header http.Header) string {
	for _, name := range []string{"X-Request-ID", "X-Correlation-ID"} {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			if traceRequestIDPattern.MatchString(value) {
				return value
			}
		}
	}
	return ""
}

func traceToolErrorResult(err error) *mcp.CallToolResult {
	return utils.ErrorResult(err)
}

func traceLogCause(err error) error {
	var upstreamErr *traceUpstreamError
	if errors.As(err, &upstreamErr) && upstreamErr.cause != nil {
		return upstreamErr.cause
	}
	return err
}
