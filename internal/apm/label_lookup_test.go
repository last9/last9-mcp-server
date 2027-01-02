package apm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type labelLookupRequest struct {
	Path   string
	Window int64
}

// labelLookupServer answers each call with the next body in bodies (the last one repeats)
// and records the path and window of every request.
func labelLookupServer(t *testing.T, bodies ...string) (models.Config, *http.Client, *[]labelLookupRequest) {
	t.Helper()
	var got []labelLookupRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var payload struct {
			Window int64 `json:"window"`
		}
		_ = json.Unmarshal(raw, &payload)
		got = append(got, labelLookupRequest{Path: r.URL.Path, Window: payload.Window})
		body := bodies[min(len(got), len(bodies))-1]
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)

	cfg := models.Config{APIBaseURL: srv.URL, Region: "us-east-1"}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}
	return cfg, srv.Client(), &got
}

func lookupTexts(t *testing.T, result *mcp.CallToolResult) []string {
	t.Helper()
	if result == nil {
		t.Fatal("nil result")
	}
	if result.IsError {
		t.Fatalf("unexpected tool error: %+v", result.Content)
	}
	var texts []string
	for _, c := range result.Content {
		tc, ok := c.(*mcp.TextContent)
		if !ok {
			t.Fatalf("content %T, want *mcp.TextContent", c)
		}
		texts = append(texts, tc.Text)
	}
	return texts
}

func windows(reqs []labelLookupRequest) []int64 {
	var out []int64
	for _, r := range reqs {
		out = append(out, r.Window)
	}
	return out
}

const (
	defaultWindowSeconds = 60 * 60
	sparseWindowSeconds  = 4 * 24 * 60 * 60
)

func TestResolveLabelWindowPreservesDurationAndValidatesBounds(t *testing.T) {
	tests := []struct {
		name              string
		start, end        string
		lookbackMinutes   float64
		wantWindowSeconds int64
		wantErr           string
	}{
		{name: "fractional lookback", lookbackMinutes: 1.5, wantWindowSeconds: 90},
		{name: "whole lookback", lookbackMinutes: 2, wantWindowSeconds: 120},
		{
			name:              "maximum lookback",
			lookbackMinutes:   float64(utils.MaxLookbackMinutes),
			wantWindowSeconds: int64(utils.MaxLookbackMinutes) * 60,
		},
		{name: "lookback above maximum", lookbackMinutes: float64(utils.MaxLookbackMinutes) + 0.5, wantErr: "between 1 and 527040 (366 days)"},
		{name: "overflowing lookback", lookbackMinutes: 1e300, wantErr: "lookback_minutes 1e+300 is out of range"},
		{name: "positive infinity", lookbackMinutes: math.Inf(1), wantErr: "lookback_minutes must be finite"},
		{name: "not a number", lookbackMinutes: math.NaN(), wantErr: "lookback_minutes must be finite"},
		{
			name:              "explicit boundaries take precedence",
			start:             "2026-11-25T02:00:00Z",
			end:               "2026-11-25T02:03:00Z",
			lookbackMinutes:   1.5,
			wantWindowSeconds: 180,
		},
		{
			name:    "equal boundaries",
			start:   "2026-11-25T02:00:00Z",
			end:     "2026-11-25T02:00:00Z",
			wantErr: "end_time_iso must be after start_time_iso",
		},
		{
			name:    "reversed boundaries",
			start:   "2026-11-25T02:01:00Z",
			end:     "2026-11-25T02:00:00Z",
			wantErr: "start_time cannot be after end_time",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			window, err := resolveLabelWindow(tt.start, tt.end, tt.lookbackMinutes)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveLabelWindow() error: %v", err)
			}
			if got := window.end - window.start; got != tt.wantWindowSeconds {
				t.Errorf("window = %ds, want %ds", got, tt.wantWindowSeconds)
			}
		})
	}
}

func TestLabelLookupConsumersRejectOutOfRangeLookbackBeforeQuerying(t *testing.T) {
	tests := []struct {
		name string
		call func(*http.Client, models.Config) error
	}{
		{
			name: "labels",
			call: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
					MatchQuery: "up", LookbackMinutes: 1e300,
				})
				return err
			},
		},
		{
			name: "label values",
			call: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
					MatchQuery: "up", Label: "job", LookbackMinutes: 1e300,
				})
				return err
			},
		},
		{
			name: "log services",
			call: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewGetLogServicesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogServicesArgs{
					LookbackMinutes: 1e300,
				})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, client, got := labelLookupServer(t, `[]`)
			err := tt.call(client, cfg)
			if err == nil || !strings.Contains(err.Error(), "between 1 and 527040 (366 days)") {
				t.Fatalf("err = %v, want an out-of-range lookback error", err)
			}
			if len(*got) != 0 {
				t.Fatalf("queries = %d, want 0", len(*got))
			}
		})
	}
}

func TestPromqlLabelValues_ScopedEmptyRetriesWiderWithNote(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `[]`, `["bucket-a","bucket-b"]`)

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: `aws_s3_bucketsizebytes{Namespace="AWS/S3"}`,
		Label:      "BucketName",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if w := windows(*got); len(w) != 2 || w[0] != defaultWindowSeconds || w[1] != sparseWindowSeconds {
		t.Fatalf("windows = %v, want [%d %d]", w, defaultWindowSeconds, sparseWindowSeconds)
	}
	texts := lookupTexts(t, result)
	if len(texts) != 2 {
		t.Fatalf("content blocks = %d, want 2 (values, note): %q", len(texts), texts)
	}
	if texts[0] != `["bucket-a","bucket-b"]` {
		t.Fatalf("values = %s, want the wider window's", texts[0])
	}
	want := "No label values in the last 60 minutes; found 2 over the last 4 days (metric reports sparsely). Showing the wider window."
	if texts[1] != want {
		t.Fatalf("note = %q, want %q", texts[1], want)
	}
}

// The datasource note follows the retry note, so descriptions call it an additional block.
func TestPromqlLabelValues_RetryAndDatasourceNotesFollowValues(t *testing.T) {
	cfg, client, _ := labelLookupServer(t, `[]`, `["bucket-a"]`)
	cfg.Datasources = []models.DatasourceInfo{{Name: "staging", ReadURL: "https://staging.example.com/prom", Username: "u", Password: "p", Region: "ap-south-1"}}

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "up", Label: "job", Datasource: "stagign",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	texts := lookupTexts(t, result)
	if len(texts) != 3 || texts[0] != `["bucket-a"]` ||
		!strings.HasPrefix(texts[1], "No label values in the last 60 minutes") ||
		texts[2] != `Using datasource "staging" (closest match to "stagign").` {
		t.Fatalf("texts = %q, want values, retry note, datasource note", texts)
	}
}

// The labels API wraps its list as {"labels":[...]}; these tests stub that live shape.
func TestPromqlLabels_ScopedEmptyRetriesWiderWithNote(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `{"labels":[]}`, `{"labels":["__name__","BucketName","StorageType"]}`)

	result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
		MatchQuery: `{__name__="aws_s3_bucketsizebytes"}`,
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if w := windows(*got); len(w) != 2 || w[1] != sparseWindowSeconds {
		t.Fatalf("windows = %v, want a retry over %d", w, sparseWindowSeconds)
	}
	texts := lookupTexts(t, result)
	if len(texts) != 2 || texts[0] != `{"labels":["__name__","BucketName","StorageType"]}` ||
		!strings.HasPrefix(texts[1], "No labels in the last 60 minutes; found 3 over the last 4 days") {
		t.Fatalf("texts = %q, want wider labels plus note", texts)
	}
}

// The live labels API reports __name__ even for a metric with no samples in the window,
// so a result holding only __name__ must count as empty and keep the sparse retry.
func TestPromqlLabels_OnlyNameLabelCountsAsEmpty(t *testing.T) {
	wide := `{"labels":["__name__","BucketName","StorageType"]}`
	for _, lookback := range []float64{0, 60} {
		t.Run(fmt.Sprint(lookback), func(t *testing.T) {
			cfg, client, got := labelLookupServer(t, `{"labels":["__name__"]}`, wide)

			result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
				MatchQuery: "aws_cost_unblended_USD", LookbackMinutes: lookback,
			})
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if w := windows(*got); len(w) != 2 || w[1] != sparseWindowSeconds {
				t.Fatalf("windows = %v, want a retry over %d", w, sparseWindowSeconds)
			}
			texts := lookupTexts(t, result)
			if len(texts) != 2 || texts[0] != wide ||
				!strings.HasPrefix(texts[1], "No labels in the last 60 minutes; found 3 over the last 4 days") {
				t.Fatalf("texts = %q, want wider labels plus note", texts)
			}
		})
	}
}

func TestPromqlLabels_OnlyNameLabelInBothWindowsSaysSo(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `{"labels":["__name__"]}`)

	result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
		MatchQuery: "daily_metric",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if len(*got) != 2 {
		t.Fatalf("requests = %d, want 2", len(*got))
	}
	texts := lookupTexts(t, result)
	want := "No labels in the last 60 minutes or the last 4 days."
	if len(texts) != 2 || texts[0] != `{"labels":["__name__"]}` || texts[1] != want {
		t.Fatalf("texts = %q, want the default body and %q", texts, want)
	}
}

// Label values have no implicit entry: a lone "__name__" value is a real result.
func TestPromqlLabelValues_LoneNameValueIsNotEmpty(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `["__name__"]`)

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "daily_metric",
		Label:      "env",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("requests = %d, want 1", len(*got))
	}
	if texts := lookupTexts(t, result); len(texts) != 1 || texts[0] != `["__name__"]` {
		t.Fatalf("texts = %q, want the default window's values only", texts)
	}
}

func TestPromqlLabels_ScopedEmptyBothWindowsSaysSo(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `{"labels":null}`)

	result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
		MatchQuery: "daily_metric",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if len(*got) != 2 {
		t.Fatalf("requests = %d, want 2", len(*got))
	}
	texts := lookupTexts(t, result)
	want := "No labels in the last 60 minutes or the last 4 days."
	if len(texts) != 2 || texts[0] != `{"labels":null}` || texts[1] != want {
		t.Fatalf("texts = %q, want [`{\"labels\":null}` %q]", texts, want)
	}
}

func TestPromqlLabelValues_WiderNonArrayResultIsShownWithoutCount(t *testing.T) {
	cfg, client, _ := labelLookupServer(t, `[]`, `{"values":["a"]}`)

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "daily_metric",
		Label:      "env",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	texts := lookupTexts(t, result)
	want := "No label values in the last 60 minutes; found a non-empty result over the last 4 days (metric reports sparsely). Showing the wider window."
	if len(texts) != 2 || texts[0] != `{"values":["a"]}` || texts[1] != want {
		t.Fatalf("texts = %q, want the wider body and %q", texts, want)
	}
}

func TestPromqlLabelValues_ScopedEmptyBothWindowsSaysSo(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `[]`)

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "daily_metric",
		Label:      "env",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}

	if len(*got) != 2 {
		t.Fatalf("requests = %d, want 2", len(*got))
	}
	texts := lookupTexts(t, result)
	want := "No label values in the last 60 minutes or the last 4 days."
	if len(texts) != 2 || texts[0] != `[]` || texts[1] != want {
		t.Fatalf("texts = %q, want [`[]` %q]", texts, want)
	}
}

func TestPromqlLabelValues_ExplicitWindowNeverRetries(t *testing.T) {
	cases := map[string]PromqlLabelValuesArgs{
		"lookback_minutes":                 {LookbackMinutes: 30},
		"lookback_minutes just over 60":    {LookbackMinutes: 61},
		"start_time_iso":                   {StartTimeISO: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)},
		"end_time_iso":                     {EndTimeISO: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)},
		"end_time_iso with lookback at 60": {EndTimeISO: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), LookbackMinutes: 60},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, client, got := labelLookupServer(t, `[]`)
			args.MatchQuery = "daily_metric"
			args.Label = "env"

			result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, args)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if len(*got) != 1 {
				t.Fatalf("requests = %d, want 1 (explicit window is never widened)", len(*got))
			}
			if texts := lookupTexts(t, result); len(texts) != 1 || texts[0] != `[]` {
				t.Fatalf("texts = %q, want the raw empty array only", texts)
			}
		})
	}
}

// Agents usually pass lookback_minutes=60 explicitly; that is the default window, so it
// must keep the sparse-metric retry rather than turn it off.
func TestLabelLookups_ExplicitDefaultLookbackRetries(t *testing.T) {
	tests := []struct {
		name string
		call func(*http.Client, models.Config) (*mcp.CallToolResult, error)
	}{
		{
			name: "label values",
			call: func(client *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
				result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
					MatchQuery: "daily_metric", Label: "env", LookbackMinutes: 60,
				})
				return result, err
			},
		},
		{
			name: "labels",
			call: func(client *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
				result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
					MatchQuery: "daily_metric", LookbackMinutes: 60,
				})
				return result, err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, client, got := labelLookupServer(t, `[]`, `["prod"]`)
			result, err := tt.call(client, cfg)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if w := windows(*got); len(w) != 2 || w[0] != defaultWindowSeconds || w[1] != sparseWindowSeconds {
				t.Fatalf("windows = %v, want [%d %d]", w, defaultWindowSeconds, sparseWindowSeconds)
			}
			if texts := lookupTexts(t, result); len(texts) != 2 || texts[0] != `["prod"]` || !strings.Contains(texts[1], "over the last 4 days") {
				t.Fatalf("texts = %q, want the wider values plus the retry note", texts)
			}
		})
	}
}

func TestPromqlLabels_UnscopedEmptyNeverRetries(t *testing.T) {
	for _, query := range []string{`{job="api"}`, `{__name__=~"aws_.*"}`, `sum(rate(http_requests_total[5m]))`, `aws_s3_bucketsizebytes{} or up{}`} {
		t.Run(query, func(t *testing.T) {
			cfg, client, got := labelLookupServer(t, `{"labels":[]}`)

			result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{MatchQuery: query})
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			if len(*got) != 1 {
				t.Fatalf("requests = %d, want 1 (unscoped lookups are not widened)", len(*got))
			}
			if texts := lookupTexts(t, result); len(texts) != 1 || texts[0] != `{"labels":[]}` {
				t.Fatalf("texts = %q, want the raw empty result only", texts)
			}
		})
	}
}

func TestPromqlLabelValues_NonEmptyDefaultWindowNeverRetries(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `["prod"]`)

	result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "up",
		Label:      "env",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if len(*got) != 1 {
		t.Fatalf("requests = %d, want 1", len(*got))
	}
	if texts := lookupTexts(t, result); len(texts) != 1 || texts[0] != `["prod"]` {
		t.Fatalf("texts = %q, want the default window's values only", texts)
	}
}

func TestPromqlLabelValues_FailedRetryKeepsDefaultResultWithNote(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 2 {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	cfg := models.Config{APIBaseURL: srv.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}

	result, _, err := NewPromqlLabelValuesHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
		MatchQuery: "daily_metric",
		Label:      "env",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	texts := lookupTexts(t, result)
	if len(texts) != 2 || texts[0] != `[]` || !strings.HasPrefix(texts[1], "No label values in the last 60 minutes; retrying over the last 4 days failed: ") {
		t.Fatalf("texts = %q, want the default window's empty array and a failed-retry note", texts)
	}
}

// failAfterFirst passes the first request through and fails every later one with err.
type failAfterFirst struct {
	base  http.RoundTripper
	err   error
	calls int
}

func (f *failAfterFirst) RoundTrip(r *http.Request) (*http.Response, error) {
	f.calls++
	if f.calls > 1 {
		return nil, f.err
	}
	return f.base.RoundTrip(r)
}

func TestLabelLookups_StoppedRetryReturnsContextError(t *testing.T) {
	tools := map[string]func(*http.Client, models.Config) (*mcp.CallToolResult, error){
		"label values": func(client *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			result, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
				MatchQuery: "daily_metric", Label: "env", LookbackMinutes: 60,
			})
			return result, err
		},
		"labels": func(client *http.Client, cfg models.Config) (*mcp.CallToolResult, error) {
			result, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
				MatchQuery: "daily_metric", LookbackMinutes: 60,
			})
			return result, err
		},
	}
	for name, call := range tools {
		for _, stop := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(fmt.Sprintf("%s/%v", name, stop), func(t *testing.T) {
				cfg, srvClient, _ := labelLookupServer(t, `[]`)
				transport := &failAfterFirst{base: srvClient.Transport, err: stop}

				result, err := call(&http.Client{Transport: transport}, cfg)

				if transport.calls != 2 {
					t.Fatalf("requests = %d, want the default lookup and the retry", transport.calls)
				}
				if !errors.Is(err, stop) || result != nil {
					t.Fatalf("result = %v, err = %v; want no result and %v", result, err, stop)
				}
			})
		}
	}
}

func TestIsMetricScopedSelector(t *testing.T) {
	cases := map[string]bool{
		"up": true,
		` aws_s3_bucketsizebytes{Namespace="AWS/S3"}`: true,
		"node:cpu:rate5m {}":                          true,
		`{__name__="up"}`:                             true,
		`{job="api", __name__ = 'up'}`:                true,
		`{job="api"}`:                                 false,
		`{__name__=~"up|down"}`:                       false,
		`{__name__!="up"}`:                            false,
		"sum(up)":                                     false,
		"up or down":                                  false,
		`up{} or down{}`:                              false,
		`up{job="a"} / down`:                          false,
		`{__name__="up"} or {__name__="down"}`:        false,
		`sum({__name__="up"})`:                        false,
		"":                                            false,
	}
	for query, want := range cases {
		if got := isMetricScopedSelector(query); got != want {
			t.Errorf("isMetricScopedSelector(%q) = %v, want %v", query, got, want)
		}
	}
}

func TestResultLen(t *testing.T) {
	cases := []struct {
		field string
		body  string
		want  int
	}{
		{"", `[]`, 0},
		{"", `null`, 0},
		{"", `["a","b"]`, 2},
		{"", `{"values":["a"]}`, -1},
		{"", ``, -1},
		{"labels", `{"labels":[]}`, 0},
		{"labels", `{"labels":null}`, 0},
		{"labels", `{"labels":["a","b"]}`, 2},
		{"labels", `["a"]`, 1},
		{"labels", `null`, 0},
		{"labels", `{}`, -1},
		{"labels", `{"Labels":[]}`, -1},
		{"labels", `{"labels":"a"}`, -1},
		{"labels", `{"labels":{}}`, -1},
		{"labels", ``, -1},
	}
	for _, c := range cases {
		if got := resultLen([]byte(c.body), c.field); got != c.want {
			t.Errorf("resultLen(%q, %q) = %d, want %d", c.body, c.field, got, c.want)
		}
	}
}

func TestPromqlLabelLookups_BadTimeReportedBeforeBadDatasource(t *testing.T) {
	cfg, client, got := labelLookupServer(t, `[]`)
	handlers := map[string]func() error{
		"prometheus_label_values": func() error {
			_, _, err := NewPromqlLabelValuesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelValuesArgs{
				MatchQuery: "up", Label: "env", StartTimeISO: "yesterday", Datasource: "missing",
			})
			return err
		},
		"prometheus_labels": func() error {
			_, _, err := NewPromqlLabelsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, PromqlLabelsArgs{
				MatchQuery: "up", StartTimeISO: "yesterday", Datasource: "missing",
			})
			return err
		},
	}
	for name, call := range handlers {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil || !strings.Contains(err.Error(), `start_time_iso "yesterday"`) {
				t.Fatalf("err = %v, want the start_time_iso error first", err)
			}
		})
	}
	if len(*got) != 0 {
		t.Fatalf("requests = %d, want 0", len(*got))
	}
}
