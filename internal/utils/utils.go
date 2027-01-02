package utils

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
)

// HTTPTransportError identifies a failure from http.Client.Do after a request
// was successfully prepared. Callers can distinguish it from local validation,
// marshaling, and request-construction failures without parsing error text.
type HTTPTransportError struct {
	Err error
}

func (err *HTTPTransportError) Error() string { return "HTTP request failed: " + err.Err.Error() }
func (err *HTTPTransportError) Unwrap() error { return err.Err }

// EQExample renders a tracejson/logjson equality condition with both operands
// JSON-encoded, so the example stays valid JSON when field or value contains
// quotes, backslashes, or control characters. HTML escaping is disabled so
// placeholders like <value> and URLs with & stay readable in hints.
func EQExample(field, value string) string {
	return fmt.Sprintf(`{"$eq": [%s, %s]}`, jsonStringLiteral(field), jsonStringLiteral(value))
}

func jsonStringLiteral(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string never fails
	return strings.TrimSuffix(buf.String(), "\n")
}

// Constants for time-related values
const (
	// DefaultLookbackMinutes is the default lookback time in minutes (1 hour)
	DefaultLookbackMinutes = 60
	// MaxLogAttributeLookbackMinutes caps the time window for attribute discovery
	// queries. Longer windows return the same label set at higher cost.
	MaxLogAttributeLookbackMinutes = 60
	// MaxLookbackMinutes bounds lookback_minutes: chunked log and trace reads split a
	// window into hourly requests, so a typo like 10000000 would run past any deadline.
	MaxLookbackMinutes = int(maxLookback / time.Minute)
	// TokenRefreshBuffer is the percentage of token lifetime to refresh before expiry (50%)
	TokenRefreshBufferPercent = 50
)

// ParseToolTimestamp parses tool timestamp input into UTC.
//
// Accepted formats:
// - RFC3339Nano (canonical)
// - RFC3339 (canonical)
// - "2006-01-02 15:04:05" (legacy compatibility; interpreted as UTC)
func ParseToolTimestamp(value string) (time.Time, error) {
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	}

	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}

	return time.Time{}, fmt.Errorf(
		"unsupported time format %q. Use RFC3339/ISO8601 like 2026-02-09T15:04:05Z",
		value,
	)
}

// LookbackOutOfRangeError reports a lookback_minutes above MaxLookbackMinutes,
// naming the value as the caller sent it.
func LookbackOutOfRangeError(requested any) error {
	return LookbackAboveMaxError(requested, MaxLookbackMinutes, "366 days")
}

// LookbackAboveMaxError is LookbackOutOfRangeError for a tool with a tighter cap, so
// the agent is never told to retry with a window that tool refuses.
func LookbackAboveMaxError(requested any, maxMinutes int, maxLabel string) error {
	return fmt.Errorf("lookback_minutes %v is out of range: use a value between 1 and %d (%s), or start_time_iso and end_time_iso for an older window", requested, maxMinutes, maxLabel)
}

// GetTimeRange returns start and end times based on lookback minutes.
// If start_time_iso and end_time_iso are provided, they take precedence.
// Otherwise, returns now and now - lookbackMinutes.
func GetTimeRange(params map[string]interface{}, defaultLookbackMinutes int) (startTime, endTime time.Time, err error) {
	return GetTimeRangeAt(params, defaultLookbackMinutes, Now().UTC())
}

// GetTimeRangeAt returns start and end times based on lookback minutes using the provided current time.
func GetTimeRangeAt(params map[string]interface{}, defaultLookbackMinutes int, now time.Time) (startTime, endTime time.Time, err error) {
	// Always use UTC to ensure consistent behavior across timezones
	endTime = now.UTC()

	// First check if lookback_minutes is provided
	lookbackMinutes := float64(defaultLookbackMinutes)
	var requestedLookback any = defaultLookbackMinutes
	if rawLookback, ok := params["lookback_minutes"]; ok {
		requestedLookback = rawLookback
		switch l := rawLookback.(type) {
		case float64:
			lookbackMinutes = l
		case int:
			lookbackMinutes = float64(l)
		case int64:
			lookbackMinutes = float64(l)
		default:
			return time.Time{}, time.Time{}, fmt.Errorf("Invalid lookback_minutes %q. Use minutes as a number, for example 60 for 1h or 390 for 6h30m", rawLookback)
		}
	}
	// Checked before the duration conversion so the error names the value as sent;
	// infinity falls through to the finiteness error.
	if !math.IsInf(lookbackMinutes, 1) && lookbackMinutes > float64(MaxLookbackMinutes) {
		return time.Time{}, time.Time{}, LookbackOutOfRangeError(requestedLookback)
	}
	lookbackDuration, err := durationFromLookbackMinutes(lookbackMinutes)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	// Default start time based on lookback
	startTime = endTime.Add(-lookbackDuration)

	startTimeStr, hasStart := params["start_time_iso"].(string)
	endTimeStr, hasEnd := params["end_time_iso"].(string)

	if hasStart && startTimeStr != "" {
		parsedStart, parseErr := ParseToolTimestamp(startTimeStr)
		if parseErr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("Invalid start_time_iso %q. Use RFC3339 like 2026-02-09T15:04:05Z. Original error: %w", startTimeStr, parseErr)
		}
		startTime = parsedStart
	}

	if hasEnd && endTimeStr != "" {
		parsedEnd, parseErr := ParseToolTimestamp(endTimeStr)
		if parseErr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("Invalid end_time_iso %q. Use RFC3339 like 2026-02-09T16:04:05Z. Original error: %w", endTimeStr, parseErr)
		}
		endTime = parsedEnd
	}

	// Apply lookback defaults only when one explicit boundary is provided.
	if hasStart && startTimeStr != "" && (!hasEnd || endTimeStr == "") {
		endTime = startTime.Add(lookbackDuration)
	} else if hasEnd && endTimeStr != "" && (!hasStart || startTimeStr == "") {
		startTime = endTime.Add(-lookbackDuration)
	}

	// Validate time range
	if startTime.After(endTime) {
		return time.Time{}, time.Time{}, fmt.Errorf("start_time cannot be after end_time; start_time_iso must be before end_time_iso. Swap the timestamps or widen the window")
	}

	return startTime, endTime, nil
}

func durationFromLookbackMinutes(minutes float64) (time.Duration, error) {
	if math.IsNaN(minutes) || math.IsInf(minutes, 0) {
		return 0, fmt.Errorf("lookback_minutes must be finite")
	}
	if minutes < 1 {
		return 0, fmt.Errorf("lookback_minutes must be at least 1. Use minutes as a number, for example 60 for 1h")
	}
	nanoseconds := minutes * float64(time.Minute)
	maxDuration := math.Nextafter(math.Ldexp(1, 63), 0)
	if nanoseconds > maxDuration {
		return 0, fmt.Errorf("lookback_minutes is too large; use explicit start_time_iso and end_time_iso for this window")
	}
	return time.Duration(nanoseconds), nil
}

func MakePromInstantAPIQuery(ctx context.Context, client *http.Client, promql string, endTimeParam int64, cfg models.Config) (*http.Response, error) {
	promInstantParam := struct {
		Query     string `json:"query"`
		Timestamp int64  `json:"timestamp"`
		ReadURL   string `json:"read_url"`
		Username  string `json:"username"`
		Password  string `json:"password"`
	}{promql, endTimeParam, cfg.PrometheusReadURL, cfg.PrometheusUsername, cfg.PrometheusPassword}
	bodyBytes, err := json.Marshal(promInstantParam)
	if err != nil {
		return nil, err
	}
	reqUrl := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointPromQueryInstant)
	req, err := http.NewRequestWithContext(ctx, "POST", reqUrl, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return nil, err
	}
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	return client.Do(req)
}

// PromResolution is an opt-in resolution hint; the zero value sends neither
// field and leaves the step to the backend. Set one or the other: Step pins an
// absolute step, MaxDataPoints caps points per series and lets the backend
// size the step (a cap, not a target — it only binds once the default step
// would exceed it). Sending both is untested.
type PromResolution struct {
	Step          int64
	MaxDataPoints int64
}

func MakePromRangeAPIQuery(ctx context.Context, client *http.Client, promql string, startTimeParam, endTimeParam int64, cfg models.Config, res PromResolution) (*http.Response, error) {
	// The Last9 PromQL HTTP endpoint treats `timestamp` as the END of the
	// query window and runs Prometheus over [timestamp - window, timestamp]
	// (this is also how MakePromInstantAPIQuery above uses endTimeParam as
	// `timestamp`). Anchoring on startTimeParam shifts every range query
	// backwards by exactly one window length.
	promRangeParam := struct {
		Query         string `json:"query"`
		Timestamp     int64  `json:"timestamp"`
		Window        int64  `json:"window"`
		ReadURL       string `json:"read_url"`
		Username      string `json:"username"`
		Password      string `json:"password"`
		Step          int64  `json:"step,omitempty"`
		MaxDataPoints int64  `json:"max_data_points,omitempty"`
	}{
		Query:         promql,
		Timestamp:     endTimeParam,
		Window:        endTimeParam - startTimeParam,
		ReadURL:       cfg.PrometheusReadURL,
		Username:      cfg.PrometheusUsername,
		Password:      cfg.PrometheusPassword,
		Step:          res.Step,
		MaxDataPoints: res.MaxDataPoints,
	}

	bodyBytes, err := json.Marshal(promRangeParam)
	if err != nil {
		return nil, err
	}

	reqUrl := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointPromQuery)
	req, err := http.NewRequestWithContext(ctx, "POST", reqUrl, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	return client.Do(req)
}

// function to get the values of a particular label, for a given query filter
// path: /prom_label_values

func MakePromLabelValuesAPIQuery(ctx context.Context, client *http.Client, label string, matches string, startTimeParam, endTimeParam int64, cfg models.Config) (*http.Response, error) {
	promLabelValuesParam := struct {
		Label     string   `json:"label"`
		Timestamp int64    `json:"timestamp"`
		Window    int64    `json:"window"`
		ReadURL   string   `json:"read_url"`
		Username  string   `json:"username"`
		Password  string   `json:"password"`
		Matches   []string `json:"matches"`
	}{
		Label:     label,
		Timestamp: endTimeParam,
		Window:    endTimeParam - startTimeParam,
		ReadURL:   cfg.PrometheusReadURL,
		Username:  cfg.PrometheusUsername,
		Password:  cfg.PrometheusPassword,
		Matches:   []string{matches},
	}

	bodyBytes, err := json.Marshal(promLabelValuesParam)
	if err != nil {
		return nil, err
	}

	reqUrl := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointPromLabelValues)
	req, err := http.NewRequestWithContext(ctx, "POST", reqUrl, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+cfg.TokenManager.GetAccessToken(ctx))

	return client.Do(req)
}

// ConvertTimestamp converts a timestamp from the API response to RFC3339 format
func ConvertTimestamp(timestamp any) string {
	switch ts := timestamp.(type) {
	case string:
		// Try to parse as Unix nanoseconds timestamp
		if nsTimestamp, err := strconv.ParseInt(ts, 10, 64); err == nil {
			// Convert nanoseconds to time.Time and format as RFC3339
			return time.Unix(0, nsTimestamp).UTC().Format(time.RFC3339)
		}
		// If it's already a formatted timestamp, return as is
		return ts
	case float64:
		// Convert to int64 and treat as nanoseconds
		return time.Unix(0, int64(ts)).UTC().Format(time.RFC3339)
	case int64:
		// Treat as nanoseconds
		return time.Unix(0, ts).UTC().Format(time.RFC3339)
	default:
		// Fallback to current time if we can't parse
		return Now().UTC().Format(time.RFC3339)
	}
}

// MakeTracesJSONQueryAPI posts a raw trace JSON pipeline to the query_range API with the given time range
func MakeTracesJSONQueryAPI(ctx context.Context, client *http.Client, cfg models.Config, pipeline any, startMs, endMs int64, limit int) (*http.Response, error) {
	// Basic validation
	if client == nil {
		return nil, errors.New("http client cannot be nil")
	}
	if strings.TrimSpace(cfg.APIBaseURL) == "" {
		return nil, errors.New("API base URL cannot be empty")
	}
	if strings.TrimSpace(cfg.TokenManager.GetAccessToken(ctx)) == "" {
		return nil, errors.New("access token cannot be empty")
	}

	// Set default limit when omitted.
	if limit <= 0 {
		limit = 20
	}

	// Build URL
	tracesURL := fmt.Sprintf("%s%s", cfg.APIBaseURL, constants.EndpointTracesQueryRange)
	queryParams := url.Values{}
	queryParams.Add("direction", "backward")
	queryParams.Add("start", fmt.Sprintf("%d", startMs/1000)) // seconds
	queryParams.Add("end", fmt.Sprintf("%d", endMs/1000))     // seconds
	queryParams.Add("region", cfg.Region)
	queryParams.Add("limit", fmt.Sprintf("%d", limit)) // User-specified limit
	queryParams.Add("order", "Timestamp")              // Default order
	fullURL := fmt.Sprintf("%s?%s", tracesURL, queryParams.Encode())

	// Build body
	body := map[string]any{
		"pipeline": pipeline,
	}
	bodyBytes, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal pipeline: %w", err)
	}

	// Create request
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewBuffer(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	// Headers
	bearerToken := constants.BearerPrefix + cfg.TokenManager.GetAccessToken(ctx)
	req.Header.Set(constants.HeaderAccept, constants.HeaderAcceptJSON)
	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
	req.Header.Set(constants.HeaderXLast9APIToken, bearerToken)

	// Execute
	resp, err := client.Do(req)
	if err != nil {
		return nil, &HTTPTransportError{Err: err}
	}

	return resp, nil
}

// Datasource represents a datasource configuration
type Datasource struct {
	Name       string `json:"name"`
	IsDefault  bool   `json:"is_default"`
	URL        string `json:"url"`
	Region     string `json:"region"`
	Properties struct {
		Username          string `json:"username"`
		Password          string `json:"password"`
		LevitateClusterID string `json:"levitate_cluster_id"`
	} `json:"properties"`
}

// normalizeAPIHost trims a configured API host and rejects anything but host[:port]:
// the same value builds both the API base URL and the dashboard deep links.
func normalizeAPIHost(raw string) (string, error) {
	host := strings.TrimRight(strings.TrimSpace(raw), "/")
	if host == "" {
		return "", nil
	}
	if u, err := url.Parse("https://" + host); err != nil || u.Host != host || strings.ContainsAny(host, "@ \t") {
		return "", fmt.Errorf("invalid api_host %q (-api_host / LAST9_API_HOST): use a bare host[:port] such as app.last9.io, without scheme or path", raw)
	}
	return host, nil
}

// PopulateAPICfg populates the API configuration with necessary details
func PopulateAPICfg(cfg *models.Config) error {
	apiHost, err := normalizeAPIHost(cfg.APIHost)
	if err != nil {
		return err
	}
	cfg.APIHost = apiHost
	if cfg.TokenManager == nil {
		return errors.New("TokenManager is required but not initialized")
	}

	accessToken := cfg.TokenManager.GetAccessToken(context.Background())
	orgSlug, err := auth.ExtractOrgSlugFromToken(accessToken)
	if err != nil {
		return fmt.Errorf("failed to extract org slug from token: %w", err)
	}
	cfg.OrgSlug = orgSlug

	actionURL, err := auth.ExtractActionURLFromToken(accessToken)
	if err != nil {
		return fmt.Errorf("failed to extract action URL from token: %w", err)
	}
	cfg.ActionURL = actionURL

	client := last9mcp.WithHTTPTracing(&http.Client{Timeout: constants.DefaultHTTPTimeout})

	if apiHost == "" {
		audURL, parseErr := url.Parse(actionURL)
		if parseErr != nil {
			return fmt.Errorf("failed to derive API host from token aud: %w", parseErr)
		}
		if audURL.Host == "" {
			return errors.New("failed to derive API host from token aud: empty host")
		}
		apiHost = audURL.Host
	}
	cfg.APIHost = apiHost
	cfg.APIBaseURL = fmt.Sprintf("https://%s/api/v4/organizations/%s", apiHost, cfg.OrgSlug)
	cfg.GrafanaAPIBaseURL = fmt.Sprintf("https://%s/api/gp/v1/organizations/%s", apiHost, cfg.OrgSlug)
	req, err := http.NewRequestWithContext(context.Background(), "GET", cfg.APIBaseURL+constants.EndpointDatasources, nil)
	if err != nil {
		return fmt.Errorf("failed to create request for datasources: %w", err)
	}
	req.Header.Set(constants.HeaderXLast9APIToken, constants.BearerPrefix+accessToken)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to get metrics datasource: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to get metrics datasource: %s", resp.Status)
	}
	var datasourcesList []Datasource
	if err := json.NewDecoder(resp.Body).Decode(&datasourcesList); err != nil {
		return fmt.Errorf("failed to decode metrics datasources response: %w", err)
	}

	// Find the datasource to use
	var selectedDatasource *Datasource
	if cfg.DatasourceName != "" {
		// Use specified datasource by name
		for i := range datasourcesList {
			if datasourcesList[i].Name == cfg.DatasourceName {
				selectedDatasource = &datasourcesList[i]
				break
			}
		}
		if selectedDatasource == nil {
			return fmt.Errorf("datasource with name '%s' not found", cfg.DatasourceName)
		}
	} else {
		// Use default datasource
		for i := range datasourcesList {
			if datasourcesList[i].IsDefault {
				selectedDatasource = &datasourcesList[i]
				break
			}
		}
		if selectedDatasource == nil {
			return errors.New("default datasource not found")
		}
	}

	// Set config from selected datasource
	cfg.PrometheusReadURL = selectedDatasource.URL
	cfg.PrometheusUsername = selectedDatasource.Properties.Username
	cfg.PrometheusPassword = selectedDatasource.Properties.Password
	cfg.Region = selectedDatasource.Region
	cfg.ClusterID = selectedDatasource.Properties.LevitateClusterID

	if err := validatePopulatedDatasourceCfg(cfg); err != nil {
		return err
	}

	// Cache all datasources so handlers can resolve per-query datasource credentials
	// without an extra API call on each request.
	cfg.Datasources = make([]models.DatasourceInfo, 0, len(datasourcesList))
	for _, ds := range datasourcesList {
		cfg.Datasources = append(cfg.Datasources, models.DatasourceInfo{
			Name:      ds.Name,
			ReadURL:   ds.URL,
			Username:  ds.Properties.Username,
			Password:  ds.Properties.Password,
			Region:    ds.Region,
			ClusterID: ds.Properties.LevitateClusterID,
			IsDefault: ds.Name == selectedDatasource.Name,
		})
	}

	return nil
}

func validatePopulatedDatasourceCfg(cfg *models.Config) error {
	if cfg.PrometheusReadURL == "" || cfg.PrometheusUsername == "" ||
		cfg.PrometheusPassword == "" || cfg.Region == "" || cfg.ClusterID == "" {
		return errors.New("selected datasource missing required properties")
	}
	return nil
}

// EscapePromQLLabel escapes special characters in a PromQL label value so an
// interpolated value cannot terminate the matcher and alter the selector.
func EscapePromQLLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", `\n`)
	return s
}
