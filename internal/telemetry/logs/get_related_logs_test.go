package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetRelatedLogsValidationDoesNotCallUpstream(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	handler := NewGetRelatedLogsHandler(srv.Client(), relatedLogsTestConfig(srv.URL))

	tests := []struct {
		name string
		args GetRelatedLogsArgs
		want string
	}{
		{"missing timestamp", GetRelatedLogsArgs{Service: "api"}, "exactly one"},
		{"two timestamps", GetRelatedLogsArgs{TimestampNS: "1", TimestampISO: "2026-01-02T03:04:05Z", Service: "api"}, "exactly one"},
		{"invalid nanoseconds", GetRelatedLogsArgs{TimestampNS: "1.2", Service: "api"}, "timestamp_ns"},
		{"invalid ISO", GetRelatedLogsArgs{TimestampISO: "yesterday", Service: "api"}, "timestamp_iso"},
		{"no scope", GetRelatedLogsArgs{TimestampNS: "1"}, "scope"},
		{"negative before", GetRelatedLogsArgs{TimestampNS: "1", Service: "api", Before: relatedIntPtr(-1)}, "before"},
		{"both zero", GetRelatedLogsArgs{TimestampNS: "1", Service: "api", Before: relatedIntPtr(0), After: relatedIntPtr(0)}, "both"},
		{"short window", GetRelatedLogsArgs{TimestampNS: "1", Service: "api", MaxWindowSeconds: relatedIntPtr(59)}, "max_window_seconds"},
		{"bad index", GetRelatedLogsArgs{TimestampNS: "1", Service: "api", Index: "physical:logs"}, "index"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := handler(context.Background(), nil, tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want %q", err, tt.want)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls.Load())
	}
}

func TestGetRelatedLogsConvertsTimestampAndPreservesCompleteness(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		_, _ = w.Write([]byte(`{"before":[{"timestamp_ns":"2"},{"timestamp_ns":"1"}],"after":[{"timestamp_ns":"4"},{"timestamp_ns":"3"}],"partial":true,"after_window_exhausted":true,"after_failed_chunks":2,"fell_back_to_service":true,"errors":["partial read"]}`))
	}))
	defer srv.Close()
	handler := NewGetRelatedLogsHandler(srv.Client(), relatedLogsTestConfig(srv.URL))

	result, _, err := handler(context.Background(), nil, GetRelatedLogsArgs{
		TimestampISO: "2026-01-02T03:04:05.000000006Z", TraceID: "abc", Service: "api",
		FallbackToService: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if body["timestamp_ns"] != "1767323045000000006" || body["before"] != float64(20) || body["max_window_seconds"] != float64(3600) {
		t.Fatalf("request = %#v", body)
	}
	var out struct {
		Before            []map[string]any `json:"before"`
		After             []map[string]any `json:"after"`
		Partial           bool             `json:"partial"`
		AfterFailedChunks int              `json:"after_failed_chunks"`
		FellBack          bool             `json:"fell_back_to_service"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Partial || out.AfterFailedChunks != 2 || !out.FellBack || out.Before[0]["timestamp_ns"] != "1" || out.After[0]["timestamp_ns"] != "3" {
		t.Fatalf("response = %+v", out)
	}
}

func relatedLogsTestConfig(url string) models.Config {
	return models.Config{APIBaseURL: url, Region: "us-east-1", TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)}}
}

func relatedIntPtr(v int) *int { return &v }
