package sql

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func queryTestClient(t *testing.T, handler http.HandlerFunc) *last9api.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL:   srv.URL,
		Region:       "eu-west-1",
		TokenManager: &auth.TokenManager{AccessToken: "t", ExpiresAt: time.Now().Add(time.Hour)},
	})
}

func TestQuerySQLRequestAndResponse(t *testing.T) {
	const body = `{"columns":["ServiceName"],  "rows":[["checkout"]]}`
	c := queryTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/cat/api/sql/v1/query" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("region"); got != "eu-west-1" {
			t.Errorf("region = %q, want eu-west-1", got)
		}
		if got := r.Header.Get("User-Agent"); !strings.HasPrefix(got, "Last9-MCP-Server/") {
			t.Errorf("user agent = %q, want the shared client's", got)
		}
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("decode body: %v", err)
		}
		want := map[string]any{"sql": "SELECT 1", "start_time_iso": "2026-12-03T00:00:00Z", "end_time_iso": "2026-12-03T01:00:00Z", "limit": float64(5)}
		for key, value := range want {
			if in[key] != value {
				t.Errorf("body[%s] = %#v, want %#v", key, in[key], value)
			}
		}
		_, _ = io.WriteString(w, body)
	})

	resp, err := QuerySQL(context.Background(), c, QuerySQLInput{
		SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "2026-12-03T01:00:00Z", Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp) != body {
		t.Errorf("body = %s, want it unchanged", resp)
	}
}

func TestQuerySQLRefusesOversizedResponse(t *testing.T) {
	c := queryTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", MaxQuerySQLBytes+1))
	})

	_, err := QuerySQL(context.Background(), c, QuerySQLInput{SQL: "SELECT 1"})
	var tooLarge *last9api.ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.MaxBytes != MaxQuerySQLBytes {
		t.Fatalf("err = %v, want ResponseTooLargeError at %d bytes", err, MaxQuerySQLBytes)
	}
}

func TestQuerySQLReturnsTypedUpstreamError(t *testing.T) {
	c := queryTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":"window exceeds query budget"}`)
	})

	_, err := QuerySQL(context.Background(), c, QuerySQLInput{SQL: "SELECT 1"})
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("err = %v, want UpstreamHTTPError 422", err)
	}
	if !strings.HasPrefix(err.Error(), "sql query failed") {
		t.Errorf("err = %q, want lowercase operation label", err)
	}
}
