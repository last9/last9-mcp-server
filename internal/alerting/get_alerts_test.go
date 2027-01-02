package alerting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Integration test for get_alerts tool
func TestGetAlertsHandler_Integration(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)

	handler := NewGetAlertsHandler(http.DefaultClient, *cfg)

	tests := []struct {
		name string
		args GetAlertsArgs
	}{
		{
			name: "Get alerts with default parameters",
			args: GetAlertsArgs{},
		},
		{
			name: "Get alerts with custom timestamp and window",
			args: GetAlertsArgs{
				Timestamp: float64(time.Now().Unix()),
				Window:    1800, // 30 minutes
			},
		},
		{
			name: "Get alerts with 1 hour window",
			args: GetAlertsArgs{
				Window: 3600, // 1 hour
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

			// Try to parse response to verify structure and log summary
			var alertsResponse AlertsResponse
			if err := json.Unmarshal([]byte(text), &alertsResponse); err != nil {
				t.Logf("Integration test successful: alerts retrieved (formatted text response)")
			} else {
				totalAlerts := 0
				for _, rule := range alertsResponse.AlertRules {
					totalAlerts += len(rule.Alerts)
				}
				t.Logf("Integration test successful: %d alert rule(s), %d alert instance(s) (timestamp: %d, window: %ds)",
					len(alertsResponse.AlertRules), totalAlerts, alertsResponse.Timestamp, alertsResponse.Window)
			}
		})
	}
}

func TestGetAlertsHandler_WindowValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		window, _ := strconv.ParseInt(r.URL.Query().Get("window"), 10, 64)
		resp := AlertsResponse{
			Timestamp:  time.Now().Unix(),
			Window:     window,
			AlertRules: []AlertRuleData{},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL: server.URL,
	}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "mock-token",
		ExpiresAt:   time.Now().Add(365 * 24 * time.Hour),
	}
	handler := NewGetAlertsHandler(server.Client(), cfg)

	tests := []struct {
		name        string
		args        GetAlertsArgs
		wantErr     bool
		errContains string
	}{
		{
			name:    "window=1 (API minimum) is accepted",
			args:    GetAlertsArgs{Window: 1},
			wantErr: false,
		},
		{
			name:    "window=900 (default) is accepted",
			args:    GetAlertsArgs{Window: 900},
			wantErr: false,
		},
		{
			name:    "window=3600 (API maximum) is accepted",
			args:    GetAlertsArgs{Window: 3600},
			wantErr: false,
		},
		{
			name:    "window=0 uses default (accepted)",
			args:    GetAlertsArgs{Window: 0},
			wantErr: false,
		},
		{
			name:        "window=3601 exceeds API maximum",
			args:        GetAlertsArgs{Window: 3601},
			wantErr:     true,
			errContains: "window must be between 1 and 3600",
		},
		{
			name:        "window=5400 (90 min) exceeds API maximum",
			args:        GetAlertsArgs{Window: 5400},
			wantErr:     true,
			errContains: "window must be between 1 and 3600",
		},
		{
			name:        "window=86400 far exceeds API maximum",
			args:        GetAlertsArgs{Window: 86400},
			wantErr:     true,
			errContains: "window must be between 1 and 3600",
		},
		{
			name:        "lookback_minutes=61 exceeds max",
			args:        GetAlertsArgs{LookbackMinutes: 61},
			wantErr:     true,
			errContains: "lookback_minutes must be between 1 and 60",
		},
		{
			name:    "lookback_minutes=60 (API maximum) is accepted",
			args:    GetAlertsArgs{LookbackMinutes: 60},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error but got nil")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Fatalf("error %q does not contain %q", err.Error(), tt.errContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestGetAlertsHandler_TimeParameterPrecedence(t *testing.T) {
	type capturedRequest struct {
		timestamp int64
		window    int64
	}

	var captured []capturedRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts, _ := strconv.ParseInt(r.URL.Query().Get("timestamp"), 10, 64)
		window, _ := strconv.ParseInt(r.URL.Query().Get("window"), 10, 64)
		captured = append(captured, capturedRequest{
			timestamp: ts,
			window:    window,
		})

		resp := AlertsResponse{
			Timestamp:  ts,
			Window:     window,
			AlertRules: []AlertRuleData{},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL: server.URL,
	}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "mock-token",
		ExpiresAt:   time.Now().Add(365 * 24 * time.Hour),
	}

	handler := NewGetAlertsHandler(server.Client(), cfg)

	tests := []struct {
		name            string
		args            GetAlertsArgs
		expectedWindow  int64
		expectedTSExact int64
	}{
		{
			name: "lookback_minutes maps to window",
			args: GetAlertsArgs{
				LookbackMinutes: 30,
			},
			expectedWindow: 1800,
		},
		{
			name: "window takes precedence over lookback",
			args: GetAlertsArgs{
				Window:          1200,
				LookbackMinutes: 30,
			},
			expectedWindow: 1200,
		},
		{
			name: "explicit timestamp and window take precedence",
			args: GetAlertsArgs{
				Timestamp:       1700000000,
				Window:          1500,
				LookbackMinutes: 30,
			},
			expectedWindow:  1500,
			expectedTSExact: 1700000000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(captured)
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, tt.args)
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}

			if len(captured) != before+1 {
				t.Fatalf("expected one captured request, got %d", len(captured)-before)
			}

			got := captured[len(captured)-1]
			if got.window != tt.expectedWindow {
				t.Fatalf("window = %d, want %d", got.window, tt.expectedWindow)
			}

			if tt.expectedTSExact != 0 {
				if got.timestamp != tt.expectedTSExact {
					t.Fatalf("timestamp = %d, want %d", got.timestamp, tt.expectedTSExact)
				}
				return
			}

			now := time.Now().Unix()
			if got.timestamp < now-10 || got.timestamp > now+10 {
				t.Fatalf("timestamp = %d, expected near now (%d)", got.timestamp, now)
			}
		})
	}
}

func TestGetAlertsHandler_FormatsAlertInstanceLabelHash(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(AlertsResponse{
			Timestamp: 1700000000,
			Window:    3600,
			AlertRules: []AlertRuleData{{
				RuleID: "rule-1",
				Alerts: []AlertInstance{
					{LabelHash: "instance-hash"},
					{},
				},
			}},
		})
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{
		AccessToken: "mock-token",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	result, _, err := NewGetAlertsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetAlertsArgs{Window: 3600})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := utils.GetTextContent(t, result)
	if !strings.Contains(text, "      Label Hash: instance-hash\n") {
		t.Fatalf("formatted response does not expose alert instance label hash:\n%s", text)
	}
	if strings.Contains(text, "Label Hash: \n") {
		t.Fatalf("formatted response emitted an empty label hash:\n%s", text)
	}
}

func TestGetAlertsHandler_TimeISOPrecedence(t *testing.T) {
	expectedUnix := int64(1770649445) // 2026-02-09T15:04:05Z
	var receivedTimestamp string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedTimestamp = r.URL.Query().Get("timestamp")
		w.Header().Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)
		_, _ = io.WriteString(w, `{"timestamp":1770649445,"window":900,"alert_rules":[]}`)
	}))
	defer server.Close()

	cfg := models.Config{
		APIBaseURL: server.URL,
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}

	handler := NewGetAlertsHandler(server.Client(), cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetAlertsArgs{
		TimeISO:   "2026-02-09T15:04:05Z",
		Timestamp: 1111111111, // deprecated alias should be ignored when time_iso is present
		Window:    900,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if receivedTimestamp != "1770649445" {
		t.Fatalf("expected timestamp query param %d, got %s", expectedUnix, receivedTimestamp)
	}
}

func TestGetAlertsHandler_FutureSnapshot(t *testing.T) {
	now := time.Date(2026, 1, 7, 12, 0, 0, 0, time.UTC)
	pinAlertRuleStateClock(t, now)
	future := now.Add(time.Second)
	for _, tc := range []struct {
		name              string
		args              GetAlertsArgs
		expectedTimestamp int64
		reject            bool
	}{
		{"future ISO beyond clock skew", GetAlertsArgs{TimeISO: now.Add(6 * time.Second).Format(time.RFC3339), Timestamp: float64(now.Unix())}, 0, true},
		{"future Unix beyond clock skew", GetAlertsArgs{Timestamp: float64(now.Add(6 * time.Second).Unix())}, 0, true},
		{"future ISO within clock skew", GetAlertsArgs{TimeISO: future.Format(time.RFC3339)}, future.Unix(), false},
		{"future Unix within clock skew", GetAlertsArgs{Timestamp: float64(future.Unix())}, future.Unix(), false},
		{"current second ISO wins", GetAlertsArgs{TimeISO: now.Add(900 * time.Millisecond).Format(time.RFC3339Nano), Timestamp: float64(future.Unix())}, now.Unix(), false},
		{"current second Unix", GetAlertsArgs{Timestamp: float64(now.Unix())}, now.Unix(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Query().Get("timestamp") != strconv.FormatInt(tc.expectedTimestamp, 10) {
					t.Errorf("unexpected upstream timestamp %s", r.URL.Query().Get("timestamp"))
				}
				_, _ = io.WriteString(w, `{"alert_rules":[]}`)
			}))
			defer server.Close()
			handler := NewGetAlertsHandler(server.Client(), testAlertMutationConfig(server.URL))
			_, _, err := handler(context.Background(), nil, tc.args)
			if tc.reject {
				if err == nil || !strings.Contains(err.Error(), "in the future") || calls.Load() != 0 {
					t.Fatalf("expected future-time error before upstream call, got %v and %d calls", err, calls.Load())
				}
			} else if err != nil || calls.Load() != 1 {
				t.Fatalf("expected current-second snapshot, got %v and %d calls", err, calls.Load())
			}
		})
	}
}

func TestGetAlertsInputSchemaDocumentsSnapshotTimes(t *testing.T) {
	// The schema and the tool description are both served; a historical
	// snapshot must not be told to omit the time fields by either of them.
	const allowance = "up to 5 seconds of clock skew"
	const currentOnly = "omit both only for a current-time snapshot"
	schema := GetAlertsInputSchema()
	for _, name := range []string{"time_iso", "timestamp"} {
		description := schema.Properties[name].Description
		if !strings.Contains(description, allowance) || !strings.Contains(description, currentOnly) {
			t.Errorf("%s description does not explain the upper bound and current-time default: %q", name, description)
		}
		if !strings.Contains(prompts.GetAlertsDescription, "- "+name+": ") || !strings.Contains(prompts.GetAlertsDescription, currentOnly) {
			t.Errorf("tool description does not give %s the current-time-only default", name)
		}
	}
	if !strings.Contains(prompts.GetAlertsDescription, allowance) {
		t.Errorf("tool description does not explain the clock-skew allowance")
	}
}

func TestGetAlertsDescriptionGuidesIntervalRequests(t *testing.T) {
	// Models see only the description: a bounded interval needs a worked
	// end-plus-duration example, and an over-limit single snapshot needs an
	// explicit no-call rule, or they shorten or split the interval.
	example := regexp.MustCompile(`between (\d\d:\d\d) and (\d\d:\d\d) UTC → ` + "`" + `\{"time_iso":"([^"]+)","window":(\d+)\}` + "`").
		FindStringSubmatch(prompts.GetAlertsDescription)
	if example == nil {
		t.Fatal("tool description has no bounded-interval time_iso/window example")
	}
	start, _ := time.Parse("15:04", example[1])
	end, _ := time.Parse("15:04", example[2])
	snapshot, err := time.Parse(time.RFC3339, example[3])
	window, _ := strconv.Atoi(example[4])
	if err != nil || snapshot.Format("15:04") != example[2] || window != int(end.Sub(start).Seconds()) || window > MaxAlertsMonitorWindowSeconds {
		t.Errorf("example %q must end time_iso at %s and set window to the interval in seconds", example[0], example[2])
	}
	for _, want := range []string{
		// A past interval within the limit must read as one plain call, or
		// models narrate the limit before the call or skip it entirely.
		"now or in any past interval up to 1 hour: always one call",
		"single snapshot longer than 1 hour",
		"do not call `get_alerts`",
		"explain the 3600-second limit instead of shortening or splitting the interval",
	} {
		if !strings.Contains(prompts.GetAlertsDescription, want) {
			t.Errorf("tool description does not contain %q", want)
		}
	}
}

func TestGetAlertsHandler_InvalidTimeISO(t *testing.T) {
	cfg := models.Config{
		APIBaseURL: "http://example.com",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}

	handler := NewGetAlertsHandler(http.DefaultClient, cfg)
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetAlertsArgs{
		TimeISO: "2026/02/09 15:04:05",
	})
	if err == nil {
		t.Fatalf("expected error for invalid time_iso, got nil")
	}
}

func TestGetAlertsHandler_FormatsClaim(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"timestamp":1700000000,"window":900,"alert_rules":[
			{"rule_id":"claimed","claim":{"owner_user_id":"u1","owner_name":"Ada","owner_email":"ada@example.com","claimed_by_user_id":"u2","claimed_at":1700000100,"muted_until":1700003600}},
			{"rule_id":"unclaimed"}]}`)
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL}
	cfg.TokenManager = &auth.TokenManager{AccessToken: "mock-token", ExpiresAt: time.Now().Add(time.Hour)}
	result, _, err := NewGetAlertsHandler(server.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetAlertsArgs{})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := utils.GetTextContent(t, result)
	claimed, unclaimed, _ := strings.Cut(text, "Alert Rule 2:")
	for _, want := range []string{
		"  Claim:\n", "    Owner User ID: u1\n", "    Owner Name: Ada\n", "    Owner Email: ada@example.com\n",
		"    Claimed By User ID: u2\n", "    Claimed At: 2023-11-14 22:15:00 UTC\n", "    Muted Until: 2023-11-14 23:13:20 UTC\n",
	} {
		if !strings.Contains(claimed, want) {
			t.Errorf("claimed rule output missing %q:\n%s", want, claimed)
		}
	}
	if strings.Contains(unclaimed, "Claim:") {
		t.Errorf("unclaimed rule must not show a claim:\n%s", unclaimed)
	}
}

func TestGetAlertsProjectsClaimTimesIntoCallerTimezone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"timestamp":1700000000,"window":900,"alert_rules":[{"rule_id":"claimed","claim":{"claimed_at":1700000100,"muted_until":1700003600}}]}`)
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL, TokenManager: &auth.TokenManager{AccessToken: "mock-token", ExpiresAt: time.Now().Add(time.Hour)}}
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	result, _, err := NewGetAlertsHandler(server.Client(), cfg)(context.Background(), req, GetAlertsArgs{})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := utils.GetTextContent(t, result)
	for _, want := range []string{
		"Claimed At Local: 2023-11-15T03:45:00+05:30",
		"Muted Until Local: 2023-11-15T04:43:20+05:30",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}

func TestGetAlertsDisplaysScopedClaimMuteDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"timestamp":1767225600,"window":900,"alert_rules":[{"rule_id":"claimed","claim":{"muted_until":1767229200},"alerts":[{"label_hash":"instance","claim":{"owner_name":"Ada","muted_until":1767232800}}]}]}`)
	}))
	defer server.Close()

	cfg := models.Config{APIBaseURL: server.URL, TokenManager: &auth.TokenManager{AccessToken: "mock-token", ExpiresAt: time.Now().Add(time.Hour)}}
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: mcp.Meta{"last9/client-timezone": "Asia/Kolkata"}}}
	result, _, err := NewGetAlertsHandler(server.Client(), cfg)(context.Background(), req, GetAlertsArgs{})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	text := utils.GetTextContent(t, result)
	for _, want := range []string{
		"Muted Until: 2026-01-01 01:00:00 UTC",
		"muted until 2026-01-01 02:00:00 UTC",
		"muted until local 2026-01-01T07:30:00+05:30",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
}

func TestGetAlertsHandler_ShowsReassignIdentity(t *testing.T) {
	const groupID = "11111111-2222-4333-8444-555555555555"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"timestamp":1700000000,"window":900,"alert_rules":[{"alert_group_id":"`+groupID+`","alert_group_name":"checkout","rule_id":"rule-1","rule_type":"static","claim":{"owner_user_id":"u1","claimed_by_user_id":"u1","claimed_at":1700000000,"muted_until":0}}]}`)
	}))
	defer server.Close()

	result, _, err := NewGetAlertsHandler(server.Client(), testAlertMutationConfig(server.URL))(context.Background(), nil, GetAlertsArgs{})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(result)
	for _, want := range []string{groupID, "rule-1", "static"} {
		if !strings.Contains(text, want) {
			t.Errorf("get_alerts output missing reassign_alert identity field %q:\n%s", want, text)
		}
	}
}

func TestGetAlertsStateFiltersInstancesBeforeGrouping(t *testing.T) {
	for _, tc := range []struct {
		name, state, wantRuleState string
		wantInstances              int
		invalid                    bool
	}{
		{"empty direct-handler state is omission", "", "firing", 2, false},
		{"firing", "firing", "firing", 1, false},
		{"normal", "normal", "normal", 1, false},
		{"pending is invalid", "pending", "", 0, true},
		{"resolved is invalid", "resolved", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				q := r.URL.Query()
				state := q.Get("state")
				if q.Has("state") != (tc.state != "") || state != tc.state {
					t.Errorf("unexpected query %v", q)
				}
				if q.Get("timestamp") != "1700000000" || q.Get("window") != "60" {
					t.Errorf("changed window or evaluation time: %v", q)
				}
				rule := AlertRuleData{RuleID: "shared-rule", State: "normal"}
				for _, inst := range []AlertInstance{{State: "normal", LabelHash: "first"}, {State: "firing", LabelHash: "second"}} {
					if state != "" && inst.State != state {
						continue
					}
					rule.Alerts = append(rule.Alerts, inst)
					if inst.State == "firing" {
						rule.State = "firing"
					}
				}
				_ = json.NewEncoder(w).Encode(AlertsResponse{Timestamp: 1700000000, Window: 60, AlertRules: []AlertRuleData{rule}})
			}))
			defer srv.Close()
			result, _, err := NewGetAlertsHandler(srv.Client(), alertsMonitorTestConfig(srv.URL))(context.Background(), nil, GetAlertsArgs{State: tc.state, Timestamp: 1700000000, Window: 60})
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "firing or normal") || calls.Load() != 0 {
					t.Fatalf("err=%v upstream calls=%d", err, calls.Load())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out := result.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(out, "Found 1 alert rule(s) with "+strconv.Itoa(tc.wantInstances)+" alert instance(s)") || !strings.Contains(out, "\n  State: "+tc.wantRuleState+"\n") {
				t.Errorf("incorrect instance count or rule state: %s", out)
			}
			for _, state := range []string{"firing", "normal"} {
				if strings.Contains(out, "\n      State: "+state+"\n") != (tc.state == "" || tc.state == state) {
					t.Errorf("unexpected instances for state %q: %s", state, out)
				}
			}
		})
	}
}
func TestGetAlertsInputSchemaRequiresPositiveLimit(t *testing.T) {
	schema := GetAlertsInputSchema()
	limit := schema.Properties["limit"]
	if limit == nil {
		t.Fatal("limit property is missing")
	}
	if limit.Minimum == nil || *limit.Minimum != 1 {
		t.Errorf("limit minimum = %v, want 1", limit.Minimum)
	}
}

func BenchmarkFormatGetAlerts(b *testing.B) {
	const numRules = 50
	const instancesPerRule = 10
	rules := make([]AlertRuleData, numRules)
	for i := range rules {
		instances := make([]AlertInstance, instancesPerRule)
		for j := range instances {
			instances[j] = AlertInstance{
				State:             "firing",
				LabelHash:         "hash-" + strconv.Itoa(i) + "-" + strconv.Itoa(j),
				CurrentValue:      99.1234,
				MetricDegradation: 12.5,
				GroupLabels: map[string]any{
					"service": "checkout",
					"env":     "prod",
					"pod":     "checkout-" + strconv.Itoa(j),
				},
				Annotations: map[string]any{
					"summary":     "High error rate on checkout",
					"description": "Error rate exceeded threshold for 5m",
				},
			}
		}
		rules[i] = AlertRuleData{
			RuleID:         "rule-" + strconv.Itoa(i),
			RuleName:       "High Error Rate " + strconv.Itoa(i),
			AlertGroupName: "Checkout Alerts",
			AlertGroupID:   "group-1",
			State:          "firing",
			Severity:       "breach",
			RuleType:       "static",
			LastFiredAt:    1700000000,
			Since:          1699999000,
			Claim: &AlertClaim{
				OwnerUserID:     "user-1",
				OwnerName:       "On-Call",
				ClaimedByUserID: "user-2",
				ClaimedAt:       1700000000,
			},
			RuleProperties: map[string]any{
				"description": "Triggers when error rate > 5%",
			},
			Alerts: instances,
		}
	}
	resp := AlertsResponse{
		Timestamp:  1700000000,
		Window:     900,
		AlertRules: rules,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, _ := formatGetAlertsResponse(nil, resp, GetAlertsArgs{})
		if len(out) == 0 {
			b.Fatal("empty formatted output")
		}
	}
}
