package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestGetRelatedLogs(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/logs/related" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"before":[{"stream":{"service.name":"checkout"},"values":[["10","before"]]}],"after":[{"stream":{"service.name":"checkout"},"values":[["12","after"]]}],"stats":{"partial":true,"before_failed_chunks":1,"errors":["one chunk failed"]}}`))
	}))
	defer srv.Close()

	c := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		Region:       "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	})
	out, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{
		TimestampNS: "11", Service: "checkout", ResourceFilters: map[string]string{"host.name": "node-1"},
		AttributeFilters: map[string]string{"level": "error"}, Before: 3, After: 4, MaxWindowSeconds: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["region"] != "us-east-1" || got["timestamp_ns"] != "11" || got["mode"] != "scope" {
		t.Fatalf("request = %+v", got)
	}
	scope, ok := got["scope"].(map[string]any)
	resources, resourcesOK := scope["resource_filters"].(map[string]any)
	attributes, attributesOK := scope["attribute_filters"].(map[string]any)
	if !ok || scope["service"] != "checkout" || !resourcesOK || resources["host.name"] != "node-1" || !attributesOK || attributes["level"] != "error" {
		t.Fatalf("request scope = %#v", got["scope"])
	}
	if _, ok := got["service"]; ok {
		t.Fatalf("request has flat service: %+v", got)
	}
	if len(out.Before) != 1 || len(out.After) != 1 || !out.Stats.Partial || out.Stats.BeforeFailedChunks != 1 {
		t.Fatalf("response = %+v", out)
	}
}

func TestGetRelatedLogsTraceModeIncludesFallbackScope(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte(`{"before":[],"after":[],"stats":{}}`))
	}))
	defer srv.Close()
	c := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL: srv.URL, Region: "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	})

	_, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{
		TimestampNS: "11", TraceID: "trace", Service: "checkout", FallbackToService: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["mode"] != "trace_id" || got["trace_id"] != "trace" {
		t.Fatalf("request = %#v", got)
	}
	scope, ok := got["scope"].(map[string]any)
	if !ok || scope["service"] != "checkout" {
		t.Fatalf("request scope = %#v", got["scope"])
	}
}

func TestGetRelatedLogsRequiresResponseBody(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "valid JSON", body: `{"before":[],"after":[],"stats":{}}`},
		{name: "missing before", body: `{"after":[],"stats":{}}`, wantErr: true},
		{name: "null before", body: `{"before":null,"after":[],"stats":{}}`, wantErr: true},
		{name: "missing after", body: `{"before":[],"stats":{}}`, wantErr: true},
		{name: "null after", body: `{"before":[],"after":null,"stats":{}}`, wantErr: true},
		{name: "missing stats", body: `{"before":[],"after":[]}`, wantErr: true},
		{name: "null stats", body: `{"before":[],"after":[],"stats":null}`, wantErr: true},
		{name: "empty object", body: `{}`, wantErr: true},
		{name: "empty", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			c := last9api.NewClient(srv.Client(), models.Config{
				APIBaseURL: srv.URL, Region: "us-east-1",
				TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
			})

			_, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{TimestampNS: "1"})
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestGetRelatedLogsMapsUnavailableEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"secret":"must not leak"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	c := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL: srv.URL, Region: "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	})

	_, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{TimestampNS: "1"})
	if err == nil || !strings.Contains(err.Error(), "not available on this backend") {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaked upstream body: %v", err)
	}
}

func TestGetRelatedLogsSanitizesUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"secret":"must not leak"}`, http.StatusInternalServerError)
	}))
	defer srv.Close()
	c := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL: srv.URL, Region: "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	})

	_, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{TimestampNS: "1"})
	if err == nil || !strings.Contains(err.Error(), "related logs") {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error leaked upstream body: %v", err)
	}
}
