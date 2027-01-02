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
	if len(detail.SetupGaps) == 0 {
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
	if !strings.Contains(strings.Join(detail.SetupGaps, " "), "slack channel is unset") {
		t.Fatalf("setup gaps = %v", detail.SetupGaps)
	}
}

func TestGet_SetupGapsAndGraphSummarySkeleton(t *testing.T) {
	t.Run("empty nodes and edges", func(t *testing.T) {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"aut_empty","name":"Empty","graph":{"nodes":[],"edges":[]}}`)
		})
		detail, err := GetLoop(context.Background(), c, "aut_empty")
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.SetupGaps) != 1 || !strings.Contains(detail.SetupGaps[0], "graph is empty") {
			t.Fatalf("setup gaps = %v", detail.SetupGaps)
		}
	})

	t.Run("placeholders and empty delivery fields", func(t *testing.T) {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"aut_gaps","name":"Gaps","graph":{
				"nodes":[
					{"id":"t","kind":"trigger","connector":"schedule","trigger":"tick","params":{}},
					{"id":"sl","kind":"connector","connector":"slack","action":"post_message","params":{"channel":""}},
					{"id":"em","kind":"connector","connector":"last9_email","action":"send","params":{"to":"replace-with-recipient-email"}},
					{"id":"gh","kind":"connector","connector":"github","action":"open_pr","params":{"repo":""}}
				],
				"edges":[{"id":"e1","source":"t","target":"sl"}],
				"config":{"repo":"replace-with-github-repository"}
			}}`)
		})
		detail, err := GetLoop(context.Background(), c, "aut_gaps")
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(detail.SetupGaps, " | ")
		for _, want := range []string{"slack channel is unset", "email recipient is unset", "github repository is unset", "config.repo is unset"} {
			if !strings.Contains(joined, want) {
				t.Errorf("setup gaps missing %q: %s", want, joined)
			}
		}
	})

	t.Run("placeholder gaps are in key order", func(t *testing.T) {
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"aut_order","name":"Order","graph":{
				"nodes":[
					{"id":"t","kind":"trigger","connector":"webhook","params":{"d":"replace-with-d","b":"replace-with-b","c":"replace-with-c","a":"replace-with-a"}}
				],
				"config":{"z":"replace-with-z","x":"replace-with-x","y":"replace-with-y","w":"replace-with-w"}
			}}`)
		})
		want := strings.Join([]string{
			"node t a is unset (replace-with-a)",
			"node t b is unset (replace-with-b)",
			"node t c is unset (replace-with-c)",
			"node t d is unset (replace-with-d)",
			"config.w is unset (replace-with-w)",
			"config.x is unset (replace-with-x)",
			"config.y is unset (replace-with-y)",
			"config.z is unset (replace-with-z)",
		}, " | ")
		for i := 0; i < 20; i++ {
			detail, err := GetLoop(context.Background(), c, "aut_order")
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(detail.SetupGaps, " | "); got != want {
				t.Fatalf("setup gaps =\n%s\nwant\n%s", got, want)
			}
		}
	})

	t.Run("long prompt is cut on a rune boundary", func(t *testing.T) {
		prompt := "a" + strings.Repeat("€", 100)
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"aut_prompt","name":"Prompt","graph":{
				"nodes":[{"id":"ai","kind":"connector","connector":"llm","prompt":"`+prompt+`"}]
			}}`)
		})
		detail, err := GetLoop(context.Background(), c, "aut_prompt")
		if err != nil {
			t.Fatal(err)
		}
		var summary struct {
			Nodes []struct {
				Prompt string `json:"prompt"`
			} `json:"nodes"`
		}
		if err := json.Unmarshal(detail.Graph, &summary); err != nil {
			t.Fatalf("graph = %s: %v", detail.Graph, err)
		}
		want := "a" + strings.Repeat("€", 79) + "…"
		if len(summary.Nodes) != 1 || summary.Nodes[0].Prompt != want {
			t.Fatalf("prompt = %q, want %q", summary.Nodes[0].Prompt, want)
		}
	})

	t.Run("large graph falls back to non-empty skeleton", func(t *testing.T) {
		bigVal := strings.Repeat("a", 9000)
		c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"aut_big","name":"Big","graph":{
				"nodes":[
					{"id":"t","kind":"trigger","connector":"schedule","trigger":"tick","params":{"blob":"`+bigVal+`"}},
					{"id":"sl","kind":"connector","connector":"slack","action":"post_message","params":{"channel":"#ops","api_token":"sekrit"}}
				],
				"edges":[{"id":"e1","source":"t","target":"sl"}]
			}}`)
		})
		detail, err := GetLoop(context.Background(), c, "aut_big")
		if err != nil {
			t.Fatal(err)
		}
		var summary struct {
			Nodes []map[string]any `json:"nodes"`
			Edges []map[string]any `json:"edges"`
		}
		if err := json.Unmarshal(detail.Graph, &summary); err != nil {
			t.Fatalf("graph = %s: %v", detail.Graph, err)
		}
		if len(summary.Nodes) != 2 || len(summary.Edges) != 1 {
			t.Fatalf("summary = %s", detail.Graph)
		}
		if strings.Contains(string(detail.Graph), "sekrit") {
			t.Fatalf("summary leaked secret: %s", detail.Graph)
		}
	})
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
			if len(graph.Nodes) != 2 || graph.Nodes[1]["id"] != "n2" {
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
	items, err := ListTemplates(context.Background(), c, ListTemplatesOptions{Capability: "investigation"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Slug != "investigate-last9-alert" || len(items[0].RequiredParams) != 1 || items[0].RequiredParams[0].Name != "slack_channel" {
		t.Fatalf("items = %+v", items)
	}
}

func TestListTemplates_DecodesTypedInputsConnectorsAndFiltersUnavailable(t *testing.T) {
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
			"graph":{"nodes":[{"connector":"schedule"},{"connector":"github"},{"connector":"schedule"}]},
			"inputs":[
				{"name":"repository","type":"string","required":true,"example":"octo-org/octo-repo"},
				{"name":"slackChannel","type":"slack_channel","required":false,"example":"#security"},
				{"name":"emailRecipients","type":"email","required":false},
				{"name":"prMode","type":"pr_mode","required":false,"default":"auto_if_connected","options":["off","ready","auto_if_connected"]}
			]
		},{
			"slug":"pagerduty-demo",
			"name":"Unavailable starter",
			"category":"Paging",
			"available":false,
			"reason":"Connector pagerduty is not enabled"
		}]}`)
	})
	items, err := ListTemplates(context.Background(), c, ListTemplatesOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Slug != "cve-fix-pr" {
		t.Fatalf("default items = %+v", items)
	}
	got := items[0]
	if got.Capability != "Remediation" || got.Available == nil || !*got.Available || got.Reason != "Needs Last9 AI" {
		t.Fatalf("template = %+v", got)
	}
	if strings.Join(got.Connectors, ",") != "github,schedule" {
		t.Fatalf("connectors = %v", got.Connectors)
	}
	if len(got.RequiredParams) != 1 || got.RequiredParams[0].Name != "repository" || got.RequiredParams[0].Type != "string" {
		t.Fatalf("required = %+v", got.RequiredParams)
	}
	if len(got.OptionalParams) != 3 || got.OptionalParams[2].Default != "auto_if_connected" || len(got.OptionalParams[2].Options) != 3 {
		t.Fatalf("optional = %+v", got.OptionalParams)
	}

	all, err := ListTemplates(context.Background(), c, ListTemplatesOptions{IncludeUnavailable: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("include_unavailable items = %+v", all)
	}
}

func TestFetchReadiness_BestEffort(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case orgPrefix + "/loops/connectors":
			_, _ = io.WriteString(w, `{"connectors":[{"slug":"slack","connected":true},{"slug":"github","connected":false},{"slug":"last9","connected":true}]}`)
		case orgPrefix + "/slack/channels":
			_, _ = io.WriteString(w, `{"channels":[{"id":"C1"},{"id":"C2"}]}`)
		case orgPrefix + "/github/installation/repositories":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		default:
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
		}
	})
	r := FetchReadiness(context.Background(), c)
	if strings.Join(r.ConnectedConnectors, ",") != "last9,slack" {
		t.Fatalf("connected = %v", r.ConnectedConnectors)
	}
	if r.SlackChannelsCount == nil || *r.SlackChannelsCount != 2 {
		t.Fatalf("slack_channels_count = %v", r.SlackChannelsCount)
	}
	if r.GitHubReposCount == nil || *r.GitHubReposCount != 0 {
		t.Fatalf("github_repos_count = %v", r.GitHubReposCount)
	}
	if len(r.Unavailable) != 0 {
		t.Fatalf("unavailable = %v", r.Unavailable)
	}
}

func TestFetchReadiness_FailedLookupsAreNamed(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case orgPrefix + "/loops/connectors":
			w.WriteHeader(http.StatusInternalServerError)
		case orgPrefix + "/slack/channels":
			w.WriteHeader(http.StatusBadGateway)
		case orgPrefix + "/github/installation/repositories":
			_, _ = io.WriteString(w, `{"repositories":[]}`)
		default:
			t.Errorf("unexpected path = %q", r.URL.Path)
			http.Error(w, "unexpected path", http.StatusBadRequest)
		}
	})
	r := FetchReadiness(context.Background(), c)
	if r.ConnectedConnectors != nil || r.SlackChannelsCount != nil {
		t.Fatalf("failed lookups must stay nil: %+v", r)
	}
	if got := strings.Join(r.Unavailable, ","); got != "connected_connectors,slack_channels_count" {
		t.Fatalf("unavailable = %q", got)
	}
}

func TestFetchReadiness_NoConnectorsIsEmptyNotNil(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case orgPrefix + "/loops/connectors":
			_, _ = io.WriteString(w, `{"connectors":[]}`)
		default:
			_, _ = io.WriteString(w, `{}`)
		}
	})
	r := FetchReadiness(context.Background(), c)
	if r.ConnectedConnectors == nil || len(r.ConnectedConnectors) != 0 {
		t.Fatalf("connected = %#v", r.ConnectedConnectors)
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

// The API reports a refusal as a string or as an object under "error"; either way the
// message is its text, never the raw JSON body.
func TestRejectionOf_ErrorShapes(t *testing.T) {
	cases := []struct {
		body, wantMessage, wantCode string
	}{
		{`{"error":"forbidden"}`, "forbidden", ""},
		{`{"error":{"code":"no_role","message":"viewer cannot test"}}`, "viewer cannot test", "no_role"},
		{`{"code":"no_role","message":"viewer cannot test"}`, "viewer cannot test", "no_role"},
		{`plain text refusal`, "plain text refusal", ""},
	}
	for _, tc := range cases {
		t.Run(tc.body, func(t *testing.T) {
			rejection, ok := RejectionOf(&utils.UpstreamHTTPError{StatusCode: http.StatusForbidden, Body: tc.body})
			if !ok {
				t.Fatal("RejectionOf did not recognise a 403")
			}
			if rejection.Message != tc.wantMessage || rejection.Code != tc.wantCode {
				t.Fatalf("rejection = %+v, want message %q code %q", rejection, tc.wantMessage, tc.wantCode)
			}
		})
	}
}

func TestRejectionOf_RedactsSecretsHiddenByJSONEscapes(t *testing.T) {
	err := &utils.UpstreamHTTPError{StatusCode: http.StatusConflict, Body: `{"error":{"code":"x",` +
		`"message":"see https:\/\/internal.example\/x \u0042earer abc.def.ghi-secret",` +
		`"field":"https:\/\/internal.example\/field"}}`}
	rejection, ok := RejectionOf(err)
	if !ok {
		t.Fatal("RejectionOf did not recognise a 409")
	}
	for _, leak := range []string{"internal.example", "ghi-secret"} {
		if strings.Contains(rejection.Message+rejection.Field, leak) {
			t.Fatalf("rejection leaked %q: %+v", leak, rejection)
		}
	}
	if !strings.HasPrefix(rejection.Message, "see ") {
		t.Fatalf("message = %q, want the readable text kept", rejection.Message)
	}
}
