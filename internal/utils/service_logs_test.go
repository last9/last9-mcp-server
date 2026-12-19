package utils_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
)

func TestQueryRange_400ReturnsResponse(t *testing.T) {
	const bodyText = `{"error":"invalid pipeline: unknown stage type","url":"https://internal.example/query"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(bodyText))
	}))
	defer srv.Close()

	cfg := logSearchTestCfg(t, srv.URL)
	pipeline := []map[string]interface{}{{"type": "filter"}}

	resp, err := apilogs.QueryRange(context.Background(), last9api.NewClient(srv.Client(), cfg), apilogs.QueryRangeInput{
		Pipeline: pipeline,
		EndMs:    60000,
		Limit:    100,
	})
	if err != nil {
		t.Fatalf("400 must return the response so the caller can sanitize: %v", err)
	}
	if resp == nil {
		t.Fatal("expected 400 response")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestQueryRange_500NoHint(t *testing.T) {
	const bodyText = `{"error":"internal server error"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(bodyText))
	}))
	defer srv.Close()

	cfg := logSearchTestCfg(t, srv.URL)
	pipeline := []map[string]interface{}{{"type": "filter"}}

	resp, err := apilogs.QueryRange(context.Background(), last9api.NewClient(srv.Client(), cfg), apilogs.QueryRangeInput{
		Pipeline: pipeline,
		EndMs:    60000,
		Limit:    100,
	})
	if err != nil {
		t.Fatalf("expected no error from apilogs.QueryRange for a 500 (caller handles non-400 statuses), got: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", resp.StatusCode)
	}
}

func TestQueryRange_200NoError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"resultType":"streams","result":[]}}`))
	}))
	defer srv.Close()

	cfg := logSearchTestCfg(t, srv.URL)
	pipeline := []map[string]interface{}{{"type": "filter"}}

	resp, err := apilogs.QueryRange(context.Background(), last9api.NewClient(srv.Client(), cfg), apilogs.QueryRangeInput{
		Pipeline: pipeline,
		EndMs:    60000,
		Limit:    100,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}
