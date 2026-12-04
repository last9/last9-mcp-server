package sql

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apisql "last9-mcp/internal/last9api/sql"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestQuerySQLValidatesArgumentsBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	handler := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))
	tests := []struct {
		name string
		args QuerySQLArgs
		want string
	}{
		{name: "missing sql", args: validSQLArgs(), want: "sql is required"},
		{name: "missing start", args: QuerySQLArgs{SQL: "SELECT 1", EndTimeISO: "2026-12-03T01:00:00Z"}, want: "start_time_iso is required"},
		{name: "invalid start", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "yesterday", EndTimeISO: "2026-12-03T01:00:00Z"}, want: "start_time_iso must be RFC3339"},
		{name: "missing end", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z"}, want: "end_time_iso is required"},
		{name: "invalid end", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "later"}, want: "end_time_iso must be RFC3339"},
		{name: "equal bounds", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "2026-12-03T00:00:00Z"}, want: "end_time_iso must be after start_time_iso"},
		{name: "reversed bounds", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T01:00:00Z", EndTimeISO: "2026-12-03T00:00:00Z"}, want: "end_time_iso must be after start_time_iso"},
		{name: "zero limit", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "2026-12-03T01:00:00Z", Limit: intPtr(0)}, want: "limit must be between 1 and 1000"},
		{name: "negative limit", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "2026-12-03T01:00:00Z", Limit: intPtr(-1)}, want: "limit must be between 1 and 1000"},
		{name: "large limit", args: QuerySQLArgs{SQL: "SELECT 1", StartTimeISO: "2026-12-03T00:00:00Z", EndTimeISO: "2026-12-03T01:00:00Z", Limit: intPtr(1001)}, want: "limit must be between 1 and 1000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "missing sql" {
				tt.args = validSQLArgs()
				tt.args.SQL = " "
			}
			_, _, err := handler(context.Background(), nil, tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want containing %q", err, tt.want)
			}
		})
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("upstream requests = %d, want 0", got)
	}
}

func TestQuerySQLSendsBoundedReadRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/cat/api/sql/v1/query" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.URL.Query().Get("region"); got != "eu-west-1" {
			t.Errorf("region = %q, want eu-west-1", got)
		}
		if got := r.Header.Get("X-LAST9-API-TOKEN"); got != "Bearer test-token" {
			t.Errorf("token header = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if body["sql"] != "SELECT ServiceName FROM spans" || body["limit"] != float64(200) {
			t.Errorf("body = %#v", body)
		}
		if body["start_time_iso"] != "2026-12-03T00:00:00Z" || body["end_time_iso"] != "2026-12-03T01:00:00Z" {
			t.Errorf("time bounds = %#v", body)
		}
		_, _ = io.WriteString(w, `{"columns":["ServiceName"],"rows":[["checkout"]]}`)
	}))
	defer server.Close()

	args := validSQLArgs()
	args.Region = " eu-west-1 "
	result, _, err := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))(context.Background(), nil, args)
	if err != nil {
		t.Fatal(err)
	}
	if got := resultText(t, result); !strings.Contains(got, `"checkout"`) {
		t.Fatalf("result = %q", got)
	}
}

func TestQuerySQLNormalizesRFC3339OffsetsToUTC(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body apisql.QuerySQLInput
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
			return
		}
		if body.StartTimeISO != "2026-12-02T18:30:00Z" || body.EndTimeISO != "2026-12-02T19:30:00Z" {
			t.Errorf("time bounds = %q to %q, want UTC-normalized bounds", body.StartTimeISO, body.EndTimeISO)
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	defer server.Close()

	args := validSQLArgs()
	args.StartTimeISO = "2026-12-03T00:00:00+05:30"
	args.EndTimeISO = "2026-12-03T01:00:00+05:30"
	if _, _, err := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))(context.Background(), nil, args); err != nil {
		t.Fatal(err)
	}
}

func TestQuerySQLMapsUpstreamErrors(t *testing.T) {
	tests := []struct {
		status int
		body   string
		want   string
		reject string
	}{
		{status: http.StatusBadRequest, body: `{"error":"unknown column SpnaName"}`, want: "unknown column SpnaName"},
		{status: http.StatusNotFound, body: `{"error":"secret upstream detail"}`, want: "SQL querying is not enabled", reject: "secret upstream detail"},
		{status: http.StatusRequestTimeout, body: `{"error":"secret upstream detail"}`, want: "SQL query exceeded its time budget", reject: "secret upstream detail"},
		{status: http.StatusUnprocessableEntity, body: `{"error":"window exceeds query budget"}`, want: "window exceeds query budget"},
		{status: http.StatusBadGateway, body: `{"error":"secret upstream detail"}`, want: "SQL query failed upstream", reject: "secret upstream detail"},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()

			result, _, err := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))(context.Background(), nil, validSQLArgs())
			if err != nil {
				t.Fatal(err)
			}
			text := resultText(t, result)
			if !result.IsError || !strings.Contains(text, tt.want) || tt.reject != "" && strings.Contains(text, tt.reject) {
				t.Fatalf("result = %#v, want error containing %q and excluding %q", result, tt.want, tt.reject)
			}
		})
	}
}

func TestQuerySQLSanitizesAndBoundsValidationErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"bad query https://internal.example/`+strings.Repeat("x", 800)+`?token=SECRET"}`)
	}))
	defer server.Close()

	result, _, err := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))(context.Background(), nil, validSQLArgs())
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !strings.Contains(text, "bad query") || !strings.Contains(text, "[redacted-url]") {
		t.Fatalf("result = %q, want actionable sanitized message", text)
	}
	if strings.Contains(text, "SECRET") || len(text) > 700 {
		t.Fatalf("result = %q, want bounded message without credentials", text)
	}
}

func TestQuerySQLRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", apisql.MaxQuerySQLBytes+1))
	}))
	defer server.Close()

	result, _, err := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))(context.Background(), nil, validSQLArgs())
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(resultText(t, result), "10 MiB") {
		t.Fatalf("result = %#v, want response-size tool error", result)
	}
}

func TestQuerySQLCapsConcurrentCalls(t *testing.T) {
	handler, arrived := holdAllQuerySQLSlots(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _, err := handler(ctx, nil, validSQLArgs())
	if err == nil || !strings.Contains(err.Error(), "query_sql is busy") {
		t.Fatalf("error = %v, want busy error", err)
	}
	select {
	case <-arrived:
		t.Fatal("call over concurrency cap reached upstream")
	default:
	}
}

func TestQuerySQLValidatesArgumentsWhileAllSlotsAreHeld(t *testing.T) {
	handler, arrived := holdAllQuerySQLSlots(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	args := validSQLArgs()
	args.EndTimeISO = args.StartTimeISO
	_, _, err := handler(ctx, nil, args)
	if err == nil || !strings.Contains(err.Error(), "end_time_iso must be after start_time_iso") {
		t.Fatalf("error = %v, want the validation error rather than a busy error", err)
	}
	select {
	case <-arrived:
		t.Fatal("invalid call reached upstream")
	default:
	}
}

// holdAllQuerySQLSlots parks maxConcurrentQuerySQL calls in the test server until the
// test ends, and returns a channel that receives once per further upstream request.
func holdAllQuerySQLSlots(t *testing.T) (func(context.Context, *mcp.CallToolRequest, QuerySQLArgs) (*mcp.CallToolResult, any, error), <-chan struct{}) {
	t.Helper()
	arrived := make(chan struct{}, maxConcurrentQuerySQL+1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived <- struct{}{}
		<-release
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) })
	handler := NewQuerySQLHandler(server.Client(), sqlTestConfig(server.URL))

	for range maxConcurrentQuerySQL {
		go func() { _, _, _ = handler(context.Background(), nil, validSQLArgs()) }()
	}
	for range maxConcurrentQuerySQL {
		select {
		case <-arrived:
		case <-time.After(time.Second):
			t.Fatal("held call did not reach upstream")
		}
	}
	return handler, arrived
}

func validSQLArgs() QuerySQLArgs {
	return QuerySQLArgs{
		SQL:          "SELECT ServiceName FROM spans",
		StartTimeISO: "2026-12-03T00:00:00Z",
		EndTimeISO:   "2026-12-03T01:00:00Z",
	}
}

func sqlTestConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		Region:     "us-east-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("content length = %d, want 1", len(result.Content))
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content type = %T, want *mcp.TextContent", result.Content[0])
	}
	return text.Text
}

func intPtr(value int) *int { return &value }
