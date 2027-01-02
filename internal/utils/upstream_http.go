package utils

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

const (
	UpstreamBodyLimit                    = 512
	upstreamDrainLimit                   = 64 << 10
	DefaultMaxResponseBytes        int64 = 32 << 20
	MetricsTooManySamplesErrorCode       = "METRICS_QUERY_TOO_MANY_SAMPLES"
	AlertingNotEnabledMessage            = "Alerting is not enabled for this org, so there is no alert data. Enable alerting in the Last9 app to use alert tools."

	timeoutNarrowingAdvice = "Try narrowing the time range, such as a smaller time window, or adding a service filter. Do not retry the same request unchanged."
)

var (
	upstreamBodyURLPattern           = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>,}\]]+`)
	upstreamBodyBearerPattern        = regexp.MustCompile(`(?i)\bbearer\s+[^\s"',}]+`)
	upstreamBodySecretPattern        = regexp.MustCompile(`(?i)\b(` + CredentialKeyAlternation + `)\b"?\s*[:=]\s*"?[^"',}\s]+`)
	upstreamBodyJWTPattern           = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)
	upstreamBodyPrefixedTokenPattern = regexp.MustCompile(`\b(?:sk-(?:proj-|live-|test-)?[A-Za-z0-9_-]{12,}|gh[pousr]_[A-Za-z0-9]{12,}|github_pat_[A-Za-z0-9_]{12,}|xox[baprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16})\b`)
	upstreamConfigCodePattern        = regexp.MustCompile(`^ERR_[A-Z0-9_]{1,48}$`)
)

// CredentialKeyAlternation is shared with the log sample-body sanitizer and the
// Code Mode evidence redactor, which compile their own patterns but must
// redact the same key names.
const CredentialKeyAlternation = `token|api[_.-]?key|secret|password|authorization`

// SanitizeUpstreamBody redacts URLs/credentials, strips controls, and bounds size
// so 400 bodies can be relayed to the model without leaking internals.
func SanitizeUpstreamBody(raw string) string {
	cleaned := RedactUpstreamText(raw)
	if len(cleaned) > UpstreamBodyLimit {
		cleaned = strings.ToValidUTF8(cleaned[:UpstreamBodyLimit], "") + "… (truncated)"
	}
	return cleaned
}

// RedactUpstreamText is SanitizeUpstreamBody without the size bound, for callers
// that apply their own documented limit.
func RedactUpstreamText(raw string) string {
	cleaned := upstreamBodyURLPattern.ReplaceAllString(raw, "[redacted-url]")
	cleaned = upstreamBodyBearerPattern.ReplaceAllString(cleaned, "[redacted-credential]")
	cleaned = upstreamBodySecretPattern.ReplaceAllString(cleaned, "[redacted-credential]")
	cleaned = upstreamBodyJWTPattern.ReplaceAllString(cleaned, "[redacted-credential]")
	cleaned = upstreamBodyPrefixedTokenPattern.ReplaceAllString(cleaned, "[redacted-credential]")
	cleaned = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, cleaned)
	return strings.Join(strings.Fields(cleaned), " ")
}

// UpstreamHTTPError is the typed form of a non-OK upstream response; use errors.As to
// branch on StatusCode. Body is the sanitized 4xx body (relayed in Error() only for 400/422)
// and empty for 5xx.
type UpstreamHTTPError struct {
	StatusCode int
	Body       string
	ErrorCode  string
	message    string
}

type expectedEmptyStateError struct {
	message string
	cause   error
}

func (e *expectedEmptyStateError) Error() string { return e.cause.Error() }
func (e *expectedEmptyStateError) Unwrap() error { return e.cause }

func ExpectedEmptyStateMessage(err error) (string, bool) {
	var state *expectedEmptyStateError
	if !errors.As(err, &state) {
		return "", false
	}
	return state.message, true
}

func (e *UpstreamHTTPError) Error() string { return e.message }

// NewUpstreamHTTPError maps a non-OK HTTP response to a tool-facing error.
// 400/422 bodies are sanitized and included. 5xx bodies are drained and omitted.
// Optional hint is appended after 400/422 bodies (e.g. pipeline schema reminder).
func NewUpstreamHTTPError(resp *http.Response, op string, hint ...string) error {
	if resp == nil {
		return fmt.Errorf("%s failed: empty upstream response", op)
	}
	status := resp.StatusCode
	expectedEmptyState := false
	if status == http.StatusBadRequest || status == http.StatusUnprocessableEntity {
		raw := readLimitedRawResponseBody(resp.Body, 4<<10)
		if status == http.StatusUnprocessableEntity {
			expectedEmptyState = upstreamErrorCode(raw) == "alerting_not_enabled"
		}
		body := SanitizeUpstreamBody(string(raw))
		if status == http.StatusUnprocessableEntity && strings.Contains(strings.ToLower(body), "too many samples") {
			return &UpstreamHTTPError{StatusCode: status, Body: body, message: fmt.Sprintf(
				"%s failed with HTTP %d (%s). The generated metrics query would scan too many samples. Agent action required: do not ask the user to edit PromQL. Retry with narrower filters already known from the request (for example, service, environment, operation, or label). If the full time range is still required, split it into smaller subranges only when the results can be combined correctly; preserve the requested coverage and disclose any limitations. Never average percentile values across subranges. Ask the user to narrow the scope only when the requested result cannot be computed correctly. Do not retry the same query unchanged.",
				op,
				status,
				MetricsTooManySamplesErrorCode,
			)}
		}
		msg := fmt.Sprintf("%s failed with HTTP %d. Review the tool arguments and retry. Upstream response: %s", op, status, body)
		if len(hint) > 0 && strings.TrimSpace(hint[0]) != "" {
			msg += "\n\n" + hint[0]
		}
		upstreamErr := &UpstreamHTTPError{StatusCode: status, Body: body, message: msg}
		if expectedEmptyState {
			return &expectedEmptyStateError{message: AlertingNotEnabledMessage, cause: upstreamErr}
		}
		return upstreamErr
	}
	var body, errorCode string
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		body = ReadLimitedResponseBody(resp.Body, 4<<10)
	} else if status >= http.StatusInternalServerError {
		errorCode = ReadUpstreamConfigurationCode(resp.Body)
	} else {
		DrainResponseBody(resp.Body)
	}
	message := fmt.Sprintf("%s failed with HTTP %d. %s", op, status, upstreamStatusAdvice(status))
	if errorCode != "" {
		message = fmt.Sprintf("%s failed with HTTP %d. The backend reported %s. This is a configuration error; retrying will not help.", op, status, errorCode)
	}
	return &UpstreamHTTPError{StatusCode: status, Body: body, ErrorCode: errorCode, message: message}
}

func ReadUpstreamConfigurationCode(body io.Reader) string {
	raw := ReadLimitedResponseBody(body, 4<<10)
	var envelope struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(raw), &envelope) != nil || !upstreamConfigCodePattern.MatchString(envelope.Error) {
		return ""
	}
	return envelope.Error
}

func UpstreamConfigurationErrorMessage(code, region string) string {
	location := ""
	if region = strings.TrimSpace(region); region != "" {
		location = " for region " + region
	}
	return fmt.Sprintf("The backend reported %s%s. This is a configuration error; retrying will not help. If this data is in another region, pass `region`.", code, location)
}

func UpstreamConfigurationError(err error, region string) (error, bool) {
	var upstream *UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.ErrorCode == "" {
		return nil, false
	}
	return &UpstreamHTTPError{
		StatusCode: upstream.StatusCode,
		ErrorCode:  upstream.ErrorCode,
		message:    UpstreamConfigurationErrorMessage(upstream.ErrorCode, region),
	}, true
}

func upstreamErrorCode(body []byte) string {
	var envelope struct {
		ErrorDetails *struct {
			Code string `json:"code"`
		} `json:"error_details"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return ""
	}
	if envelope.ErrorDetails != nil {
		return envelope.ErrorDetails.Code
	}
	return ""
}

func upstreamStatusAdvice(statusCode int) string {
	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "Check the connection credentials and data access."
	case http.StatusNotFound:
		return "The capability may be unavailable or disabled."
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "Request timed out. " + timeoutNarrowingAdvice
	case http.StatusTooManyRequests:
		return "Rate limited; wait for a short delay before retrying, then use a narrower time range or more selective filters. Do not retry immediately unchanged."
	default:
		if statusCode >= http.StatusInternalServerError {
			return "The upstream service is temporarily unavailable; retry later."
		}
		return "Review the tool arguments and retry."
	}
}

func DrainResponseBody(body io.Reader) {
	if body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, body, upstreamDrainLimit)
}

func readLimitedRawResponseBody(body io.Reader, limit int64) []byte {
	if body == nil {
		return nil
	}
	var buf bytes.Buffer
	_, _ = io.CopyN(&buf, body, limit)
	_, _ = io.CopyN(io.Discard, body, upstreamDrainLimit)
	return buf.Bytes()
}

func ReadLimitedResponseBody(body io.Reader, limit int64) string {
	if body == nil {
		return ""
	}
	return SanitizeUpstreamBody(string(readLimitedRawResponseBody(body, limit)))
}

// ReadResponseBody reads up to maxBytes from r, returning an error instead of
// truncating JSON if the response exceeds the limit.
func ReadResponseBody(r io.Reader, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResponseBytes
	}
	body, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d bytes", maxBytes)
	}
	return body, nil
}
