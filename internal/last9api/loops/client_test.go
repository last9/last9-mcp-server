package loops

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

// orgPrefix mirrors the production APIBaseURL suffix so path assertions pin
// the full last9-api route, not just the part this package appends.
const orgPrefix = "/api/v4/organizations/acme"

func testClient(t *testing.T, handler http.HandlerFunc) *last9api.Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return last9api.NewClient(srv.Client(), models.Config{
		APIBaseURL: srv.URL + orgPrefix,
		TokenManager: &auth.TokenManager{
			AccessToken: "tok",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	})
}

func TestProbeEnabled_NotEnabled(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		// last9-api forwards /loops/* to Automations /api/v1/*, so the
		// collection lives at /loops/loops.
		if r.URL.Path != orgPrefix+"/loops/loops" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error_details":{"code":"LOOPS_NOT_ENABLED"}}`)
	})
	enabled, err := ProbeEnabled(context.Background(), c)
	if enabled || !IsNotEnabled(err) {
		t.Fatalf("enabled=%v err=%v", enabled, err)
	}
	st := StatusResponse(false, err)
	if st.Enabled || st.Reason != "LOOPS_NOT_ENABLED" || st.Message == "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestMapError_RequiresExpectedHTTPStatusAndCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "untyped prose", err: errors.New("LOOPS_NOT_ENABLED")},
		{name: "unauthorized", err: &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized, Body: `{"code":"LOOPS_NOT_ENABLED"}`}},
		{name: "different code", err: &utils.UpstreamHTTPError{StatusCode: http.StatusUnprocessableEntity, Body: `{"code":"OTHER"}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if IsNotEnabled(mapError(tt.err)) {
				t.Fatalf("mapped %v as disabled", tt.err)
			}
		})
	}
}

func TestProbeEnabled_RequiresResponseBody(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	enabled, err := ProbeEnabled(context.Background(), c)
	if enabled || err == nil {
		t.Fatalf("enabled=%v err=%v", enabled, err)
	}
}

func TestList_RejectsOversizedResponse(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"id":"`+strings.Repeat("x", 1<<20)+`"}]`)
	})
	items, err := ListLoops(context.Background(), c, "")
	if items != nil || err == nil {
		t.Fatalf("item count=%d err=%v", len(items), err)
	}
}

func TestList_FiltersAndDecodes(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/loops" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"loops":[
			{"id":"aut1","name":"Prod RCA","status":"draft","enabled":false,"actionMode":"simulated"},
			{"id":"aut2","name":"Other","status":"published","enabled":true,"action_mode":"live"}
		]}`)
	})
	items, err := ListLoops(context.Background(), c, "rca")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ID != "aut1" || items[0].ActionMode != "simulated" || items[0].Enabled {
		t.Fatalf("items = %+v", items)
	}
}

func TestGet_RedactsSecretsAndReportsGaps(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/loops/aut1" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{
			"id":"aut1","name":"RCA","status":"draft","enabled":false,"action_mode":"simulated",
			"graph":{"nodes":[
				{"type":"slack","channel":"","api_token":"sekrit"},
				{"type":"webhook","config":{"url":"https://hooks.example.test/fixture-token"}},
				{"type":"http","headers":[
					{"key":"Authorization","value":"Bearer fixture-token"},
					{"key":"Cookie","value":"session=fixture-secret"},
					{"key":"Accept","value":"application/json"}
				]}
			]}
		}`)
	})
	detail, err := GetLoop(context.Background(), c, "aut1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.ID != "aut1" || len(detail.SetupGaps) == 0 {
		t.Fatalf("detail = %+v", detail)
	}
	var graph map[string]any
	if err := json.Unmarshal(detail.Graph, &graph); err != nil {
		t.Fatal(err)
	}
	nodes := graph["nodes"].([]any)
	for i, secret := range []string{"sekrit", "fixture-token", "Bearer fixture-token"} {
		encoded, err := json.Marshal(nodes[i])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), secret) {
			t.Errorf("node %d contains secret %q: %s", i, secret, encoded)
		}
	}
	httpNode, err := json.Marshal(nodes[2])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(httpNode), "session=fixture-secret") {
		t.Errorf("HTTP node contains cookie credential: %s", httpNode)
	}
	if !strings.Contains(string(httpNode), "application/json") {
		t.Errorf("HTTP node redacted benign header: %s", httpNode)
	}
	if !strings.Contains(strings.Join(detail.SetupGaps, " "), "slack channel") {
		t.Fatalf("setup gaps = %v", detail.SetupGaps)
	}
}

func TestGet_UnwrapsLoopEnvelope(t *testing.T) {
	for _, key := range []string{"loop", "automation", "workflow"} {
		t.Run(key, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != orgPrefix+"/loops/loops/aut_x28jgevi9q9s" {
					t.Errorf("path = %q", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusBadRequest)
					return
				}
				_, _ = io.WriteString(w, `{"`+key+`":{
					"id":"aut_x28jgevi9q9s","name":"Prod RCA","status":"published","enabled":true,"action_mode":"live",
					"graph":{"nodes":[{"id":"n1","type":"trigger"},{"id":"n2","type":"slack","channel":"#ops"}]}
				}}`)
			})
			detail, err := GetLoop(context.Background(), c, "aut_x28jgevi9q9s")
			if err != nil {
				t.Fatal(err)
			}
			if detail.ID != "aut_x28jgevi9q9s" || detail.Name != "Prod RCA" || detail.Status != "published" ||
				!detail.Enabled || detail.ActionMode != "live" {
				t.Fatalf("summary = %+v", detail.Summary)
			}
			if len(detail.SetupGaps) != 0 {
				t.Fatalf("setup gaps = %v", detail.SetupGaps)
			}
			var graph struct {
				Nodes []map[string]any `json:"nodes"`
			}
			if err := json.Unmarshal(detail.Graph, &graph); err != nil {
				t.Fatal(err)
			}
			if len(graph.Nodes) != 2 || graph.Nodes[1]["channel"] != "#ops" {
				t.Fatalf("graph = %s", detail.Graph)
			}
		})
	}
}

func TestGet_DecodesLastRunAtFallback(t *testing.T) {
	tests := []struct {
		name      string
		fieldJSON string
		want      *LastRun
	}{
		{name: "camelCase lastRunAt", fieldJSON: `"lastRunAt":"2026-12-22T08:00:00Z"`, want: &LastRun{StartedAt: "2026-12-22T08:00:00Z"}},
		{name: "snake_case last_run_at", fieldJSON: `"last_run_at":"2026-12-22T08:01:00Z"`, want: &LastRun{StartedAt: "2026-12-22T08:01:00Z"}},
		{name: "null lastRunAt", fieldJSON: `"lastRunAt":null`, want: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"loop":{"id":"aut_1","name":"RCA","status":"published","enabled":false,"actionMode":"simulated",`+tc.fieldJSON+`}}`)
			})
			detail, err := GetLoop(context.Background(), c, "aut_1")
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if detail.LastRun != nil {
					t.Fatalf("LastRun = %+v, want nil", detail.LastRun)
				}
				return
			}
			if detail.LastRun == nil || detail.LastRun.StartedAt != tc.want.StartedAt {
				t.Fatalf("LastRun = %+v, want %+v", detail.LastRun, tc.want)
			}
		})
	}
}

func TestListTemplates_CapabilityFilter(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/templates" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"templates":[
			{"slug":"investigate-last9-alert","name":"Investigate","requiredParams":["slack_channel"],"capability":"investigation"},
			{"slug":"daily-last9-dashboard-report","name":"Report","capability":"report"}
		]}`)
	})
	items, err := ListTemplates(context.Background(), c, "investigation")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Slug != "investigate-last9-alert" || len(items[0].RequiredParams) != 1 {
		t.Fatalf("items = %+v", items)
	}
}

func TestListTemplates_DecodesInputsOptionalParamsAndAvailability(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgPrefix+"/loops/templates" {
			t.Errorf("path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"templates":[{
			"slug":"cve-fix-pr",
			"name":"Watch CVEs, notify Slack & email, and open fix PRs",
			"category":"Remediation",
			"available":true,
			"reason":"Needs Last9 AI",
			"inputs":[
				{"name":"repository","required":true},
				{"name":"slackChannel","required":false},
				{"name":"emailRecipients","required":false},
				{"name":"prMode","required":false}
			]
		}]}`)
	})
	items, err := ListTemplates(context.Background(), c, "Remediation")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	got := items[0]
	if got.Capability != "Remediation" || got.Available == nil || !*got.Available || got.Reason != "Needs Last9 AI" {
		t.Fatalf("template = %+v", got)
	}
	if len(got.RequiredParams) != 1 || got.RequiredParams[0] != "repository" {
		t.Fatalf("required = %v", got.RequiredParams)
	}
	if len(got.OptionalParams) != 3 || got.OptionalParams[0] != "slackChannel" {
		t.Fatalf("optional = %v", got.OptionalParams)
	}
}

func TestDecodeLastRunThrottledAndSkipped(t *testing.T) {
	throttled := decodeLastRun(json.RawMessage(`{"id":"r1","status":"completed","startedAt":"2026-12-22T01:00:00Z","throttled":true,"skipped":true,"skipReason":"Throttled — checkout already ran inside the last 15 minutes."}`))
	if throttled == nil || !throttled.Throttled || !throttled.Skipped || throttled.SkipReason == "" || throttled.StartedAt != "2026-12-22T01:00:00Z" {
		t.Fatalf("throttled last_run = %+v", throttled)
	}

	legacyThrottled := decodeLastRun(json.RawMessage(`{"id":"r2","status":"throttled","skip_reason":"rate limited"}`))
	if legacyThrottled == nil || !legacyThrottled.Throttled || !legacyThrottled.Skipped || legacyThrottled.SkipReason != "rate limited" {
		t.Fatalf("legacyThrottled last_run = %+v", legacyThrottled)
	}

	skipped := decodeLastRun(json.RawMessage(`{"id":"r3","status":"skipped","skip_reason":"no matching alerts"}`))
	if skipped == nil || skipped.Throttled || !skipped.Skipped || skipped.SkipReason != "no matching alerts" {
		t.Fatalf("skipped last_run = %+v", skipped)
	}
}

func TestDecodeLastRunKeepsRunWhenNewFieldsAreMistyped(t *testing.T) {
	got := decodeLastRun(json.RawMessage(`{"id":"r4","status":"completed","started_at":"2026-12-22T01:00:00Z","throttled":"yes","skipped":1,"skip_reason":123}`))
	want := &LastRun{ID: "r4", Status: "completed", StartedAt: "2026-12-22T01:00:00Z"}
	if got == nil || *got != *want {
		t.Fatalf("mistyped last_run = %+v, want %+v", got, want)
	}
}
