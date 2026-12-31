package change_events

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func intPtr(value int) *int { return &value }

// jsonParam reports whether a struct exposes a JSON property `name`.
func jsonParam(rt reflect.Type, name string) (present bool) {
	for i := 0; i < rt.NumField(); i++ {
		if strings.Split(rt.Field(i).Tag.Get("json"), ",")[0] == name {
			return true
		}
	}
	return false
}

// Integration test for get_change_events tool
func TestGetChangeEventsHandler_Integration(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)

	handler := NewGetChangeEventsHandler(http.DefaultClient, *cfg)

	tests := []struct {
		name string
		args GetChangeEventsArgs
	}{
		{
			name: "Get change events with narrow window",
			args: GetChangeEventsArgs{
				LookbackMinutes: intPtr(5),
			},
		},
		{
			name: "Get change events with service filter",
			args: GetChangeEventsArgs{
				LookbackMinutes: intPtr(30),
				ServiceName:     "test-service",
			},
		},
		{
			name: "Get change events with environment filter",
			args: GetChangeEventsArgs{
				LookbackMinutes: intPtr(15),
				Env:             "prod",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			req := &mcp.CallToolRequest{}
			result, _, err := handler(ctx, req, tt.args)

			if utils.CheckAPIError(t, err) {
				return
			}

			text := utils.GetTextContent(t, result)
			if result.IsError {
				t.Fatalf("unexpected tool error: %s", text)
			}

			var response map[string]interface{}
			if err := json.Unmarshal([]byte(text), &response); err != nil {
				t.Fatalf("failed to unmarshal response: %v", err)
			}

			count := 0
			if changeEvents, ok := response["change_events"].([]interface{}); ok {
				count = len(changeEvents)
			}
			availableEventNames := 0
			if eventNames, ok := response["available_event_names"].([]interface{}); ok {
				availableEventNames = len(eventNames)
			}
			t.Logf("Integration test successful: %d change event(s), %d available event name(s)",
				count, availableEventNames)
		})
	}
}

func TestGetChangeEventsHandler_OversizedRefusalAndBoundedSuccess(t *testing.T) {
	ts := float64(utils.Now().Add(-time.Minute).Unix())
	cases := []struct {
		name      string
		summary   string
		wantError bool
	}{
		{
			name:      "oversized response refused",
			summary:   strings.Repeat("x", 31000),
			wantError: true,
		},
		{
			name:      "bounded response returns JSON",
			summary:   "deploy checkout v12",
			wantError: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(apiPromRangeResp{{
				Metric: map[string]string{
					"event_name":   "deployment",
					"service_name": "checkout",
					"summary":      tc.summary,
				},
				Values: [][]any{{ts, "1"}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
				_, _ = w.Write(payload)
			}))
			defer server.Close()

			cfg := models.Config{
				APIBaseURL: server.URL,
				TokenManager: &auth.TokenManager{
					AccessToken: "test-token",
					ExpiresAt:   utils.Now().Add(time.Hour),
				},
			}
			result, _, err := NewGetChangeEventsHandler(server.Client(), cfg)(
				context.Background(),
				&mcp.CallToolRequest{},
				GetChangeEventsArgs{LookbackMinutes: intPtr(5)},
			)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			text := utils.GetTextContent(t, result)
			if result.IsError != tc.wantError {
				t.Fatalf("IsError = %t (%s), want %t", result.IsError, text, tc.wantError)
			}
			if tc.wantError {
				if !strings.Contains(text, "response limit") {
					t.Fatalf("oversized error = %q, want response limit", text)
				}
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(text), &decoded); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			events, ok := decoded["change_events"].([]any)
			if !ok || len(events) != 1 {
				t.Fatalf("change_events = %#v, want 1 event", decoded["change_events"])
			}
		})
	}
}

func TestGetChangeEventsArgs_UsesCanonicalNames(t *testing.T) {
	rt := reflect.TypeOf(GetChangeEventsArgs{})
	for _, canon := range []string{"service_name", "env"} {
		if !jsonParam(rt, canon) {
			t.Fatalf("GetChangeEventsArgs must expose canonical param %q", canon)
		}
	}
	for _, legacy := range []string{"service", "environment"} {
		if jsonParam(rt, legacy) {
			t.Fatalf("legacy param %q must be removed", legacy)
		}
	}
}

func TestChangeEventSelectors(t *testing.T) {
	base := changeEventsMetric + "{" + excludeBackupEvents + "," + excludeScheduledSearchEvents
	if got := changeEventSelectors(GetChangeEventsArgs{}); !reflect.DeepEqual(got, []string{base + "}"}) {
		t.Fatalf("unfiltered selectors %q", got)
	}
	base += `,deployment_environment="test",event_name="update"`
	quoted := `"example\"service"`
	want := []string{base + ",service_name=" + quoted + "}", base + `,service_name="",service=` + quoted + "}"}
	got := changeEventSelectors(GetChangeEventsArgs{ServiceName: `example"service`, Env: "test", EventName: "update"})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("selectors %q, want %q", got, want)
	}
}

func TestChangeEventSampleBounds(t *testing.T) {
	raw := []byte(`[{"metric":{"service_name":"example"},"values":[[100.1,"1"],[100.125,"2"],[105.5,"3"],[110.875,"4"],[110.876,"5"]]}]`)
	got, err := parseChangeEventsTimeSeries(raw, time.UnixMilli(100125), time.UnixMilli(110875))
	if err != nil {
		t.Fatal(err)
	}
	want := []TimeSeriesPoint{{Timestamp: 100.125, Value: 2}, {Timestamp: 105.5, Value: 3}, {Timestamp: 110.875, Value: 4}}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Values, want) {
		t.Fatalf("got %+v, want %v", got, want)
	}
}

func TestExtractSummaryAndCommentPrecedence(t *testing.T) {
	cases := []struct {
		name   string
		metric map[string]string
		want   string
	}{
		{name: "summary wins", metric: map[string]string{"summary": "  s ", "title": "t", "commit_message": "c"}, want: "s"},
		{name: "title fallback", metric: map[string]string{"summary": "   ", "title": "t", "commit_message": "c"}, want: "t"},
		{name: "commit_message fallback", metric: map[string]string{"commit_message": "c"}, want: "c"},
		{name: "empty", metric: map[string]string{"service_name": "api"}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractSummary(tc.metric); got != tc.want {
				t.Fatalf("ExtractSummary() = %q, want %q", got, tc.want)
			}
		})
	}
	if got := ExtractChangeComment(map[string]string{"change_comment": "reason", "comment": "other"}); got != "reason" {
		t.Fatalf("ExtractChangeComment() = %q, want %q", got, "reason")
	}
	if got := ExtractChangeComment(map[string]string{"comment": "fallback"}); got != "fallback" {
		t.Fatalf("ExtractChangeComment() = %q, want %q", got, "fallback")
	}
}

func TestParseChangeEventsPromotesSummaryAndFlagsMissing(t *testing.T) {
	raw := []byte(`[
		{"metric":{"service_name":"api","summary":"Decreased rollout to 43%","change_comment":"Adjusting targeting"},"values":[[105,"1"]]},
		{"metric":{"service_name":"api","title":"updated flag"},"values":[[106,"1"]]},
		{"metric":{"service_name":"api","event_name":"deploy"},"values":[[107,"1"]]}
	]`)
	got, err := parseChangeEventsTimeSeries(raw, time.Unix(100, 0), time.Unix(110, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d series, want 3", len(got))
	}

	if got[0].Summary != "Decreased rollout to 43%" || got[0].SummaryMissing || got[0].ChangeComment != "Adjusting targeting" {
		t.Fatalf("series[0] = %+v", got[0])
	}
	if got[1].Summary != "updated flag" || got[1].SummaryMissing || got[1].ChangeComment != "" {
		t.Fatalf("series[1] = %+v", got[1])
	}
	if got[2].Summary != "" || !got[2].SummaryMissing {
		t.Fatalf("series[2] = %+v", got[2])
	}

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, hasMissing := decoded[0]["summary_missing"]; hasMissing {
		t.Fatalf("expected summary_missing omitted when summary present, got %v", decoded[0])
	}
	if missing, ok := decoded[2]["summary_missing"].(bool); !ok || !missing {
		t.Fatalf("expected summary_missing:true when summary absent, got %v", decoded[2])
	}
	if _, hasSummary := decoded[2]["summary"]; hasSummary {
		t.Fatalf("expected summary omitted when empty, got %v", decoded[2])
	}
}
