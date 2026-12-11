package logs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetLogsHandler_ResolvesDeepLinkWhileFetching(t *testing.T) {
	resolverStarted := make(chan struct{})
	var resolverOnce sync.Once
	var resolverStartedDuringFetch atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			select {
			case <-resolverStarted:
				resolverStartedDuringFetch.Store(true)
			case <-time.After(100 * time.Millisecond):
			}
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
		case "/logs_settings/physical_indexes":
			resolverOnce.Do(func() { close(resolverStarted) })
			_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	result, _, err := NewGetLogsHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery:    []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
		LookbackMinutes: 5,
		Index:           "physical_index:payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if !resolverStartedDuringFetch.Load() {
		t.Fatal("deep-link index resolution started only after the log fetch completed")
	}
	if referenceURL(t, result) == "" {
		t.Fatal("resolved deep link missing from result metadata")
	}
}

func TestLogToolsResolveRehydrationIndexIDToBlockName(t *testing.T) {
	const (
		rehydrationID = "8a9bb2d1-3f68-4a52-a174-cf3f5c58764d"
		blockName     = "archive-prod"
	)
	pipeline := []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
	}}

	tests := []struct {
		name string
		call func(*http.Client, models.Config, string) error
	}{
		{
			name: "get_logs",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
					LogjsonQuery: pipeline, LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
		{
			name: "get_service_logs",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetServiceLogsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
					ServiceName: "api", LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
		{
			name: "get_log_attributes",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogAttributesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
					LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
		{
			name: "get_log_attributes_for_pipeline",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogAttributesForPipelineHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
					Pipeline: pipeline, LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
	}

	for _, tt := range tests {
		for _, input := range []string{rehydrationID, blockName} {
			t.Run(tt.name+"/"+input, func(t *testing.T) {
				var queryCount atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/logs_settings/rehydration":
						_, _ = w.Write([]byte(`{"properties":[{"id":"` + rehydrationID + `","block_name":"` + blockName + `"}]}`))
					case constants.EndpointLogsQueryRange:
						queryCount.Add(1)
						if got := r.URL.Query().Get("index"); got != "rehydration_index:"+blockName {
							t.Errorf("query index = %q, want rehydration block name", got)
						}
						_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[{"stream":{"severity":"ERROR"},"values":[["1741500000000000000","matched row"]]}]}}`))
					case "/logs/api/v1/labels":
						queryCount.Add(1)
						if got := r.URL.Query().Get("index"); got != "rehydration_index:"+blockName {
							t.Errorf("query index = %q, want rehydration block name", got)
						}
						_, _ = w.Write([]byte(`{"status":"success","data":["service"]}`))
					case "/logs/api/v2/series/json":
						queryCount.Add(1)
						if got := r.URL.Query().Get("index"); got != "rehydration_index:"+blockName {
							t.Errorf("query index = %q, want rehydration block name", got)
						}
						_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"api"}]}`))
					default:
						t.Errorf("unexpected path %s", r.URL.Path)
						http.Error(w, "unexpected path", http.StatusNotFound)
					}
				}))
				t.Cleanup(server.Close)

				if err := tt.call(server.Client(), testLogsConfig(server.URL), "rehydration_index:"+input); err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
				if queryCount.Load() == 0 {
					t.Fatal("handler made no scoped log query")
				}
			})
		}
	}
}

func TestLogAttributeToolsResolveRehydrationIndexInRequestedRegion(t *testing.T) {
	const (
		configuredRegion = "us-east-1"
		requestedRegion  = "eu-west-1"
		rehydrationID    = "8a9bb2d1-3f68-4a52-a174-cf3f5c58764d"
		blockName        = "archive-eu"
	)
	pipeline := []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
	}}
	tests := []struct {
		name string
		call func(*http.Client, models.Config, string) error
	}{
		{
			name: "get_log_attributes",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogAttributesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
					LookbackMinutes: 5, Region: requestedRegion, Index: index,
				})
				return err
			},
		},
		{
			name: "get_log_attributes_for_pipeline",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogAttributesForPipelineHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
					Pipeline: pipeline, LookbackMinutes: 5, Region: requestedRegion, Index: index,
				})
				return err
			},
		},
	}

	for _, tt := range tests {
		for _, input := range []string{rehydrationID, blockName} {
			t.Run(tt.name+"/"+input, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if got := r.URL.Query().Get("region"); got != requestedRegion {
						t.Errorf("request region = %q, want %q", got, requestedRegion)
					}
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/logs_settings/rehydration":
						_, _ = w.Write([]byte(`{"properties":[{"id":"` + rehydrationID + `","block_name":"` + blockName + `"}]}`))
					case "/logs/api/v1/labels":
						_, _ = w.Write([]byte(`{"status":"success","data":["service"]}`))
					case "/logs/api/v2/series/json":
						_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"api"}]}`))
					case constants.EndpointLogsQueryRange:
						_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
					default:
						t.Errorf("unexpected path %s", r.URL.Path)
						http.Error(w, "unexpected path", http.StatusNotFound)
					}
				}))
				t.Cleanup(server.Close)

				cfg := testLogsConfig(server.URL)
				cfg.Region = configuredRegion
				if err := tt.call(server.Client(), cfg, "rehydration_index:"+input); err != nil {
					t.Fatalf("handler returned error: %v", err)
				}
			})
		}
	}
}

func TestGetLogsHandler_ForwardsIndexAndBuildsResolvedDeepLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("index"); got != "physical_index:payments" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{
			{
				"type": "filter",
				"query": map[string]interface{}{
					"$eq": []interface{}{"ServiceName", "api"},
				},
			},
		},
		LookbackMinutes: 5,
		Index:           "physical_index:payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if got := referenceURL(t, result); got == "" {
		t.Fatal("expected reference_url in result meta")
	} else if parsed := parseRelativeURL(t, got); parsed.Query().Get("index") != "physical:idx-123" {
		t.Fatalf("expected dashboard index physical:idx-123, got %q", parsed.Query().Get("index"))
	}
}

func TestGetLogsHandler_ForwardsLimitWhenProvided(t *testing.T) {
	tests := []struct {
		name          string
		limit         int
		expectedLimit string
	}{
		{
			name:          "forwards explicit limit",
			limit:         25,
			expectedLimit: "25",
		},
		{
			name:          "uses configured max when unset",
			limit:         0,
			expectedLimit: "5000",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != constants.EndpointLogsQueryRange {
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
				if got := r.URL.Query().Get("limit"); got != tt.expectedLimit {
					t.Fatalf("expected limit %q, got %q", tt.expectedLimit, got)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
			}))
			defer server.Close()

			handler := NewGetLogsHandler(server.Client(), testLogsConfig(server.URL))
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery: []map[string]interface{}{
					{
						"type": "filter",
						"query": map[string]interface{}{
							"$eq": []interface{}{"ServiceName", "api"},
						},
					},
				},
				LookbackMinutes: 5,
				Limit:           tt.limit,
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
		})
	}
}

func TestGetLogsHandler_OmitsSourceLinkWhenIndexCannotBeResolved(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("index"); got != "physical_index:missing" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[]}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{
			{
				"type": "filter",
				"query": map[string]interface{}{
					"$contains": []interface{}{"Body", "timeout"},
				},
			},
		},
		LookbackMinutes: 5,
		Index:           "physical_index:missing",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if got := referenceURL(t, result); got != "" {
		t.Fatalf("expected no reference_url when index resolution fails, got %q", got)
	}
}

func TestGetLogAttributesHandler_ForwardsIndex(t *testing.T) {
	tests := []struct {
		name            string
		lookbackMinutes int
		expectedPath    string
		response        string
	}{
		{
			name:            "labels api for longer lookbacks",
			lookbackMinutes: 30,
			expectedPath:    "/logs/api/v1/labels",
			response:        `{"status":"success","data":["service","severity"]}`,
		},
		{
			name:            "labels api for short lookbacks",
			lookbackMinutes: 15,
			expectedPath:    "/logs/api/v1/labels",
			response:        `{"status":"success","data":["service","severity"]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/logs_settings/rehydration" {
					_, _ = w.Write([]byte(`{"properties":[{"id":"rehyd-1","block_name":"block-a"}]}`))
					return
				}
				if r.URL.Path != tt.expectedPath {
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
				if got := r.URL.Query().Get("index"); got != "rehydration_index:block-a" {
					t.Fatalf("unexpected index %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			handler := NewGetLogAttributesHandler(server.Client(), testLogsConfig(server.URL))
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
				LookbackMinutes: tt.lookbackMinutes,
				Index:           "rehydration_index:block-a",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
		})
	}
}

func TestGetServiceLogsHandler_ExplicitIndexOverridesFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("index"); got != "physical_index:payments" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			if got := r.URL.Query().Get("index_type"); got != "" {
				t.Fatalf("expected logs query index_type to be omitted, got %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(serviceLogsAPIResponse("timeout while calling db")))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
		case constants.EndpointPromQueryInstant:
			t.Fatal("did not expect fallback physical index lookup when index is explicitly provided")
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "api",
		LookbackMinutes: 5,
		Index:           "physical_index:payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != "physical:idx-123" {
		t.Fatalf("expected dashboard index physical:idx-123, got %q", parsed.Query().Get("index"))
	}
}

func TestGetServiceLogsHandler_OmitsSourceLinkWhenIndexCannotBeResolved(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(serviceLogsAPIResponse("timeout while calling db")))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[]}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "api",
		LookbackMinutes: 5,
		Index:           "physical_index:missing",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if got := referenceURL(t, result); got != "" {
		t.Fatalf("expected no reference_url when index resolution fails, got %q", got)
	}
}

func TestGetServiceLogsHandler_OmitsIndexWhenNotProvided(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("index"); got != "" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(serviceLogsAPIResponse("no-index path worked")))
		case constants.EndpointPromQueryInstant:
			t.Fatal("did not expect fallback physical index lookup when index is omitted")
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "api",
		LookbackMinutes: 5,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if got := parseRelativeURL(t, referenceURL(t, result)).Query().Get("index"); got != "" {
		t.Fatalf("expected dashboard index to be omitted, got %q", got)
	}
}

func TestGetServiceLogsHandler_ForwardsLargeLimitWhenProvided(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("limit"); got != "2500" {
				t.Fatalf("expected limit %q, got %q", "2500", got)
			}
			if got := r.URL.Query().Get("index"); got != "physical_index:payments" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(serviceLogsAPIResponse("large limit forwarded")))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "api",
		LookbackMinutes: 5,
		Limit:           2500,
		Index:           "physical_index:payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
}

func TestGetServiceLogsHandler_UsesFrontendParityFilters(t *testing.T) {
	expectedQuery := buildServiceLogsQuery(
		"l9alert-demo",
		[]string{"error", "fatal", "critical"},
		nil,
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogsQueryRange:
			if got := r.URL.Query().Get("limit"); got == "" || got == "0" {
				t.Fatalf("expected a positive chunk limit, got %q", got)
			}
			if got := r.URL.Query().Get("index"); got != "physical_index:payments" {
				t.Fatalf("unexpected logs query index %q", got)
			}
			if got := r.URL.Query().Get("index_type"); got != "" {
				t.Fatalf("expected logs query index_type to be omitted, got %q", got)
			}

			var body struct {
				Pipeline []map[string]interface{} `json:"pipeline"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("failed to decode request body: %v", err)
			}
			if !reflect.DeepEqual(body.Pipeline, expectedQuery) {
				gotJSON, _ := json.Marshal(body.Pipeline)
				wantJSON, _ := json.Marshal(expectedQuery)
				t.Fatalf("unexpected service logs pipeline\nwant: %s\ngot:  %s", wantJSON, gotJSON)
			}

			rawBody, _ := json.Marshal(body.Pipeline)
			if strings.Contains(string(rawBody), "$regex") || strings.Contains(string(rawBody), "(?i)") {
				t.Fatalf("expected frontend-parity operators without regex flags, got %s", rawBody)
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(serviceLogsAPIResponse("severity filters matched")))
		case "/logs_settings/physical_indexes":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"properties":[{"id":"idx-123","name":"payments"}]}`))
		default:
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "l9alert-demo",
		StartTimeISO:    "2026-03-31T07:16:38.000Z",
		EndTimeISO:      "2026-04-01T07:16:38.907Z",
		Limit:           100,
		SeverityFilters: []string{"error", "fatal", "critical"},
		Index:           "physical_index:payments",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
}

func TestGetServiceLogsHandler_AppliesEnvFilterToFetchAndDeepLink(t *testing.T) {
	expectedQuery := addServiceLogsEnvFilter(
		buildServiceLogsQuery("api", []string{"error"}, []string{"timeout"}),
		"production",
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != constants.EndpointLogsQueryRange {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}

		var body struct {
			Pipeline []map[string]interface{} `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		if !reflect.DeepEqual(body.Pipeline, expectedQuery) {
			gotJSON, _ := json.Marshal(body.Pipeline)
			wantJSON, _ := json.Marshal(expectedQuery)
			t.Fatalf("unexpected service logs pipeline\nwant: %s\ngot:  %s", wantJSON, gotJSON)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(serviceLogsAPIResponse("env filter matched")))
	}))
	defer server.Close()

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "api",
		LookbackMinutes: 5,
		SeverityFilters: []string{"error"},
		BodyFilters:     []string{"timeout"},
		Env:             "production",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	rawPipeline := parseRelativeURL(t, referenceURL(t, result)).Query().Get("pipeline")
	if rawPipeline == "" {
		t.Fatal("expected dashboard pipeline in reference_url")
	}

	var dashboardPipeline []map[string]interface{}
	if err := json.Unmarshal([]byte(rawPipeline), &dashboardPipeline); err != nil {
		t.Fatalf("failed to decode dashboard pipeline %q: %v", rawPipeline, err)
	}
	if !reflect.DeepEqual(dashboardPipeline, expectedQuery) {
		gotJSON, _ := json.Marshal(dashboardPipeline)
		wantJSON, _ := json.Marshal(expectedQuery)
		t.Fatalf("unexpected dashboard pipeline\nwant: %s\ngot:  %s", wantJSON, gotJSON)
	}
}

func testLogsConfig(apiBaseURL string) models.Config {
	return models.Config{
		APIBaseURL: apiBaseURL,
		Region:     "us-east-1",
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func referenceURL(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()

	if result.Meta == nil {
		return ""
	}

	raw, ok := result.Meta["reference_url"]
	if !ok || raw == nil {
		return ""
	}

	value, ok := raw.(string)
	if !ok {
		t.Fatalf("reference_url has unexpected type %T", raw)
	}

	return value
}

func parseRelativeURL(t *testing.T, raw string) *url.URL {
	t.Helper()

	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("failed to parse url %q: %v", raw, err)
	}

	return parsed
}

func serviceLogsAPIResponse(message string) string {
	return `{"data":{"result":[{"stream":{"severity":"ERROR"},"values":[["1741500000000000000","` + strings.ReplaceAll(message, `"`, `\"`) + `"]]}]}}`
}
