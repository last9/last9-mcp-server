package feedback

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	apifeedback "last9-mcp/internal/last9api/feedback"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL:    baseURL,
		ServerVersion: "1.2.3",
		TokenManager:  &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)},
	}
}

func TestSendFeedbackIncludesEnabledReceipt(t *testing.T) {
	var got apifeedback.SendMCPFeedbackInput
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"feedback_id":"fb-1"}`))
	}))
	defer srv.Close()

	receipt := apifeedback.Receipt{ToolName: "get_logs", TraceID: "0123456789abcdef0123456789abcdef", ErrorClass: "tool_error", DurationMS: 12}
	handler := newSendFeedbackHandler(srv.Client(), testConfig(srv.URL), func(context.Context, string) *apifeedback.Receipt { return &receipt })
	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, SendFeedbackArgs{Category: "bug", Summary: "logs failed", ToolName: "get_logs"}); err != nil {
		t.Fatal(err)
	}
	if got.Receipt == nil || *got.Receipt != receipt {
		t.Fatalf("receipt = %+v, want %+v", got.Receipt, receipt)
	}
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) != 1 {
		t.Fatalf("result = %+v, want one content item", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content = %T, want *mcp.TextContent", result.Content[0])
	}
	return text.Text
}

func TestSendFeedbackRedactsCredentialsAndEmailsBeforeSending(t *testing.T) {
	var got apifeedback.SendMCPFeedbackInput
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"feedback_id":"fb-1"}`))
	}))
	defer srv.Close()

	// Synthetic values, assembled so secret scanners do not flag the test source.
	jwt := "eyJ" + strings.Repeat("A", 16) + "." + strings.Repeat("B", 16) + "." + strings.Repeat("C", 16)
	apiKey := "synthetic" + "-key-" + "123"
	unsigned := "eyJ" + strings.Repeat("D", 12) + "." + strings.Repeat("E", 12) + "."
	basic := "cWE6" + "ZHVtbXk="
	unpadded := "YTpC"         // a:B
	noDigits := "YWJjOmRlZmdo" // abc:defgh
	handler := NewSendFeedbackHandler(srv.Client(), testConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, SendFeedbackArgs{
		Category: "bug",
		Summary:  "get_logs failed for oncall.person@example.com on service=checkout",
		Details:  "sent api_key=" + apiKey + " and Authorization: Bearer abcdefgh12345678, then " + jwt + " in env=prod, Basic " + basic + " and " + unsigned + ", basic " + unpadded + ", Basic " + noDigits + " for basic usage and basic auth",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result is an error: %s", resultText(t, result))
	}
	if want := "get_logs failed for [REDACTED_EMAIL] on service=checkout"; got.Summary != want {
		t.Errorf("summary = %q, want %q", got.Summary, want)
	}
	for _, secret := range []string{apiKey, "abcdefgh12345678", jwt, basic, unsigned, unpadded, noDigits} {
		if strings.Contains(got.Details, secret) {
			t.Errorf("details %q still contains %q", got.Details, secret)
		}
	}
	for _, kept := range []string{"sent api_key=", "then ", " in env=prod", "for basic usage and basic auth"} {
		if !strings.Contains(got.Details, kept) {
			t.Errorf("details %q lost %q", got.Details, kept)
		}
	}
}

func TestSendFeedbackSendsNormalizedReportWithServerVersion(t *testing.T) {
	var got apifeedback.SendMCPFeedbackInput
	var gotFields map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotFields); err != nil {
			t.Errorf("decode body: %v", err)
		}
		raw, _ := json.Marshal(gotFields)
		_ = json.Unmarshal(raw, &got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"feedback_id":"fb-1"}`))
	}))
	defer srv.Close()

	handler := NewSendFeedbackHandler(srv.Client(), testConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, SendFeedbackArgs{
		Category: " Wrong_Result ",
		Summary:  "  get_service_summary reported 0 rps for a busy service ",
		ToolName: "get_service_summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result is an error: %s", resultText(t, result))
	}
	want := apifeedback.SendMCPFeedbackInput{
		Category:      "wrong_result",
		Summary:       "get_service_summary reported 0 rps for a busy service",
		ToolName:      "get_service_summary",
		ServerVersion: "1.2.3",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body = %+v, want %+v", got, want)
	}
	for _, field := range []string{"receipt", "recent_calls"} {
		if _, ok := gotFields[field]; ok {
			t.Errorf("default body includes %q", field)
		}
	}
	var out sendFeedbackResult
	if err := json.Unmarshal([]byte(resultText(t, result)), &out); err != nil {
		t.Fatal(err)
	}
	if out.FeedbackID != "fb-1" {
		t.Errorf("feedback_id = %q, want fb-1", out.FeedbackID)
	}
}

func TestSendFeedbackRejectsInvalidArgsWithoutCallingAPI(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	handler := NewSendFeedbackHandler(srv.Client(), testConfig(srv.URL))

	cases := map[string]struct {
		args SendFeedbackArgs
		want string
	}{
		"unknown category": {SendFeedbackArgs{Category: "rant", Summary: "x"}, "category must be one of"},
		"empty summary":    {SendFeedbackArgs{Category: "bug", Summary: "  "}, "summary is required"},
		"long summary":     {SendFeedbackArgs{Category: "bug", Summary: strings.Repeat("é", maxSummaryRunes+1)}, "summary exceeds 300"},
		"long details":     {SendFeedbackArgs{Category: "bug", Summary: "x", Details: strings.Repeat("a", maxDetailsRunes+1)}, "details exceeds 4000"},
		"long tool name":   {SendFeedbackArgs{Category: "bug", Summary: "x", ToolName: strings.Repeat("a", maxToolNameRunes+1)}, "tool_name exceeds 100"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError || !strings.Contains(resultText(t, result), tc.want) {
				t.Errorf("result = %q (isError %v), want error containing %q", resultText(t, result), result.IsError, tc.want)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("API calls = %d, want 0", n)
	}
}

func TestSendFeedbackReturnsAPIFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
	}))
	defer srv.Close()

	handler := NewSendFeedbackHandler(srv.Client(), testConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, SendFeedbackArgs{Category: "bug", Summary: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, "HTTP 429") {
		t.Errorf("result = %q (isError %v), want a tool error naming the API's 429", text, result.IsError)
	}
}

func TestSendFeedbackDoesNotConfirmUncertainDelivery(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"empty", http.StatusCreated, ""},
		{"no content", http.StatusNoContent, ""},
		{"null", http.StatusCreated, "null"},
		{"missing id", http.StatusCreated, "{}"},
		{"null id", http.StatusCreated, `{"feedback_id":null}`},
		{"blank id", http.StatusCreated, `{"feedback_id":"  "}`},
		{"truncated", http.StatusCreated, `{"feedback_id":`},
		{"trailing JSON", http.StatusCreated, `{"feedback_id":"fb-1"} {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			handler := NewSendFeedbackHandler(srv.Client(), testConfig(srv.URL))
			result, _, err := handler(context.Background(), nil, SendFeedbackArgs{Category: "bug", Summary: "x"})
			if err == nil {
				t.Fatalf("result = %+v, want an unconfirmed-delivery error", result)
			}
			var unknown *utils.WriteOutcomeUnknownError
			if !errors.As(err, &unknown) {
				t.Errorf("error = %v, want unknown write outcome", err)
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("API calls = %d, want 1", n)
			}
		})
	}
}
