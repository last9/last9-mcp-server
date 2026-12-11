package logs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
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
		{"zero nanoseconds", GetRelatedLogsArgs{TimestampNS: "0", Service: "api"}, "positive"},
		{"negative nanoseconds", GetRelatedLogsArgs{TimestampNS: "-1", Service: "api"}, "positive"},
		{"invalid ISO", GetRelatedLogsArgs{TimestampISO: "yesterday", Service: "api"}, "timestamp_iso"},
		{"zero ISO", GetRelatedLogsArgs{TimestampISO: "1970-01-01T00:00:00Z", Service: "api"}, "positive"},
		{"negative ISO", GetRelatedLogsArgs{TimestampISO: "1969-12-31T23:59:59.999999999Z", Service: "api"}, "positive"},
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

func TestRelatedTimestampNSRejectsTimesOutsideNanosecondRange(t *testing.T) {
	tests := []struct {
		name    string
		iso     string
		want    string
		wantErr bool
	}{
		{"representable", "2026-01-02T03:04:05.000000006Z", "1767323045000000006", false},
		{"outside range", "9999-12-31T23:59:59Z", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := relatedTimestampNS("", tt.iso)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("timestamp = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetRelatedLogsConvertsTimestampAndPreservesCompleteness(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		_, _ = w.Write([]byte(`{"before":[{"stream":{"service.name":"api","level":"info"},"values":[["2","before two"],["1","before one"]]}],"after":[{"stream":{"service.name":"api","level":"error"},"values":[["4","after four"],["3","after three"]]}],"stats":{"partial":true,"after_window_exhausted":true,"after_failed_chunks":2,"fell_back_to_service":true,"errors":["partial read"]}}`))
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
	if body["mode"] != "trace_id" || body["trace_id"] != "abc" {
		t.Fatalf("request mode = %#v", body)
	}
	scope, ok := body["scope"].(map[string]any)
	if !ok || scope["service"] != "api" {
		t.Fatalf("request scope = %#v", body["scope"])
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
	if !out.Partial || out.AfterFailedChunks != 2 || !out.FellBack || len(out.Before) != 2 || len(out.After) != 2 || out.Before[0]["timestamp_ns"] != "1" || out.Before[0]["body"] != "before one" || out.After[0]["timestamp_ns"] != "3" {
		t.Fatalf("response = %+v", out)
	}
	labels, ok := out.Before[0]["stream"].(map[string]any)
	if !ok || labels["service.name"] != "api" || labels["level"] != "info" {
		t.Fatalf("stream labels = %#v", out.Before[0]["stream"])
	}
}

func TestGetRelatedLogsRejectsMalformedStreamValue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"before":[{"stream":{},"values":[["1"]]}],"after":[],"stats":{}}`))
	}))
	defer srv.Close()
	handler := NewGetRelatedLogsHandler(srv.Client(), relatedLogsTestConfig(srv.URL))

	_, _, err := handler(context.Background(), nil, GetRelatedLogsArgs{TimestampNS: "1", Service: "api"})
	if err == nil || !strings.Contains(err.Error(), "want 2") {
		t.Fatalf("error = %v", err)
	}
}

func TestGetRelatedLogsBoundsLargeResponses(t *testing.T) {
	values := make([][]string, 0, 2000)
	for i := 1; i <= 2000; i++ {
		values = append(values, []string{strconv.Itoa(i), strings.Repeat("x", 80)})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		response := map[string]any{
			"before": []any{map[string]any{"stream": map[string]string{"service.name": "api"}, "values": values[:1000]}},
			"after":  []any{map[string]any{"stream": map[string]string{"service.name": "api"}, "values": values[1000:]}},
			"stats":  map[string]any{},
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()
	handler := NewGetRelatedLogsHandler(srv.Client(), relatedLogsTestConfig(srv.URL))

	result, _, err := handler(context.Background(), nil, GetRelatedLogsArgs{TimestampNS: "1000", Service: "api"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded)+sdkResultTypeBytes > maxRawResultBytes {
		t.Fatalf("result size = %d, want <= %d", len(encoded)+sdkResultTypeBytes, maxRawResultBytes)
	}
	var out relatedLogsOutput
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.RawLimit == nil || out.RawLimit["fetched_entries"] != float64(2000) || out.Hint == "" {
		t.Fatalf("bounded response metadata = %+v", out)
	}
	if len(out.Before) == 0 || out.Before[len(out.Before)-1].TimestampNS != "1000" {
		t.Fatalf("before entries do not retain the log closest to the anchor: %+v", out.Before)
	}
	if len(out.After) == 0 || out.After[0].TimestampNS != "1001" {
		t.Fatalf("after entries do not retain the log closest to the anchor: %+v", out.After)
	}
}

func TestGetRelatedLogsKeepsFittingAnchorBesideOversizedNeighbor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		response := map[string]any{
			"before": []any{map[string]any{"stream": map[string]string{"service.name": "api"}, "values": [][]string{{"999", strings.Repeat("x", maxRawResultBytes)}}}},
			"after":  []any{map[string]any{"stream": map[string]string{"service.name": "api"}, "values": [][]string{{"1000", "anchor"}}}},
			"stats":  map[string]any{},
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Errorf("encode: %v", err)
		}
	}))
	defer srv.Close()
	handler := NewGetRelatedLogsHandler(srv.Client(), relatedLogsTestConfig(srv.URL))

	result, _, err := handler(context.Background(), nil, GetRelatedLogsArgs{TimestampNS: "1000", Service: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result = %+v", result)
	}
	var out relatedLogsOutput
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Before) != 0 || len(out.After) != 1 || out.After[0].TimestampNS != "1000" || out.After[0].Body != "anchor" {
		t.Fatalf("bounded response = %+v", out)
	}
}

func relatedLogsTestConfig(url string) models.Config {
	return models.Config{APIBaseURL: url, Region: "us-east-1", TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)}}
}

func relatedIntPtr(v int) *int { return &v }
