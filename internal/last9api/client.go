// Package last9api is the single door for HTTP calls to the Last9 API.
package last9api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

type Client struct {
	http *http.Client
	cfg  models.Config
}

func NewClient(httpClient *http.Client, cfg models.Config) *Client {
	return &Client{http: httpClient, cfg: cfg}
}

func (c *Client) ClusterID() string { return c.cfg.ClusterID }

func (c *Client) Region() string { return c.cfg.Region }

type Request struct {
	Method string
	Path   string
	Body   any
}

const maxErrorBodyBytes = 64 << 10

type options struct {
	query            url.Values
	deadlineHeader   time.Duration
	transportPrefix  string
	regionHeader     bool
	regionQuery      bool
	requiredBody     bool
	maxResponseBytes int64
	successStatus    int
	errorHandler     func(status int, body []byte) error
}

type Option func(*options)

func WithSuccessStatus(status int) Option { return func(o *options) { o.successStatus = status } }

// WithErrorHandler inspects a non-success response body (up to 64 KiB) before
// Do truncates it for UpstreamHTTPError. Returning nil falls back to standard handling.
func WithErrorHandler(fn func(status int, body []byte) error) Option {
	return func(o *options) { o.errorHandler = fn }
}

func WithQuery(q url.Values) Option { return func(o *options) { o.query = q } }

func WithDeadlineHeader(maximum time.Duration) Option {
	return func(o *options) { o.deadlineHeader = maximum }
}

func WithTransportErrorPrefix(prefix string) Option {
	return func(o *options) { o.transportPrefix = prefix }
}

func WithRegionHeader() Option { return func(o *options) { o.regionHeader = true } }

func WithRegionQuery() Option { return func(o *options) { o.regionQuery = true } }

// WithRequiredBody is for reads whose answer is the body: an empty 2xx or data
// after the JSON value means the answer did not arrive intact.
func WithRequiredBody() Option { return func(o *options) { o.requiredBody = true } }

// Do buffers the whole body before decoding; this bounds that buffer. Oversized bodies are
// refused, not truncated, because a JSON prefix never decodes.
func WithMaxResponseBytes(n int64) Option { return func(o *options) { o.maxResponseBytes = n } }

type ResponseTooLargeError struct {
	Op       string
	MaxBytes int64
}

func (e *ResponseTooLargeError) Error() string {
	return fmt.Sprintf("%s: response exceeds %d bytes; narrow the request", e.Op, e.MaxBytes)
}

type ResponseReadError struct {
	Op  string
	Err error
}

func (e *ResponseReadError) Error() string { return fmt.Sprintf("%s: read response: %v", e.Op, e.Err) }

func (e *ResponseReadError) Unwrap() error { return e.Err }

func (c *Client) Do(ctx context.Context, op string, r Request, out any, opts ...Option) error {
	o := applyOptions(opts)
	resp, req, err := c.do(ctx, op, r, o)
	if err != nil {
		return utils.MarkUnknownWriteOutcome(req, nil, err)
	}
	defer resp.Body.Close()

	if !isSuccess(resp.StatusCode) || (o.successStatus != 0 && resp.StatusCode != o.successStatus) {
		if o.errorHandler != nil {
			rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
			if handled := o.errorHandler(resp.StatusCode, rawBody); handled != nil {
				return utils.MarkUnknownWriteOutcome(resp.Request, resp, handled)
			}
			resp.Body = io.NopCloser(bytes.NewReader(rawBody))
		}
		return utils.MarkUnknownWriteOutcome(resp.Request, resp, utils.NewUpstreamHTTPError(resp, op))
	}
	return utils.MarkUnknownWriteOutcome(resp.Request, resp, decodeResponse(resp, op, out, o.requiredBody, o.maxResponseBytes))
}

// DoResponse sends a request and leaves the response body open for endpoint-specific decoding.
func (c *Client) DoResponse(ctx context.Context, op string, r Request, opts ...Option) (*http.Response, error) {
	resp, _, err := c.do(ctx, op, r, applyOptions(opts))
	return resp, err
}

func (c *Client) do(ctx context.Context, op string, r Request, o options) (*http.Response, *http.Request, error) {

	token, err := c.resolveToken(ctx, o)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", op, err)
	}

	req, err := c.newRequest(ctx, r, o, token)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", op, err)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if o.transportPrefix != "" {
			return nil, req, fmt.Errorf("%s: %w", o.transportPrefix, err)
		}
		return nil, req, fmt.Errorf("%s: %w", op, err)
	}
	return resp, req, nil
}

func applyOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// Runs before any I/O so a misconfiguration reads as a clear error rather than an
// upstream 400. GetAccessToken returns a bare string, so a failed refresh surfaces as ""
// and must never be sent as "Bearer ".
func (c *Client) resolveToken(ctx context.Context, o options) (string, error) {
	if err := c.validateConfig(o); err != nil {
		return "", err
	}
	token := strings.TrimSpace(c.cfg.TokenManager.GetAccessToken(ctx))
	if token == "" {
		return "", errors.New("access token is empty")
	}
	return token, nil
}

func (c *Client) validateConfig(o options) error {
	if c.http == nil {
		return errors.New("http client is nil")
	}
	if strings.TrimSpace(c.cfg.APIBaseURL) == "" {
		return errors.New("API base URL is empty")
	}
	if c.cfg.TokenManager == nil {
		return errors.New("token manager is nil")
	}
	if (o.regionHeader || o.regionQuery) && strings.TrimSpace(c.cfg.Region) == "" {
		return errors.New("region is required for this endpoint but is empty")
	}
	return nil
}

func (c *Client) newRequest(
	ctx context.Context, r Request, o options, token string,
) (*http.Request, error) {
	body, err := encodeBody(r.Body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, c.buildURL(r.Path, o), body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	setHeaders(req, token, r.Body != nil)
	if o.deadlineHeader > 0 {
		if deadline, ok := ctx.Deadline(); ok {
			remaining := min(max(time.Until(deadline), 0), o.deadlineHeader).Milliseconds()
			req.Header.Set(constants.HeaderXLast9Deadline, strconv.FormatInt(remaining, 10))
		}
	}
	if o.regionHeader {
		req.Header.Set(headerRegion, c.cfg.Region)
	}
	return req, nil
}

func encodeBody(body any) (io.Reader, error) {
	if body == nil {
		return nil, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	return bytes.NewReader(raw), nil
}

func setHeaders(req *http.Request, token string, hasBody bool) {
	req.Header.Set(headerAccept, contentTypeJSON)
	req.Header.Set(headerUserAgent, userAgent)
	req.Header.Set(headerAPIToken, bearerPrefix+token)
	if hasBody {
		req.Header.Set(headerContentType, contentTypeJSON)
	}
}

// The path is never normalized: some collection routes require a trailing slash and the
// API does not redirect between the two forms.
func (c *Client) buildURL(path string, o options) string {
	full := c.cfg.APIBaseURL + path
	q := url.Values{}
	for k, vs := range o.query {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	if o.regionQuery {
		q.Set(regionKey, c.cfg.Region)
	}
	if len(q) == 0 {
		return full
	}
	return full + "?" + q.Encode()
}

func isSuccess(status int) bool {
	return status >= http.StatusOK && status < http.StatusMultipleChoices
}

func decodeResponse(resp *http.Response, op string, out any, required bool, maxBytes int64) error {
	if out == nil {
		// A body cut off mid-read means the answer never fully arrived, even after a 2xx.
		if _, err := io.CopyN(io.Discard, resp.Body, 4<<10); err != nil && err != io.EOF {
			return &ResponseReadError{Op: op, Err: err}
		}
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = utils.DefaultMaxResponseBytes
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return &ResponseReadError{Op: op, Err: err}
	}
	if int64(len(raw)) > maxBytes {
		return &ResponseTooLargeError{Op: op, MaxBytes: maxBytes}
	}
	if required {
		if len(bytes.TrimSpace(raw)) == 0 {
			return fmt.Errorf("%s: empty response body", op)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s: decode response: %w", op, err)
		}
		return nil
	}
	// A *[]byte target takes the body as sent, for tools that relay it unparsed.
	if b, ok := out.(*[]byte); ok {
		*b = raw
		return nil
	}
	if len(raw) == 0 {
		return nil
	}
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(out); err != nil {
		return fmt.Errorf("%s: decode response: %w", op, err)
	}
	return nil
}
