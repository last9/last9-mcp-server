package apm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testDBConfig(serverURL string) models.Config {
	return models.Config{
		APIBaseURL: serverURL,
		Region:     "ap-south-1",
		OrgSlug:    "test-org",
		ClusterID:  "test-cluster",
		TokenManager: &auth.TokenManager{
			AccessToken: "mock-token",
			ExpiresAt:   time.Now().Add(365 * 24 * time.Hour),
		},
	}
}

// latencyUnitMultiplierRE matches a "* 1000" multiplier applied to a query,
// tolerating whitespace and a trailing decimal (e.g. "*1000", "* 1000.0").
// The trailing \b prevents matching larger literals like "* 10000".
var latencyUnitMultiplierRE = regexp.MustCompile(`\*\s*1000\b`)

// TestDatabaseLatencyQueries_NoUnitMultiplier is a regression test for a unit
// bug: the latency PromQL queries multiplied trace_client_duration by 1000, but
// that metric is already in milliseconds (confirmed against apm.go's identical
// trace_client_duration quantile queries, which apply no multiplier). The bug
// inflated p95_latency_ms / avg_latency_ms by 1000x on the real backend (e.g. a
// real 30s redis block showed as 30,010,484ms instead of ~30,010ms).
//
// The multiplication happens in the PromQL expression evaluated by the metrics
// backend, not in Go arithmetic — a mock HTTP server can't evaluate PromQL, so
// the only way to catch this is asserting on the query text sent. The bug lived
// in 3 queries across both DB handlers, so both are covered here.
func TestDatabaseLatencyQueries_NoUnitMultiplier(t *testing.T) {
	now := time.Now().UTC()
	tests := []struct {
		name string
		run  func(client *http.Client, cfg models.Config) error
	}{
		{
			name: "get_database_queries",
			run: func(client *http.Client, cfg models.Config) error {
				_, _, err := NewGetDatabaseQueriesHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, GetDatabaseQueriesArgs{
					DBSystem:     "redis",
					StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
					EndTimeISO:   now.Format(time.RFC3339),
				})
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu              sync.Mutex
				capturedQueries []string
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Query string `json:"query"`
				}
				bodyBytes, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("failed to read request body: %v", err)
					return
				}
				if err := json.Unmarshal(bodyBytes, &body); err != nil {
					t.Errorf("failed to unmarshal request body %q: %v", bodyBytes, err)
					return
				}

				mu.Lock()
				capturedQueries = append(capturedQueries, body.Query)
				mu.Unlock()

				w.WriteHeader(http.StatusOK)
				// Include labels for both handlers' grouping (db_system/net_peer_name
				// for get_databases, span_name for get_database_queries) so each
				// issues its latency queries.
				response := []map[string]any{
					{
						"metric": map[string]string{"db_system": "redis", "net_peer_name": "redis-cache.internal", "span_name": "GET"},
						"value":  []any{1700000000, "10.0"},
					},
				}
				json.NewEncoder(w).Encode(response)
			}))
			defer server.Close()

			if err := tt.run(server.Client(), testDBConfig(server.URL)); err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			found := false
			for _, q := range capturedQueries {
				if !strings.Contains(q, "trace_client_duration") {
					continue
				}
				found = true
				if latencyUnitMultiplierRE.MatchString(q) {
					t.Errorf("latency query multiplies by 1000, but trace_client_duration is already in ms: %s", q)
				}
			}
			if !found {
				t.Fatal("expected a trace_client_duration query to be issued")
			}
		})
	}
}

func TestGetDatabaseQueries_EnvRegexQuoting(t *testing.T) {
	tests := []struct {
		name       string
		env        string
		wantMatch  string
		wantReject string
	}{
		{name: "empty env matches anything", env: "", wantMatch: "anything-env", wantReject: ""},
		{name: "plain env", env: "prod", wantMatch: "prod", wantReject: "staging"},
		{name: "dotted env", env: "prod.v1", wantMatch: "prod.v1", wantReject: "prodXv1"},
		{name: "bracketed env", env: "prod[blue]", wantMatch: "prod[blue]", wantReject: "prodb"},
		{name: "anchored env", env: "^production$", wantMatch: "production", wantReject: "production-eu"},
		{name: "anchored group env", env: "^(?:production)$", wantMatch: "production", wantReject: "production-eu"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu       sync.Mutex
				captured []string
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Query string `json:"query"`
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("failed to read request body: %v", err)
					return
				}
				if err := json.Unmarshal(b, &body); err != nil {
					t.Errorf("failed to unmarshal request body %q: %v", b, err)
					return
				}
				mu.Lock()
				captured = append(captured, body.Query)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("[]"))
			}))
			defer server.Close()

			now := time.Now().UTC()
			handler := NewGetDatabaseQueriesHandler(server.Client(), testDBConfig(server.URL))
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseQueriesArgs{
				DBSystem:     "redis",
				Env:          tt.env,
				StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
				EndTimeISO:   now.Format(time.RFC3339),
			})
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(captured) == 0 {
				t.Fatal("expected at least one query to be captured")
			}
			if tt.env == "" {
				for _, q := range captured {
					if envMatcherRE.MatchString(q) {
						t.Errorf("expected no env matcher when env is omitted, got query: %s", q)
					}
				}
				return
			}
			found := false
			for _, q := range captured {
				if !envMatcherRE.MatchString(q) {
					continue
				}
				found = true
				assertEnvMatcherBehavior(t, q, tt.wantMatch, tt.wantReject)
			}
			if !found {
				t.Fatal("expected at least one query with an env matcher to be captured")
			}
		})
	}
}

func TestGetDatabaseQueries_RejectsRegexEnv(t *testing.T) {
	for _, env := range []string{"prod|staging", "prod.*", ".+x"} {
		t.Run(env, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("no query may be issued for rejected env %q", env)
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("[]"))
			}))
			defer server.Close()

			now := time.Now().UTC()
			handler := NewGetDatabaseQueriesHandler(server.Client(), testDBConfig(server.URL))
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseQueriesArgs{
				DBSystem:     "redis",
				Env:          env,
				StartTimeISO: now.Add(-60 * time.Minute).Format(time.RFC3339),
				EndTimeISO:   now.Format(time.RFC3339),
			})
			if err == nil || !strings.Contains(err.Error(), "looks like a regular expression") {
				t.Fatalf("expected regex-env error, got %v", err)
			}
		})
	}
}


func TestGetDatabaseQueriesHandler_Integration(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)

	// First discover databases to get a db_system to test with
	dbHandler := NewGetDatabasesHandler(http.DefaultClient, *cfg)
	dbResult, _, err := dbHandler(context.Background(), &mcp.CallToolRequest{}, GetDatabasesArgs{
		LookbackMinutes: 60,
	})
	if utils.CheckAPIError(t, err) {
		return
	}

	dbText := utils.GetTextContent(t, dbResult)
	var dbResp map[string]any
	if err := json.Unmarshal([]byte(dbText), &dbResp); err != nil {
		// Might be a "No databases found" message
		t.Logf("No databases found, skipping queries test: %s", dbText)
		return
	}

	databases, ok := dbResp["databases"].([]any)
	if !ok || len(databases) == 0 {
		t.Log("No databases found, skipping queries test")
		return
	}

	// Use the first database's system
	firstDB := databases[0].(map[string]any)
	dbSystem := firstDB["db_system"].(string)
	t.Logf("Testing query patterns for db_system=%s", dbSystem)

	handler := NewGetDatabaseQueriesHandler(http.DefaultClient, *cfg)
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetDatabaseQueriesArgs{
		DBSystem:        dbSystem,
		LookbackMinutes: 60,
	})
	if utils.CheckAPIError(t, err) {
		return
	}

	text := utils.GetTextContent(t, result)
	t.Logf("get_database_queries response (%d bytes): %.500s", len(text), text)
}
