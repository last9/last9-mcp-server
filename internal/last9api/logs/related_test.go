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
	var got relatedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/logs/related" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"before":[{"timestamp_ns":"10","body":"before"}],"after":[{"timestamp_ns":"12","body":"after"}],"partial":true,"before_failed_chunks":1,"errors":["one chunk failed"]}`))
	}))
	defer srv.Close()

	c := last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		Region:       "us-east-1",
		TokenManager: &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	})
	out, err := GetRelatedLogs(context.Background(), c, GetRelatedLogsInput{
		TimestampNS: "11", Service: "checkout", Before: 3, After: 4, MaxWindowSeconds: 300,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Region != "us-east-1" || got.TimestampNS != "11" || got.Service != "checkout" {
		t.Fatalf("request = %+v", got)
	}
	if len(out.Before) != 1 || len(out.After) != 1 || !out.Partial || out.BeforeFailedChunks != 1 {
		t.Fatalf("response = %+v", out)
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
