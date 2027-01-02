// Package dynprobes exposes MCP tools for bounded on-demand dynamic probes
// backed by an eBPF sensor's /debug/probes HTTP API.
package dynprobes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	defaultTimeout = 10 * time.Second
	maxRespBytes   = 1 << 20
)

var (
	errNotConfigured    = errors.New("dynamic probes endpoint not configured: set LAST9_DYNAMIC_PROBES_URL")
	errUnusableResponse = errors.New("dynamic probes returned an empty, malformed or unexpected response")
)

type apiClient struct {
	baseURL string
	token   string
	http    *http.Client
}

func newAPIClient(client *http.Client, cfg models.Config) (*apiClient, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.DynamicProbesURL), "/")
	if base == "" {
		return nil, errNotConfigured
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		// The value is not quoted back: it may carry credentials in its userinfo.
		return nil, errors.New("invalid LAST9_DYNAMIC_PROBES_URL: must be an http(s) URL with a host")
	}
	// Go keeps a URL's username in transport errors, and a query or fragment would swallow
	// the API path appended to the base URL.
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("invalid LAST9_DYNAMIC_PROBES_URL: must not contain userinfo, a query or a fragment; set credentials in LAST9_DYNAMIC_PROBES_TOKEN")
	}
	hc := http.Client{Timeout: defaultTimeout}
	if client != nil {
		hc = *client
	}
	// Never follow redirects: Go re-sends a redirected POST or DELETE as GET, whose success
	// would be reported as a completed write while nothing was created or deleted.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &apiClient{baseURL: base, token: strings.TrimSpace(cfg.DynamicProbesToken), http: &hc}, nil
}

func (c *apiClient) do(ctx context.Context, method, path string, body any) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("encode request: %w", err)
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, 0, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// Drop the *url.Error wrapper, which quotes the request URL: the base path may carry a secret.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, 0, utils.MarkUnknownWriteOutcome(req, nil, fmt.Errorf("dynamic probes request failed: %s %s: %w", method, path, err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		err := fmt.Errorf("dynamic probes endpoint answered HTTP %d (redirect): set LAST9_DYNAMIC_PROBES_URL to the sensor's direct address", resp.StatusCode)
		if method == http.MethodGet {
			return nil, resp.StatusCode, err
		}
		// The endpoint received the write and may have applied it before redirecting.
		cause := fmt.Sprintf("the endpoint answered HTTP %d (redirect) after receiving the write", resp.StatusCode)
		return nil, resp.StatusCode, &utils.WriteOutcomeUnknownError{Cause: cause, Err: err}
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, utils.MarkUnknownWriteOutcome(req, resp, upstreamStatusError(resp))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRespBytes+1))
	if err != nil {
		return nil, resp.StatusCode, utils.MarkUnknownWriteOutcome(req, resp, fmt.Errorf("read response: %w", err))
	}
	if len(data) > maxRespBytes {
		return nil, resp.StatusCode, utils.MarkUnknownWriteOutcome(req, resp, fmt.Errorf("dynamic probes response exceeds %d bytes", maxRespBytes))
	}
	return data, resp.StatusCode, nil
}

// upstreamStatusError maps a failed response to a tool error. Timeouts and rate limits get
// their own advice: the shared one says to narrow the time range or filters, which probe
// calls do not take.
func upstreamStatusError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusGatewayTimeout:
		utils.DrainResponseBody(resp.Body)
		return fmt.Errorf("dynamic probes failed with HTTP %d. The sensor is busy or slow; retry after a short delay", resp.StatusCode)
	}
	return utils.NewUpstreamHTTPError(resp, "dynamic probes")
}

// getJSON reads path and returns its trimmed body, or errUnusableResponse when the success
// body fails isShape: an empty, malformed or wrongly shaped success is not usable probe data.
func (c *apiClient) getJSON(ctx context.Context, path string, isShape func([]byte) bool) ([]byte, int, error) {
	data, status, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, status, err
	}
	data = bytes.TrimSpace(data)
	if !isShape(data) {
		return nil, status, errUnusableResponse
	}
	return data, status, nil
}

// probeRef holds the fields every probe in a read response must carry.
type probeRef struct {
	ID string `json:"id"`
}

// valid requires a canonical ID: handlers trim the requested ID, so a padded one could
// never match it and would let a still-listed probe pass for deleted.
func (p probeRef) valid() bool { return p.ID != "" && p.ID == strings.TrimSpace(p.ID) }

// isProbeWithID accepts a probe object whose id is exactly id, the shape of GET
// /debug/probes/<id>: another probe's body would hand the caller the wrong captures.
func isProbeWithID(id string) func([]byte) bool {
	return func(data []byte) bool {
		var p probeRef
		return json.Unmarshal(data, &p) == nil && p.ID == id
	}
}

// parseProbeList decodes {"probes": [...]} whose entries are all probes, the shape of GET /debug/probes.
func parseProbeList(data []byte) ([]probeRef, bool) {
	var list struct {
		Probes *[]probeRef `json:"probes"`
	}
	if json.Unmarshal(data, &list) != nil || list.Probes == nil {
		return nil, false
	}
	for _, p := range *list.Probes {
		if !p.valid() {
			return nil, false
		}
	}
	return *list.Probes, true
}

func isProbeList(data []byte) bool {
	_, ok := parseProbeList(data)
	return ok
}

// probeLookupError rewrites a 404 on /debug/probes/<id> as "probe not found" only when the
// collection answers with a probe list that omits id: a sensor without the probes API also
// returns 404, and a listed probe may still be armed.
func (c *apiClient) probeLookupError(ctx context.Context, id string, status int, err error) error {
	if status != http.StatusNotFound {
		return err
	}
	data, _, listErr := c.getJSON(ctx, "/debug/probes", isProbeList)
	if listErr != nil {
		return err
	}
	probes, _ := parseProbeList(data)
	for _, p := range probes {
		if p.ID == id {
			return fmt.Errorf("%w; the sensor still lists dynamic probe %q, so it may still be active: check list_dynamic_probes", err, id)
		}
	}
	return fmt.Errorf("dynamic probe %q not found: it was deleted, has expired, or never existed", id)
}
