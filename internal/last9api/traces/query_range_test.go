package traces

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestQueryRangeRequestAndResponse(t *testing.T) {
	pipeline := []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}}
	const response = `{"data":{"result":[{"TraceId":"abc","Timestamp":1761550000123456789}]}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/cat/api/traces/v2/query_range/json" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		for key, want := range map[string]string{
			"direction": "backward",
			"start":     "123",
			"end":       "456",
			"region":    "ap-south-1",
			"limit":     "20",
			"order":     "Timestamp",
		} {
			if got := q.Get(key); got != want {
				t.Errorf("query %s = %q, want %q", key, got, want)
			}
		}
		if got := r.Header.Get("X-LAST9-API-TOKEN"); got != "Bearer t" {
			t.Errorf("X-LAST9-API-TOKEN = %q", got)
		}
		var body struct {
			Pipeline any `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if body.Pipeline == nil {
			t.Error("pipeline is missing")
		}
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{
		APIBaseURL:   server.URL,
		Region:       "ap-south-1",
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	}

	body, err := QueryRange(context.Background(), last9api.NewClient(server.Client(), cfg), QueryRangeInput{
		Pipeline: pipeline,
		StartMs:  123999,
		EndMs:    456999,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != response {
		t.Errorf("body = %s, want %s", body, response)
	}
}
