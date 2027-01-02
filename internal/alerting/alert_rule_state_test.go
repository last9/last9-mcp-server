package alerting

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newAlertRuleStateTestConfig(serverURL string) models.Config {
	return models.Config{
		APIBaseURL: serverURL,
		OrgSlug:    "test-org",
		TokenManager: &auth.TokenManager{
			AccessToken: "mock-token",
			ExpiresAt:   time.Now().Add(365 * 24 * time.Hour),
		},
	}
}

type alertRuleStateDatapoint struct {
	Timestamp      int64  `json:"timestamp"`
	TimestampLocal string `json:"timestamp_local,omitempty"`
	IsFiring       int    `json:"is_firing"`
}

func decodeAlertRuleStateResult(t *testing.T, result *mcp.CallToolResult) map[string][]alertRuleStateDatapoint {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatalf("Expected content in result")
	}
	textContent, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Expected TextContent")
	}
	var decoded map[string][]alertRuleStateDatapoint
	if err := json.Unmarshal([]byte(textContent.Text), &decoded); err != nil {
		t.Fatalf("Expected JSON output, got error: %v\npayload: %s", err, textContent.Text)
	}
	return decoded
}

func TestAlertRuleStateHandler_GroupsRulesAcrossTimestamps(t *testing.T) {
	const (
		startTime = int64(1718000000)
		endTime   = int64(1718000060)
		step      = int64(60)
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("Expected GET request, got %s", r.Method)
		}
		if !strings.HasSuffix(r.URL.Path, "/alerts/monitor") {
			t.Errorf("Expected path to end with /alerts/monitor, got %s", r.URL.Path)
		}

		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Query().Get("timestamp") {
		case "1718000000":
			w.Write([]byte(`{
				"timestamp": 1718000000,
				"window": 60,
				"alert_rules": [
					{"rule_id": "test-rule-1", "state": "firing"},
					{"rule_id": "test-rule-2", "state": "normal"}
				]
			}`))
		case "1718000060":
			w.Write([]byte(`{
				"timestamp": 1718000060,
				"window": 60,
				"alert_rules": [
					{"rule_id": "test-rule-1", "state": "pending"},
					{"rule_id": "test-rule-2", "state": "firing"}
				]
			}`))
		default:
			t.Errorf("Unexpected timestamp in request: %s", r.URL.Query().Get("timestamp"))
		}
	}))
	defer server.Close()

	handler := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))

	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(startTime),
		EndTime:   ts(endTime),
		Step:      step,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if result.IsError {
		t.Fatalf("Unexpected IsError result: %+v", result.Content)
	}

	decoded := decodeAlertRuleStateResult(t, result)

	rule1, ok := decoded["test-rule-1"]
	if !ok {
		t.Fatalf("Expected test-rule-1 in output, got keys: %v", mapKeys(decoded))
	}
	if len(rule1) != 2 {
		t.Fatalf("Expected 2 datapoints for test-rule-1, got %d", len(rule1))
	}
	if rule1[0].Timestamp != startTime || rule1[0].IsFiring != 1 {
		t.Errorf("Expected rule-1 datapoint[0] = firing at %d, got %+v", startTime, rule1[0])
	}
	if rule1[1].Timestamp != endTime || rule1[1].IsFiring != 0 {
		t.Errorf("Expected rule-1 datapoint[1] = not firing (pending) at %d, got %+v", endTime, rule1[1])
	}

	rule2, ok := decoded["test-rule-2"]
	if !ok {
		t.Fatalf("Expected test-rule-2 in output, got keys: %v", mapKeys(decoded))
	}
	if rule2[0].IsFiring != 0 || rule2[1].IsFiring != 1 {
		t.Errorf("Expected rule-2 to flip from 0 to 1, got %+v", rule2)
	}
}

func TestAlertRuleStateHandler_PreservesRuleMapWithClientTimezone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"timestamp": 1718000000,
			"window": 60,
			"alert_rules": [{"rule_id": "test-rule", "state": "firing"}]
		}`))
	}))
	defer server.Close()

	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	result, _, err := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))(
		context.Background(), req, AlertRuleStateRequest{
			StartTime: ts(1718000000),
			EndTime:   ts(1718000001),
			Step:      60,
		},
	)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	decoded := decodeAlertRuleStateResult(t, result)
	if len(decoded) != 1 {
		t.Fatalf("Expected only the rule-ID entry, got keys: %v", mapKeys(decoded))
	}
	if got := decoded["test-rule"][0].TimestampLocal; got != "2024-06-10T11:43:20+05:30" {
		t.Fatalf("Expected local timestamp, got %q", got)
	}
}

func TestAlertRuleStateHandler_ForwardsFilters(t *testing.T) {
	var mu sync.Mutex
	var captured url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		captured = r.URL.Query()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"timestamp": 1718000000, "window": 60, "alert_rules": []}`))
	}))
	defer server.Close()

	handler := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))

	args := AlertRuleStateRequest{
		AlertGroupID:   "group-7",
		RuleName:       ".*latency.*",
		AlertGroupName: ".*api.*",
		LabelFilters:   "env=prod,team=core",
		State:          "firing",
		StartTime:      ts(1718000000),
		EndTime:        ts(1718000000 + 60),
		Step:           60,
	}

	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	expected := map[string]string{
		"alert_group_id":   "group-7",
		"rule_name":        ".*latency.*",
		"alert_group_name": ".*api.*",
		"label_filters":    "env:prod,team:core",
		"state":            "firing",
	}
	for key, want := range expected {
		if got := captured.Get(key); got != want {
			t.Errorf("Expected query param %s=%q, got %q", key, want, got)
		}
	}
}

func TestLabelFiltersQuery(t *testing.T) {
	accepted := map[string]string{
		"cluster=a":                 "cluster:a",
		"cluster:a":                 "cluster:a",
		`cluster="a"`:               "cluster:a",
		" env = prod , team=core ":  "env:prod,team:core",
		"instance=host:9090":        "instance:host:9090",
		"service.name=checkout-api": "service.name:checkout-api",
		"":                          "",
	}
	for in, want := range accepted {
		got, err := labelFiltersQuery(in)
		if err != nil || got != want {
			t.Errorf("labelFiltersQuery(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`cluster=~"a|b|c"`, "cluster!=a", "cluster!~a", "cluster=a|b", "cluster", "=a", "cluster=", "a=1,,b=2"} {
		_, err := labelFiltersQuery(in)
		if err == nil {
			t.Errorf("labelFiltersQuery(%q) accepted, want error", in)
			continue
		}
		if !strings.Contains(err.Error(), "e.g. cluster=prod,env=staging") {
			t.Errorf("labelFiltersQuery(%q) error %q does not show the expected form", in, err)
		}
	}
}

func TestAlertRuleStateHandler_OmitsAbsentFilters(t *testing.T) {
	var mu sync.Mutex
	var captured url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		captured = r.URL.Query()
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"timestamp": 1, "window": 60, "alert_rules": []}`))
	}))
	defer server.Close()

	handler := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))

	// No filters set — only the always-present timestamp/window should be in the query.
	if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
	}); err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	for _, key := range []string{"alert_group_id", "rule_name", "alert_group_name", "label_filters", "state"} {
		if captured.Has(key) {
			t.Errorf("Expected %s to be absent from query when filter not set, got %q", key, captured.Get(key))
		}
	}

	for _, key := range []string{"timestamp", "window"} {
		if !captured.Has(key) {
			t.Errorf("Expected %s to always be present in query", key)
		}
	}
}

func TestAlertRuleStateHandler_SetsAuthHeader(t *testing.T) {
	var mu sync.Mutex
	var sawXLast9, sawAuthorization bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Header.Get("X-LAST9-API-TOKEN") != "" {
			sawXLast9 = true
		}
		if r.Header.Get("Authorization") != "" {
			sawAuthorization = true
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"timestamp": 1, "window": 60, "alert_rules": []}`))
	}))
	defer server.Close()

	handler := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))

	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if !sawXLast9 {
		t.Errorf("Expected X-LAST9-API-TOKEN header to be set")
	}
	if sawAuthorization {
		t.Errorf("Authorization header should not be set; codebase convention is X-LAST9-API-TOKEN only")
	}
}

func TestAlertRuleStateHandler_ValidationErrors(t *testing.T) {
	handler := NewAlertRuleStateHandler(http.DefaultClient, newAlertRuleStateTestConfig("http://unused"))

	cases := []struct {
		name string
		args AlertRuleStateRequest
		want string
	}{
		{
			name: "start equals end",
			args: AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000000), Step: 60},
			want: "start_time must be less than end_time",
		},
		{
			name: "start equals end in different formats",
			args: AlertRuleStateRequest{StartTime: "2024-06-10T06:13:20Z", EndTime: ts(1718000000), Step: 60},
			want: "start_time must be less than end_time",
		},
		{
			name: "non-positive step",
			args: AlertRuleStateRequest{StartTime: ts(1718000000), EndTime: ts(1718000100), Step: -1},
			want: "step must be greater than 0",
		},
		{
			// Regression: endpoints near ±2^63 (float64-representable,
			// so they survive the SDK decode round-trip) made end-start wrap
			// negative, which bypassed the sample cap.
			name: "subtraction overflow near int64 bounds",
			args: AlertRuleStateRequest{StartTime: "-9223372036854774000", EndTime: "9223372036854774000", Step: 1000000000},
			want: "before 2000-01-01",
		},
		{
			name: "sample count overflow at MaxInt64 span",
			args: AlertRuleStateRequest{StartTime: ts(earliestAlertTime), EndTime: ts(math.MaxInt64), Step: 1},
			want: "is in the future",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tc.args)
			if err != nil {
				t.Fatalf("Expected IsError result, got transport error: %v", err)
			}
			if result == nil || !result.IsError {
				t.Fatalf("Expected IsError=true, got %+v", result)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Errorf("Expected message containing %q, got %q", tc.want, text)
			}
		})
	}
}

func TestAlertRuleStateHandler_APIError(t *testing.T) {
	// Reserve a port by binding then closing the listener — guarantees connection-refused.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve port: %v", err)
	}
	addr := ln.Addr().String()
	ln.Close()

	handler := NewAlertRuleStateHandler(&http.Client{Timeout: 2 * time.Second}, newAlertRuleStateTestConfig("http://"+addr))

	_, _, err = handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
	})
	if err == nil {
		t.Fatalf("Expected API error for closed port")
	}
}

// A sample whose body is missing or malformed must fail the call, not read as
// "no rule firing" and fake a resolved transition.
func TestAlertRuleStateHandler_RejectsMissingOrMalformedSample(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"valid_empty_list", http.StatusOK, `{"alert_rules":[]}`, false},
		{"empty_200", http.StatusOK, "", true},
		{"empty_204", http.StatusNoContent, "", true},
		{"empty_object", http.StatusOK, `{}`, true},
		{"null_rules", http.StatusOK, `{"alert_rules":null}`, true},
		{"trailing_garbage", http.StatusOK, `{"alert_rules":[]}broken`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/alerts/monitor/history") {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if r.URL.Query().Get("timestamp") == "1718000000" {
					_, _ = w.Write([]byte(`{"alert_rules":[{"rule_id":"r","state":"firing"}]}`))
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			handler := NewAlertRuleStateHandler(server.Client(), newAlertRuleStateTestConfig(server.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(1718000000), EndTime: ts(1718000060), Step: 60,
			})
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "sample at timestamp 1718000060") {
					t.Fatalf("want error naming the failed sample, got err=%v result=%+v", err, result)
				}
				return
			}
			if err != nil || result.IsError {
				t.Fatalf("want success, got err=%v result=%+v", err, result)
			}
		})
	}
}

func TestAlertRuleStateHandler_DefaultStepWhenOmitted(t *testing.T) {
	srv, seen := sampledTimestamps(t)
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	// 24h window -> default step = ceil(86400/24) = 3600s -> 25 samples ending at end_time.
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718086400),
	})
	if err != nil || result.IsError {
		t.Fatalf("unexpected failure: err=%v result=%+v", err, result)
	}
	if n := len(seen()); n != 25 {
		t.Fatalf("sampled %d points with omitted step, want 25", n)
	}
}

// Each sample looks back from its timestamp, so a default schedule that stops
// short of end_time silently drops the tail of the window.
func TestAlertRuleStateHandler_DefaultStepSamplesEndTime(t *testing.T) {
	const (
		start = int64(1718000000)
		hour  = MaxAlertsMonitorWindowSeconds
	)
	cases := []struct {
		name       string
		span, step int64
	}{
		{"default 59s", 59, 0},
		{"default 1000s", 1000, 0},
		{"default 24h", 24 * hour, 0},
		{"default 24h unaligned", 24*hour + 1000, 0},
		{"default 3d unaligned", 72*hour + 1, 0},
		{"default 99h", 99 * hour, 0},
		{"default 99h unaligned", 99*hour + 1, 0},
		{"default 7d", 168 * hour, 0},
		{"aligned hourly step", 24 * hour, hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := sampledTimestamps(t)
			handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(start), EndTime: ts(start + tc.span), Step: tc.step,
			})
			if err != nil || result.IsError {
				t.Fatalf("unexpected failure: err=%v result=%+v", err, result)
			}
			got := seen()
			if len(got) > alertRuleStateMaxPoints {
				t.Fatalf("sampled %d points, want at most %d", len(got), alertRuleStateMaxPoints)
			}
			first, _ := strconv.ParseInt(got[0], 10, 64)
			last, _ := strconv.ParseInt(got[len(got)-1], 10, 64)
			if first != start || last != start+tc.span {
				t.Errorf("sampled %d..%d, want %d..%d", first, last, start, start+tc.span)
			}
		})
	}
}

// Each sample looks back at most MaxAlertsMonitorWindowSeconds, so a wider step
// leaves unobserved gaps: the default stays within it until the sample cap forces
// more, and any step past it carries a note.
func TestAlertRuleStateHandler_StepBeyondLookbackIsNoted(t *testing.T) {
	const hour = MaxAlertsMonitorWindowSeconds
	cases := []struct {
		name        string
		span, step  int64
		wantSamples int
		wantNote    bool
	}{
		{"default 24h", 24 * hour, 0, 25, false},
		{"default 3d keeps full coverage", 72 * hour, 0, 73, false},
		{"default 99h", 99 * hour, 0, 100, false},
		{"default 100h needs more than the sample cap", 100 * hour, 0, 100, true},
		{"default 7d hits sample cap", 168 * hour, 0, 100, true},
		{"step at lookback", 10 * hour, hour, 11, false},
		{"step past lookback", 10 * (hour + 1), hour + 1, 11, true},
		{"coarsened past lookback", 168 * hour, 60, 100, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := sampledTimestamps(t)
			handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
				StartTime: ts(1718000000), EndTime: ts(1718000000 + tc.span), Step: tc.step,
			})
			if err != nil || result.IsError {
				t.Fatalf("unexpected failure: err=%v result=%+v", err, result)
			}
			if n := len(seen()); n != tc.wantSamples {
				t.Errorf("sampled %d points, want %d", n, tc.wantSamples)
			}
			var note string
			if len(result.Content) > 1 {
				note = result.Content[1].(*mcp.TextContent).Text
			}
			if got := strings.Contains(note, "firings between samples are missed"); got != tc.wantNote {
				t.Errorf("lookback-gap note present = %v, want %v; note %q", got, tc.wantNote, note)
			}
		})
	}
}

func TestAlertRuleStateHandler_AutoCoarsensStepAboveMaxPoints(t *testing.T) {
	srv, seen := sampledTimestamps(t)
	handler := NewAlertRuleStateHandler(srv.Client(), newAlertRuleStateTestConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, AlertRuleStateRequest{
		StartTime: ts(1718000000), EndTime: ts(1718000000 + 60*200), Step: 60,
	})
	if err != nil || result.IsError {
		t.Fatalf("unexpected failure: err=%v result=%+v", err, result)
	}
	if n := len(seen()); n > alertRuleStateMaxPoints {
		t.Fatalf("sampled %d points, want at most %d", n, alertRuleStateMaxPoints)
	}
	if len(result.Content) != 2 {
		t.Fatalf("expected adjustment note in Content[1], got %d blocks", len(result.Content))
	}
	if note := result.Content[1].(*mcp.TextContent).Text; !strings.Contains(note, "step was increased from 60 to 122 seconds") {
		t.Errorf("unexpected adjustment note: %q", note)
	}
}

func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
