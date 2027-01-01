package logs

import (
	"context"
	"encoding/json"
	"errors"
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
	"last9-mcp/internal/logindex"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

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
		{
			name: "get_log_patterns",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetLogPatternsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
					LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "api", LookbackMinutes: 5, Index: index},
				})
				return err
			},
		},
		{
			name: "get_emerging_log_patterns",
			call: func(client *http.Client, cfg models.Config, index string) error {
				_, _, err := NewGetEmergingLogPatternsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetEmergingLogPatternsArgs{
					LogPatternScopeArgs: LogPatternScopeArgs{ServiceName: "api", LookbackMinutes: 5, Index: index},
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
			name:          "forwards explicit limit plus one probe row",
			limit:         25,
			expectedLimit: "26",
		},
		{
			name:          "uses configured max plus one probe row when unset",
			limit:         0,
			expectedLimit: "5001",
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
			if got := r.URL.Query().Get("limit"); got != "2501" {
				t.Fatalf("expected limit %q (2500 plus one probe row), got %q", "2501", got)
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

func TestLogTools_ResolveRehydrationUUID(t *testing.T) {
	const (
		rehydUUID     = "11111111-2222-3333-4444-555555555555"
		rehydBlock    = "oct_rehyd"
		wantQueryIdx  = "rehydration_index:" + rehydBlock
		wantDashIdx   = "rehydration:" + rehydUUID
		rehydSettings = `{"properties":[{"id":"` + rehydUUID + `","block_name":"` + rehydBlock + `","status":"success"}]}`
	)

	for _, inputIndex := range []string{"rehydration_index:" + rehydUUID, "rehydration:" + rehydUUID} {
		t.Run("get_logs_chunked/"+inputIndex, func(t *testing.T) {
			var settingsCalls, queryCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogsQueryRange:
					queryCalls.Add(1)
					if got := r.URL.Query().Get("index"); got != wantQueryIdx {
						t.Errorf("index = %q, want %q", got, wantQueryIdx)
					}
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("query region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			cfg := testLogsConfig(server.URL)
			cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1", ClusterID: "cluster-eu"}}
			result, _, err := NewGetLogsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery:    []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
				LookbackMinutes: 5,
				Index:           inputIndex,
				Region:          "eu-west-1",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || queryCalls.Load() != 1 {
				t.Fatalf("calls settings=%d query=%d, want 1 and 1", settingsCalls.Load(), queryCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})

		t.Run("get_logs_search_api/"+inputIndex, func(t *testing.T) {
			var settingsCalls, queryCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogSearch:
					queryCalls.Add(1)
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode search body: %v", err)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
					if got, _ := body["index"].(string); got != wantQueryIdx {
						t.Errorf("search body index = %q, want %q", got, wantQueryIdx)
					}
					if got, _ := body["region"].(string); got != "eu-west-1" {
						t.Errorf("search body region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[]}}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			cfg := testLogsConfig(server.URL)
			cfg.UseLogSearchAPI = true
			cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1", ClusterID: "cluster-eu"}}
			result, _, err := NewGetLogsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
				LogjsonQuery:    []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
				LookbackMinutes: 5,
				Index:           inputIndex,
				Region:          "eu-west-1",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || queryCalls.Load() != 1 {
				t.Fatalf("calls settings=%d query=%d, want 1 and 1", settingsCalls.Load(), queryCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})

		t.Run("get_service_logs/"+inputIndex, func(t *testing.T) {
			var settingsCalls, queryCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogsQueryRange:
					queryCalls.Add(1)
					if got := r.URL.Query().Get("index"); got != wantQueryIdx {
						t.Errorf("index = %q, want %q", got, wantQueryIdx)
					}
					_, _ = w.Write([]byte(serviceLogsAPIResponse("rehydrated line")))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			result, _, err := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:     "api",
				LookbackMinutes: 5,
				Index:           inputIndex,
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || queryCalls.Load() != 1 {
				t.Fatalf("calls settings=%d query=%d, want 1 and 1", settingsCalls.Load(), queryCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})

		t.Run("get_log_attributes/"+inputIndex, func(t *testing.T) {
			var settingsCalls, labelsCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(rehydSettings))
				case "/logs/api/v1/labels":
					labelsCalls.Add(1)
					if got := r.URL.Query().Get("index"); got != wantQueryIdx {
						t.Errorf("index = %q, want %q", got, wantQueryIdx)
					}
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("labels region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(`{"status":"success","data":["ServiceName","severity"]}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			result, _, err := NewGetLogAttributesHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
				LookbackMinutes: 15,
				Index:           inputIndex,
				Region:          "eu-west-1",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || labelsCalls.Load() != 1 {
				t.Fatalf("calls settings=%d labels=%d, want 1 and 1", settingsCalls.Load(), labelsCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})

		t.Run("get_log_attributes_for_pipeline/"+inputIndex, func(t *testing.T) {
			var settingsCalls, seriesCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogsSeries:
					seriesCalls.Add(1)
					if got := r.URL.Query().Get("index"); got != wantQueryIdx {
						t.Errorf("index = %q, want %q", got, wantQueryIdx)
					}
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("series region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(`{"status":"success","data":[{"ServiceName":"api"}]}`))
				case constants.EndpointLogsQueryRange:
					if got := r.URL.Query().Get("index"); got != wantQueryIdx {
						t.Errorf("sample index = %q, want %q", got, wantQueryIdx)
					}
					_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			_, _, err := NewGetLogAttributesForPipelineHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
				Pipeline:        []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
				LookbackMinutes: 15,
				Index:           inputIndex,
				Region:          "eu-west-1",
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || seriesCalls.Load() != 1 {
				t.Fatalf("calls settings=%d series=%d, want 1 and 1", settingsCalls.Load(), seriesCalls.Load())
			}
		})

		t.Run("get_log_patterns/"+inputIndex, func(t *testing.T) {
			var settingsCalls, searchCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					if got := r.URL.Query().Get("region"); got != "eu-west-1" {
						t.Errorf("region = %q, want eu-west-1", got)
					}
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogSearch:
					searchCalls.Add(1)
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode search body: %v", err)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
					if got, _ := body["index"].(string); got != wantQueryIdx {
						t.Errorf("search body index = %q, want %q", got, wantQueryIdx)
					}
					_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[]}}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			cfg := apiModeCfg(server.URL)
			cfg.OrgSlug = "last9"
			cfg.Datasources = []models.DatasourceInfo{{Name: "eu-ds", Region: "eu-west-1", ClusterID: "cluster-eu"}}
			result, _, err := NewGetLogPatternsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
				LogPatternScopeArgs: LogPatternScopeArgs{
					ServiceName:  "api",
					StartTimeISO: patternWindowStartISO,
					EndTimeISO:   patternWindowEndISO,
					Index:        inputIndex,
					Region:       "eu-west-1",
				},
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || searchCalls.Load() != 1 {
				t.Fatalf("calls settings=%d search=%d, want 1 and 1", settingsCalls.Load(), searchCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})

		t.Run("get_emerging_log_patterns/"+inputIndex, func(t *testing.T) {
			var settingsCalls, searchCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/logs_settings/rehydration":
					settingsCalls.Add(1)
					_, _ = w.Write([]byte(rehydSettings))
				case constants.EndpointLogSearch:
					searchCalls.Add(1)
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode search body: %v", err)
						http.Error(w, "bad body", http.StatusBadRequest)
						return
					}
					if got, _ := body["index"].(string); got != wantQueryIdx {
						t.Errorf("search body index = %q, want %q", got, wantQueryIdx)
					}
					_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[]}}}`))
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
				}
			}))
			defer server.Close()

			cfg := apiModeCfg(server.URL)
			cfg.OrgSlug = "last9"
			result, _, err := NewGetEmergingLogPatternsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetEmergingLogPatternsArgs{
				LogPatternScopeArgs: LogPatternScopeArgs{
					ServiceName:  "api",
					StartTimeISO: patternWindowStartISO,
					EndTimeISO:   patternWindowEndISO,
					Index:        inputIndex,
				},
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if settingsCalls.Load() != 1 || searchCalls.Load() != 2 {
				t.Fatalf("calls settings=%d search=%d, want 1 and 2", settingsCalls.Load(), searchCalls.Load())
			}
			if parsed := parseRelativeURL(t, referenceURL(t, result)); parsed.Query().Get("index") != wantDashIdx {
				t.Fatalf("dashboard index = %q, want %q", parsed.Query().Get("index"), wantDashIdx)
			}
		})
	}
}

func TestGetServiceLogsHandler_RejectsInvalidHTTPStatusBeforeIndexLookup(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer server.Close()

	_, _, err := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:    "api",
		HTTPStatusCode: "not-a-code",
		Index:          "rehydration_index:11111111-2222-3333-4444-555555555555",
	})
	if err == nil {
		t.Fatal("expected error for invalid http_status_code")
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests, got %d", calls.Load())
	}
}

func TestLogTools_FailFastOnUnresolvableRehydrationUUID(t *testing.T) {
	const missingUUID = "11111111-2222-3333-4444-555555555555"

	cases := []struct {
		name     string
		response string
		wantErr  string
	}{
		{
			name:     "unknown UUID",
			response: `{"properties":[]}`,
			wantErr:  "not found in region",
		},
		{
			name:     "expired UUID",
			response: `{"properties":[{"id":"` + missingUUID + `","block_name":"oct_rehyd","status":"expired"}]}`,
			wantErr:  "status: expired",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var settingsCalls, logQueryCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/logs_settings/rehydration" {
					settingsCalls.Add(1)
					_, _ = w.Write([]byte(tc.response))
					return
				}
				logQueryCalls.Add(1)
				t.Errorf("unexpected log query path %s", r.URL.Path)
				http.Error(w, "unexpected log query", http.StatusInternalServerError)
			}))
			defer server.Close()

			cfg := apiModeCfg(server.URL)
			idx := "rehydration_index:" + missingUUID

			callers := map[string]func() error{
				"get_logs": func() error {
					_, _, err := NewGetLogsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogsArgs{
						LogjsonQuery:    []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
						LookbackMinutes: 5,
						Index:           idx,
					})
					return err
				},
				"get_service_logs": func() error {
					_, _, err := NewGetServiceLogsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
						ServiceName:     "api",
						LookbackMinutes: 5,
						Index:           idx,
					})
					return err
				},
				"get_log_attributes": func() error {
					_, _, err := NewGetLogAttributesHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
						LookbackMinutes: 15,
						Index:           idx,
					})
					return err
				},
				"get_log_attributes_for_pipeline": func() error {
					_, _, err := NewGetLogAttributesForPipelineHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
						Pipeline:        []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}},
						LookbackMinutes: 15,
						Index:           idx,
					})
					return err
				},
				"get_log_patterns": func() error {
					_, _, err := NewGetLogPatternsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogPatternsArgs{
						LogPatternScopeArgs: LogPatternScopeArgs{
							ServiceName:  "api",
							StartTimeISO: patternWindowStartISO,
							EndTimeISO:   patternWindowEndISO,
							Index:        idx,
						},
					})
					return err
				},
				"get_emerging_log_patterns": func() error {
					_, _, err := NewGetEmergingLogPatternsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetEmergingLogPatternsArgs{
						LogPatternScopeArgs: LogPatternScopeArgs{
							ServiceName:  "api",
							StartTimeISO: patternWindowStartISO,
							EndTimeISO:   patternWindowEndISO,
							Index:        idx,
						},
					})
					return err
				},
			}

			for toolName, call := range callers {
				t.Run(toolName, func(t *testing.T) {
					logindex.ResetCache()
					beforeSettings := settingsCalls.Load()
					err := call()
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
						t.Fatalf("%s error = %v, want substring %q", toolName, err, tc.wantErr)
					}
					if settingsCalls.Load() != beforeSettings+1 {
						t.Fatalf("%s made %d settings calls, want 1", toolName, settingsCalls.Load()-beforeSettings)
					}
					if logQueryCalls.Load() != 0 {
						t.Fatalf("%s made %d log query calls after failing index resolution", toolName, logQueryCalls.Load())
					}
				})
			}
		})
	}
}

func TestLogAttributeToolsNameRequestedIndexInUpstreamErrors(t *testing.T) {
	const index = "physical_index:mcp-missing"
	pipeline := []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
	}}
	tests := []struct {
		name string
		call func(*http.Client, models.Config) error
	}{
		{
			name: "get_log_attributes",
			call: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewGetLogAttributesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
					LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
		{
			name: "get_log_attributes_for_pipeline",
			call: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewGetLogAttributesForPipelineHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
					Pipeline: pipeline, LookbackMinutes: 5, Index: index,
				})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logindex.ResetCache()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/logs/api/") {
					if got := r.URL.Query().Get("index"); got != index {
						t.Errorf("request %s index = %q, want %q", r.URL.Path, got, index)
					}
				}
				http.Error(w, `{"detail":"internal error"}`, http.StatusInternalServerError)
			}))
			t.Cleanup(server.Close)

			err := tt.call(server.Client(), testLogsConfig(server.URL))
			if err == nil {
				t.Fatal("handler returned nil error for an upstream 500")
			}
			if !strings.Contains(err.Error(), `"`+index+`"`) {
				t.Fatalf("error does not name the requested index %q: %v", index, err)
			}
			var upstreamErr *utils.UpstreamHTTPError
			if !errors.As(err, &upstreamErr) || upstreamErr.StatusCode != http.StatusInternalServerError {
				t.Fatalf("error does not wrap the upstream 500: %v", err)
			}
		})
	}
}

func TestLogAttributeToolsVerifyNamedIndexOnUpstreamFailure(t *testing.T) {
	pipeline := []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
	}}

	cases := []struct {
		name           string
		index          string
		physResp       string
		rehydResp      string
		queryStatus    int
		queryBody      string
		wantSystemErr  bool
		wantContain    []string
		wantNotContain []string
	}{
		{
			name:           "missing physical index replaces 500 outage text",
			index:          "physical_index:wrong-name",
			physResp:       `{"properties":[{"id":"idx-1","name":"right-name"}]}`,
			wantSystemErr:  false,
			wantContain:    []string{`physical index "wrong-name" not found in region "us-east-1"`, "do not query another index without their authorization"},
			wantNotContain: []string{"temporarily unavailable", "HTTP 500"},
		},
		{
			name:          "existing physical index preserves 500 system error",
			index:         "physical_index:right-name",
			physResp:      `{"properties":[{"id":"idx-1","name":"right-name"}]}`,
			wantSystemErr: true,
			wantContain:   []string{"HTTP 500", `"physical_index:right-name"`},
		},
		{
			name:           "expired rehydration block replaces 500 outage text",
			index:          "rehydration_index:old-block",
			rehydResp:      `{"properties":[{"id":"r-1","block_name":"old-block","status":"expired"}]}`,
			wantSystemErr:  false,
			wantContain:    []string{`rehydration index "old-block" is not queryable (status: expired)`, "do not query another index without their authorization"},
			wantNotContain: []string{"temporarily unavailable", "HTTP 500"},
		},
		{
			name:           "missing physical index replaces 400 parse error",
			index:          "physical_index:wrong-name",
			physResp:       `{"properties":[{"id":"idx-1","name":"right-name"}]}`,
			queryStatus:    http.StatusBadRequest,
			queryBody:      `{"detail":"parse error: invalid JSON pipeline"}`,
			wantContain:    []string{`physical index "wrong-name" not found in region "us-east-1"`, "do not query another index without their authorization"},
			wantNotContain: []string{"invalid JSON pipeline", "HTTP 400"},
		},
		{
			name:        "existing physical index preserves 400 parse error",
			index:       "physical_index:right-name",
			physResp:    `{"properties":[{"id":"idx-1","name":"right-name"}]}`,
			queryStatus: http.StatusBadRequest,
			queryBody:   `{"detail":"parse error: invalid JSON pipeline"}`,
			wantContain: []string{"HTTP 400", "invalid JSON pipeline", `"physical_index:right-name"`},
		},
	}

	callers := map[string]func(*http.Client, models.Config, string) error{
		"get_log_attributes": func(client *http.Client, cfg models.Config, index string) error {
			_, _, err := NewGetLogAttributesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
				LookbackMinutes: 5, Index: index,
			})
			return err
		},
		"get_log_attributes_for_pipeline": func(client *http.Client, cfg models.Config, index string) error {
			_, _, err := NewGetLogAttributesForPipelineHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesForPipelineArgs{
				Pipeline: pipeline, LookbackMinutes: 5, Index: index,
			})
			return err
		},
	}

	for _, tc := range cases {
		for toolName, call := range callers {
			t.Run(tc.name+"/"+toolName, func(t *testing.T) {
				logindex.ResetCache()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/logs_settings/physical_indexes":
						_, _ = w.Write([]byte(tc.physResp))
					case "/logs_settings/rehydration":
						_, _ = w.Write([]byte(tc.rehydResp))
					default:
						if tc.queryStatus != 0 {
							http.Error(w, tc.queryBody, tc.queryStatus)
							return
						}
						http.Error(w, `{"error":"internal error"}`, http.StatusInternalServerError)
					}
				}))
				defer srv.Close()

				err := call(srv.Client(), testLogsConfig(srv.URL), tc.index)
				if err == nil {
					t.Fatal("expected non-nil error")
				}
				if got := utils.IsSystemError(err); got != tc.wantSystemErr {
					t.Fatalf("IsSystemError = %v, want %v (err=%v)", got, tc.wantSystemErr, err)
				}
				for _, want := range tc.wantContain {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q missing %q", err.Error(), want)
					}
				}
				for _, forbid := range tc.wantNotContain {
					if strings.Contains(err.Error(), forbid) {
						t.Errorf("error %q must not contain %q", err.Error(), forbid)
					}
				}
			})
		}
	}
}
