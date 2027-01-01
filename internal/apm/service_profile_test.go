package apm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apiservices "last9-mcp/internal/last9api/services"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetServiceProfileHandler_CachesRepeatedProfile(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"service":"checkout","telemetry":{"logs":"present"}}`))
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}
	handler := NewGetServiceProfileHandler(server.Client(), cfg)

	first, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatalf("first call: %v", err)
	}
	second, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatalf("second call: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want one within the cache TTL", got)
	}
	if utils.GetTextContent(t, second) != utils.GetTextContent(t, first) {
		t.Fatal("cached response differs from the original response")
	}
}

func TestGetServiceProfileHandler_CoalescesConcurrentProfileFetches(t *testing.T) {
	var requests atomic.Int32
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			close(requestStarted)
		}
		<-releaseRequest
		_, _ = w.Write([]byte(`{"service":"checkout"}`))
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}
	handler := NewGetServiceProfileHandler(server.Client(), cfg)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var callers sync.WaitGroup
	callers.Add(2)
	for range 2 {
		go func() {
			defer callers.Done()
			<-start
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "checkout"})
			errs <- err
		}()
	}
	close(start)
	<-requestStarted
	close(releaseRequest)
	callers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("handler: %v", err)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want one coalesced request", got)
	}
}

func TestGetServiceProfileHandler_CancelledCallerDoesNotCancelSharedFetch(t *testing.T) {
	var requests atomic.Int32
	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			close(requestStarted)
		}
		<-releaseRequest
		_, _ = w.Write([]byte(`{"service":"checkout"}`))
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}
	handler := NewGetServiceProfileHandler(server.Client(), cfg)

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() {
		_, _, err := handler(firstCtx, &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "checkout"})
		firstErr <- err
	}()
	<-requestStarted
	cancelFirst()
	if err := <-firstErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled caller error = %v, want context cancellation", err)
	}

	secondResult := make(chan *mcp.CallToolResult, 1)
	secondErr := make(chan error, 1)
	go func() {
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "checkout"})
		secondResult <- result
		secondErr <- err
	}()
	close(releaseRequest)

	if err := <-secondErr; err != nil {
		t.Fatalf("second caller: %v", err)
	}
	if result := <-secondResult; !strings.Contains(utils.GetTextContent(t, result), `"service":"checkout"`) {
		t.Fatal("second caller did not receive the shared profile")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want the detached fetch shared across callers", got)
	}
}

func TestGetServiceProfileHandler_ForwardsRegionAndService(t *testing.T) {
	var captured apiservices.GetServiceProfileInput
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/service_profile" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(serviceProfileResponse{
			Service: captured.Service,
			SignalShape: signalShapeResponse{
				SeveritySet: "none",
				LevelField:  "level",
			},
			Telemetry: telemetryPresenceResponse{Logs: "present", Traces: "present"},
		})
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL:         server.URL,
		PrometheusReadURL:  "https://prom.example.com",
		PrometheusUsername: "u",
		PrometheusPassword: "p",
		Region:             "ap-south-1",
	}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}

	handler := NewGetServiceProfileHandler(server.Client(), cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "pay-svc"})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Service != "pay-svc" || captured.Region != "ap-south-1" || captured.ReadURL != "https://prom.example.com" {
		t.Fatalf("body %+v", captured)
	}
	text := utils.GetTextContent(t, result)
	brief, rawJSON, found := strings.Cut(text, "\n\n")
	if !found {
		t.Fatalf("want brief and JSON separated by a blank line, got:\n%s", text)
	}
	if !strings.Contains(brief, "severity_set: none") {
		t.Fatalf("brief missing severity routing:\n%s", brief)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &decoded); err != nil {
		t.Fatalf("trailing payload is not valid JSON (%v):\n%s", err, rawJSON)
	}
	if decoded["service"] != "pay-svc" {
		t.Fatalf("raw JSON lost the service field: %v", decoded["service"])
	}
}

func TestGetServiceProfileHandler_RoutingPreservesRawJSON(t *testing.T) {
	for _, raw := range []string{
		"{\n  \"service\":\"api\", \"domains\":[\"apm\"], \"domain_envs\":{\"apm\":[\"production\"]}, \"log_indexes\":[\"archive\",\"default\"], \"log_index_envs\":{\"archive\":[\"staging\"],\"default\":[\"production\"]}, \"future_field\":true\n}\n",
		`{"service":"api","domains":null,"domain_envs":null,"log_indexes":null,"log_index_envs":null}`,
		`{"service":"api"}`,
	} {
		t.Run(raw, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(raw)) }))
			defer server.Close()
			cfg := models.Config{APIBaseURL: server.URL, TokenManager: &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}}
			result, _, err := NewGetServiceProfileHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "api"})
			if err != nil {
				t.Fatal(err)
			}
			brief, payload, found := strings.Cut(utils.GetTextContent(t, result), "\n\n")
			if !found || payload != raw {
				t.Fatalf("raw payload changed: %q", payload)
			}
			if strings.Contains(brief, "brief unavailable") {
				t.Fatalf("routing must decode: %s", brief)
			}
			if strings.Contains(raw, "future_field") && (!strings.Contains(brief, "→ domain: apm (production)") || !strings.Contains(brief, "→ log index: archive (staging), default (production)")) {
				t.Fatalf("missing routing: %s", brief)
			}
		})
	}
}

// dependencies is null in v1 and will be populated later; a shape change there
// must not take the whole tool down when the raw JSON is still usable.
func TestGetServiceProfileHandler_UnparsableBodyStillReturnsRawJSON(t *testing.T) {
	const drifted = `{"service":"pay-svc","dependencies":[{"db":"pg"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(drifted))
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}

	handler := NewGetServiceProfileHandler(server.Client(), cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "pay-svc"})
	if err != nil {
		t.Fatalf("schema drift must not fail the call: %v", err)
	}
	text := utils.GetTextContent(t, result)
	if !strings.Contains(text, drifted) {
		t.Fatalf("want raw JSON passed through, got:\n%s", text)
	}
	// A dropped brief must announce itself; silently returning bare JSON hides
	// that the routing guidance is gone.
	if !strings.Contains(text, "brief unavailable") {
		t.Fatalf("dropped brief must be marked, got:\n%s", text)
	}
}

// A null or empty body unmarshals into a zero struct, which used to render
// "Service profile: " with no name at all.
func TestGetServiceProfileHandler_EmptyBodyKeepsServiceName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`null`))
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}

	handler := NewGetServiceProfileHandler(server.Client(), cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "pay-svc"})
	if err != nil {
		t.Fatalf("empty body must not fail the call: %v", err)
	}
	if text := utils.GetTextContent(t, result); !strings.Contains(text, "Service profile: pay-svc") {
		t.Fatalf("want the requested name echoed, got:\n%s", text)
	}
}

func TestGetServiceProfileHandler_ErrorBodyIsSanitized(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`invalid request: {"password":"hunter2","read_url":"https://prom.example.com"}`))
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL:         server.URL,
		PrometheusPassword: "hunter2",
		PrometheusReadURL:  "https://prom.example.com",
	}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}

	handler := NewGetServiceProfileHandler(server.Client(), cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "pay-svc"})
	if err == nil {
		t.Fatal("expected error on API 400, got nil")
	}
	for _, leaked := range []string{"hunter2", "prom.example.com"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("upstream error leaked %q: %v", leaked, err)
		}
	}
}

func TestGetServiceProfileHandler_EmptyServiceName(t *testing.T) {
	cfg := models.Config{APIBaseURL: "https://example.com"}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Add(24 * time.Hour),
	}

	handler := NewGetServiceProfileHandler(http.DefaultClient, cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: ""})
	if err == nil {
		t.Fatal("expected error for empty service_name, got nil")
	}
	if !strings.Contains(err.Error(), "service_name is required") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestGetServiceProfileHandler_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/service_profile" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL:         server.URL,
		PrometheusReadURL:  "https://prom.example.com",
		PrometheusUsername: "u",
		PrometheusPassword: "p",
		Region:             "ap-south-1",
	}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Add(24 * time.Hour),
	}

	handler := NewGetServiceProfileHandler(server.Client(), cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceProfileArgs{ServiceName: "pay-svc"})
	if err == nil {
		t.Fatal("expected error on API 500, got nil")
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("expected HTTP status in error message, got: %v", err)
	}
}

func TestGetServiceProfilePhaseTiming(t *testing.T) {
	for _, outcome := range []string{"success", "upstream failure", "incomplete body"} {
		t.Run(outcome, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if outcome == "upstream failure" {
					time.Sleep(5 * time.Millisecond)
					http.Error(w, "private upstream diagnostic", http.StatusInternalServerError)
					return
				}
				if outcome == "incomplete body" {
					w.Header().Set("Content-Length", "10000")
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				time.Sleep(5 * time.Millisecond)
				_, _ = w.Write([]byte(`{"service":"api","future_field":true}`))
			}))
			defer server.Close()
			cfg := models.Config{APIBaseURL: server.URL, TokenManager: &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)}}
			ctx, finish := utils.RecordedSpanContext(t)
			result, _, err := NewGetServiceProfileHandler(server.Client(), cfg)(ctx, nil, GetServiceProfileArgs{ServiceName: "api"})
			failed := outcome != "success"
			if (err != nil) != failed {
				t.Fatalf("err=%v, want failure %v", err, failed)
			}
			attrs := finish()
			value, ok := attrs["last9.phase.request.duration_ms"]
			if !ok || value.AsFloat64() < 5 {
				t.Errorf("request duration=%v, must include body read", value)
			}
			if got := attrs["last9.phase.request.failed"].AsBool(); got != failed {
				t.Errorf("request failed=%v, want %v", got, failed)
			}
			if !failed && !strings.Contains(utils.GetTextContent(t, result), `{"service":"api","future_field":true}`) {
				t.Fatal("raw response changed")
			}
		})
	}
}

func TestGetServiceProfileDeepLinkMatchesSignals(t *testing.T) {
	cases := []struct {
		name        string
		service     string
		datasource  string
		body        string
		wantPath    string
		wantHas     string
		wantIndex   string
		wantCluster string
		wantRegion  string // of the index lookup; empty when none is made
	}{
		{
			name:        "traces present links to service catalog",
			service:     "checkout",
			body:        `{"service":"checkout","telemetry":{"traces":"present","logs":"present","metrics":"absent"}}`,
			wantPath:    "/v2/organizations/acme/service-catalog/checkout",
			wantCluster: "cluster-default",
		},
		{
			name:        "metrics present links to service catalog",
			service:     "worker",
			body:        `{"service":"worker","telemetry":{"traces":"absent","logs":"absent","metrics":"present"}}`,
			wantPath:    "/v2/organizations/acme/service-catalog/worker",
			wantCluster: "cluster-default",
		},
		{
			name:        "logs only links to logs filtered by service",
			service:     "mailer",
			body:        `{"service":"mailer","telemetry":{"traces":"absent","logs":"present","metrics":"absent"},"log_indexes":["default"]}`,
			wantPath:    "/v2/organizations/acme/logs",
			wantHas:     "mailer",
			wantCluster: "cluster-default",
		},
		{
			name:        "logs only in a named index links that index",
			service:     "billing",
			body:        `{"service":"billing","telemetry":{"traces":"absent","logs":"present","metrics":"absent"},"log_indexes":["payments"]}`,
			wantPath:    "/v2/organizations/acme/logs",
			wantHas:     "billing",
			wantIndex:   "physical:idx-123",
			wantCluster: "cluster-default",
			wantRegion:  "us-east-1",
		},
		{
			name:        "selected datasource scopes index lookup and link",
			service:     "billing",
			datasource:  "prod-eu",
			body:        `{"service":"billing","telemetry":{"traces":"absent","logs":"present","metrics":"absent"},"log_indexes":["payments"]}`,
			wantPath:    "/v2/organizations/acme/logs",
			wantHas:     "billing",
			wantIndex:   "physical:idx-123",
			wantCluster: "cluster-eu",
			wantRegion:  "eu-west-1",
		},
		{
			name:        "selected datasource scopes service catalog link",
			service:     "checkout",
			datasource:  "prod-eu",
			body:        `{"service":"checkout","telemetry":{"traces":"present","logs":"absent","metrics":"absent"}}`,
			wantPath:    "/v2/organizations/acme/service-catalog/checkout",
			wantCluster: "cluster-eu",
		},
		{
			name:       "logs only in an unresolvable index omits deep link",
			service:    "ledger",
			body:       `{"service":"ledger","telemetry":{"traces":"absent","logs":"present","metrics":"absent"},"log_indexes":["unknown-index"]}`,
			wantRegion: "us-east-1",
		},
		{
			name:    "no signals omits deep link",
			service: "empty",
			body:    `{"service":"empty","telemetry":{"traces":"absent","logs":"absent","metrics":"absent"}}`,
		},
		{
			name:    "unparseable profile omits deep link",
			service: "broken",
			body:    `not-json`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var indexRegion atomic.Value
			indexRegion.Store("")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/logs_settings/physical_indexes" {
					indexRegion.Store(r.URL.Query().Get("region"))
					_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			cfg := models.Config{
				APIBaseURL:   server.URL,
				OrgSlug:      "acme",
				ClusterID:    "cluster-default",
				Region:       "us-east-1",
				TokenManager: &auth.TokenManager{AccessToken: "tok", ExpiresAt: time.Now().Add(time.Hour)},
				Datasources: []models.DatasourceInfo{
					{Name: "prod-eu", ReadURL: "https://prod-eu.example.com/prom", Username: "u", Password: "p", Region: "eu-west-1", ClusterID: "cluster-eu"},
				},
			}
			result, _, err := NewGetServiceProfileHandler(server.Client(), cfg)(context.Background(), nil, GetServiceProfileArgs{ServiceName: tc.service, Datasource: tc.datasource})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := indexRegion.Load().(string); got != tc.wantRegion {
				t.Fatalf("index lookup region=%q, want %q", got, tc.wantRegion)
			}
			if tc.wantPath == "" {
				if result.Meta != nil {
					t.Fatalf("got Meta=%v, want nil", result.Meta)
				}
				return
			}
			rawURL, ok := result.Meta["reference_url"].(string)
			if !ok || rawURL == "" {
				t.Fatalf("missing reference_url in Meta=%v", result.Meta)
			}
			parsedURL, err := url.Parse(rawURL)
			if err != nil {
				t.Fatalf("invalid reference_url %q: %v", rawURL, err)
			}
			if parsedURL.Path != tc.wantPath {
				t.Fatalf("reference_url path=%q, want %q (url=%q)", parsedURL.Path, tc.wantPath, rawURL)
			}
			if tc.wantHas != "" && !strings.Contains(rawURL, tc.wantHas) {
				t.Fatalf("reference_url=%q, want substring %q", rawURL, tc.wantHas)
			}
			if got := parsedURL.Query().Get("index"); got != tc.wantIndex {
				t.Fatalf("reference_url index=%q, want %q (url=%q)", got, tc.wantIndex, rawURL)
			}
			if got := parsedURL.Query().Get("cluster"); got != tc.wantCluster {
				t.Fatalf("reference_url cluster=%q, want %q (url=%q)", got, tc.wantCluster, rawURL)
			}
		})
	}
}
