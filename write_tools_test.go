package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/writefault"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// writeToolFixture is what one write tool needs to reach its write request: valid
// arguments, and canned answers to the reads it makes first, keyed by path for GETs and
// by "METHOD path" for reads sent with another method (POST lookups).
type writeToolFixture struct {
	args  string
	reads map[string]string
}

// read returns the canned answer for r, and whether r is a read rather than the write.
func (f writeToolFixture) read(r *http.Request) (body string, known, isRead bool) {
	key := r.URL.Path
	if r.Method != http.MethodGet {
		key = r.Method + " " + key
	}
	body, known = f.reads[key]
	return body, known, known || r.Method == http.MethodGet
}

const testDashboard = `{"name":"Checkout","panels":[{"name":"p","version":1,"layout":{"x":0,"y":0,"w":6,"h":6},"visualization":{"type":"stat"},"queries":[{"name":"A","type":"range","expr":"1","telemetry":"metrics","query_type":"promql","legend":{"type":"auto","value":""}}]}]}`

const testAlertRule = `{"primary_indicator":"latency","expression_args":{"latency":{"id":"kpi-1"}},"rule_name":"checkout latency"}`

var ruleOwnedByEntity = map[string]string{"/entities/entity-1/alert-rules/rule-1": `{"id":"rule-1","entity_id":"entity-1"}`}

var writeToolFixtures = map[string]writeToolFixture{
	"add_drop_rule":      {args: `{"name":"drop debug","filters":[{"key":"attributes[\"level\"]","value":"debug","operator":"equals","conjunction":"and"}]}`},
	"add_remapping_rule": {args: `{"rule_type":"logs_map","name":"map service","remap_keys":["attributes[\"app\"]"],"target_attribute":"service"}`},
	"create_dashboard":   {args: `{"dashboard":` + testDashboard + `,"metadata":{"_category":"custom","_type":"metrics"}}`},
	"update_dashboard": {
		args:  `{"id":"dash-1","dashboard":` + testDashboard + `}`,
		reads: map[string]string{"/dashboards/dash-1": `{"dashboard":` + testDashboard + `}`},
	},
	"patch_dashboard": {
		args:  `{"id":"dash-1","ops":[{"op":"set_title","title":"Checkout v2"}]}`,
		reads: map[string]string{"/dashboards/dash-1": `{"dashboard":` + testDashboard + `}`},
	},
	"delete_dashboard": {
		args:  `{"id":"dash-1"}`,
		reads: map[string]string{"/dashboards/dash-1": `{"dashboard":` + testDashboard + `}`},
	},
	"delete_dashboard_snapshot": {args: `{"id":"snap-1"}`},
	"set_dashboard_lock":        {args: `{"id":"dash-1","locked":true}`},
	"create_alert": {
		args:  `{"entity_id":"entity-1","alert_rule":` + testAlertRule + `}`,
		reads: map[string]string{"/entities/entity-1/alert-rules": `{"rules":[]}`},
	},
	"update_alert":     {args: `{"entity_id":"entity-1","id":"rule-1","alert_rule":` + testAlertRule + `}`, reads: ruleOwnedByEntity},
	"patch_alert":      {args: `{"entity_id":"entity-1","id":"rule-1","is_disabled":true}`, reads: ruleOwnedByEntity},
	"delete_alert":     {args: `{"entity_id":"entity-1","id":"rule-1"}`, reads: ruleOwnedByEntity},
	"mute_alert_group": {args: `{"entity_id":"entity-1","until":1900000000}`},
	"create_kpi":       {args: `{"entity_id":"entity-1","name":"checkout latency","query":"histogram_quantile(0.95, rate(http_duration_seconds_bucket[5m]))","unit":"seconds"}`},
	"create_alert_group": {
		args:  `{"name":"checkout alerts"}`,
		reads: map[string]string{"POST /entities/list": `[]`},
	},
	"acknowledge_alert": {
		args:  `{"alert_group_id":"group-1","rule_id":"rule-1","rule_type":"static"}`,
		reads: map[string]string{"/alerts/monitor": `{"alert_rules":[{"alert_group_id":"group-1","rule_id":"rule-1","rule_type":"static"}]}`},
	},
	"reassign_alert":              {args: `{"alert_group_id":"group-1","rule_id":"rule-1","rule_type":"static","owner_user_id":"user-1"}`},
	"create_notification_channel": {args: `{"name":"oncall","type":"slack","destination":"https://hooks.slack.com/services/x"}`},
	"attach_notification_channel": {
		args:  `{"channel_id":7,"alert_group_id":"group-1","severity":"breach"}`,
		reads: map[string]string{"/notification_settings/": `[{"id":7,"name":"oncall","service_fqid":"","property":null}]`},
	},
	"detach_notification_channel": {
		args:  `{"attachment_id":8}`,
		reads: map[string]string{"/notification_settings/": `[{"id":8,"name":"oncall","service_fqid":"group-1","severity":"breach"}]`},
	},
	"delete_notification_channel": {
		args:  `{"channel_id":7}`,
		reads: map[string]string{"/notification_settings/": `[{"id":7,"name":"oncall","type":"slack"}]`},
	},
	"create_alert_from_chart":         {args: `{"surface":"discover-service","chart_key":"error_rate","service_name":"checkout","signal_key":"error_rate","name":"checkout errors"}`},
	"create_dynamic_probe":            {args: `{"service_name":"checkout","path_prefix":"/v1/orders"}`},
	"delete_dynamic_probe":            {args: `{"probe_id":"probe-1"}`},
	"create_loop":                     {args: `{"template_slug":"investigate-last9-alert","params":{"channel":"#ops"}}`},
	"create_alert_investigation_loop": {args: `{"params":{"channel":"#ops"}}`},
	"create_dashboard_report_loop": {
		args:  `{"params":{"dashboardId":"dash-1"}}`,
		reads: map[string]string{"/dashboards/dash-1": `{"dashboard":{"id":"dash-1"}}`},
	},
	"create_alert_health_loop": {args: `{"params":{"channel":"#ops"}}`},
	"update_loop": {
		args:  `{"loop_id":"loop-1","name":"renamed"}`,
		reads: map[string]string{"/loops/loops/loop-1": `{"id":"loop-1","name":"triage","version":3,"graph":{"nodes":[],"edges":[]}}`},
	},
	"set_loop_lifecycle": {
		args:  `{"loop_id":"loop-1","status":"published"}`,
		reads: map[string]string{"/loops/loops/loop-1": `{"id":"loop-1","name":"triage","version":3}`},
	},
	"preview_loop": {args: `{"template_slug":"daily-digest"}`},
	"run_loop":     {args: `{"loop_id":"loop-1"}`},
	"run_loop_runbook": {
		args:  `{"runbook":"triage-latency","inputs":{"service":"payments"}}`,
		reads: map[string]string{"/loops/loops": `{"loops":[{"id":"loop-1","name":"triage","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"triage-latency","allowLiveRun":false,"inputs":[{"name":"service","required":true,"type":"string"}]}}]}`},
	},
	"delete_loop": {args: `{"loop_id":"loop-1","confirm":true}`},
}

func writeToolTestConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL:       baseURL,
		ActionURL:        baseURL,
		DynamicProbesURL: baseURL,
		Region:           "us-east-1",
		ClusterID:        "cluster-1",
		OrgSlug:          "test-org",
		TokenManager:     &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
}

// connectTestSession serves every tool against cfg and client over in-memory transports.
func connectTestSession(t *testing.T, cfg models.Config, client *http.Client) *mcp.ClientSession {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("last9-mcp-write-test", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	if _, err := registerTools(server, cfg, client); err != nil {
		t.Fatalf("register tools: %v", err)
	}
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "write-test", Version: Version}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// servedWriteTools returns every served tool that writes, by annotation or by name, and
// the names of the served read-only tools.
func servedWriteTools(t *testing.T) (writes []string, reads map[string]bool) {
	t.Helper()
	session := connectTestSession(t, writeToolTestConfig("http://unused.invalid"), http.DefaultClient)
	reads = map[string]bool{}
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		// send_feedback changes no organization state and has no verify read; its
		// unknown outcomes are covered in tool_deadline_test.go.
		if tool.Name == "send_feedback" {
			continue
		}
		if !readOnly || hasWriteVerb(tool.Name) {
			writes = append(writes, tool.Name)
		} else {
			reads[tool.Name] = true
		}
	}
	return writes, reads
}

func hasWriteVerb(name string) bool {
	for _, verb := range []string{"add_", "create_", "update_", "delete_"} {
		if strings.HasPrefix(name, verb) {
			return true
		}
	}
	return false
}

// TestWriteToolsNeverRetryAndExplainUnknownOutcomes points every write tool at an API
// that fails after the request may have landed, and requires exactly one write attempt,
// an error result, and the tool's own verify call.
func TestWriteToolsNeverRetryAndExplainUnknownOutcomes(t *testing.T) {
	writes, reads := servedWriteTools(t)
	if len(writes) == 0 {
		t.Fatal("no write tools served")
	}
	served := map[string]bool{}
	for _, name := range writes {
		served[name] = true
	}
	for name := range writeToolFixtures {
		if !served[name] {
			t.Errorf("fixture for %s, which is not a served write tool; remove it", name)
		}
	}

	for _, name := range writes {
		fixture, ok := writeToolFixtures[name]
		if !ok {
			t.Errorf("write tool %s has no entry in writeToolFixtures; add its arguments and the GETs it makes", name)
			continue
		}
		for _, fault := range writefault.All {
			t.Run(name+"/"+string(fault), func(t *testing.T) {
				t.Parallel()
				var writesSeen atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, known, isRead := fixture.read(r)
					if !isRead {
						writesSeen.Add(1)
						writefault.Serve(w, r, fault)
						return
					}
					if !known {
						t.Errorf("unexpected GET %s; add it to the %s fixture", r.URL.Path, name)
						http.NotFound(w, r)
						return
					}
					_, _ = w.Write([]byte(body))
				}))
				defer srv.Close()

				session := connectTestSession(t, writeToolTestConfig(srv.URL), shortWriteTimeoutClient(fixture))
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(fixture.args)})
				if err != nil {
					t.Fatalf("call: %v", err)
				}
				if n := writesSeen.Load(); n != 1 {
					t.Errorf("server saw %d write requests, want exactly 1", n)
				}
				text := toolResultText(result)
				if !result.IsError {
					t.Fatalf("unknown outcome reported as success: %s", text)
				}
				wantPrefix := name + " may or may not have been applied ("
				if !strings.HasPrefix(text, wantPrefix) {
					t.Fatalf("result does not start with %q:\n%s", wantPrefix, text)
				}
				_, verify, found := strings.Cut(text, "Do not retry until you have checked: ")
				if !found {
					t.Fatalf("result names no verify call:\n%s", text)
				}
				if !reads[verifyToolName(verify)] {
					t.Fatalf("verify call %q does not start with a served read-only tool", verify)
				}
			})
		}
	}
}

// shortWriteTimeoutClient caps only the write request, so a retrying transport shows well
// inside the call's deadline. Reads keep the normal timeout: on a loaded CI runner a short
// cap fails the lookup, or the write's connection, before the write reaches the server.
func shortWriteTimeoutClient(fixture writeToolFixture) *http.Client {
	client := *auth.GetHTTPClient()
	client.Transport = writeTimeoutTransport{base: client.Transport, fixture: fixture, timeout: 2 * time.Second}
	return &client
}

type writeTimeoutTransport struct {
	base    http.RoundTripper
	fixture writeToolFixture
	timeout time.Duration
}

func (t writeTimeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, _, isRead := t.fixture.read(r); isRead {
		return t.base.RoundTrip(r)
	}
	ctx, cancel := context.WithTimeout(r.Context(), t.timeout)
	resp, err := t.base.RoundTrip(r.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelOnClose keeps the write's deadline in force until the caller is done reading the body.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelOnClose) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// A lost chart create response leaves no rule id to disable, so a rule the check finds is live.
func TestCreateAlertFromChartLostResponseSaysFoundRuleIsLive(t *testing.T) {
	client := *auth.GetHTTPClient()
	client.Timeout = 300 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writefault.Serve(w, r, writefault.Truncated)
	}))
	defer srv.Close()

	session := connectTestSession(t, writeToolTestConfig(srv.URL), &client)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "create_alert_from_chart",
		Arguments: json.RawMessage(writeToolFixtures["create_alert_from_chart"].args),
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	text := toolResultText(result)
	want := "if it finds the rule, it was not disabled and can fire: run patch_alert with its Entity ID, id and is_disabled=true"
	if !result.IsError || !strings.Contains(text, want) {
		t.Fatalf("result does not contain %q:\n%s", want, text)
	}
}

func toolResultText(result *mcp.CallToolResult) string {
	var parts []string
	for _, c := range result.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// A 2xx whose body names no usable result may still have applied the write, so the agent
// must check before retrying rather than read a plain failure as "nothing happened".
func TestWriteToolsReportUnusableSuccessBodyAsUnknownOutcome(t *testing.T) {
	oversized := strings.Repeat(" ", 5*1024*1024+1)
	cases := map[string][]string{
		"create_alert":                    {"", "{}", "<html>ok</html>"},
		"update_alert":                    {"", "{}", "<html>ok</html>"},
		"create_kpi":                      {"", "{}"},
		"create_alert_group":              {"", "{}", "<html>ok</html>"},
		"create_alert_from_chart":         {"", "{}", "<html>ok</html>"},
		"create_dashboard":                {"", "{}", `{"dashboard":null}`, oversized},
		"update_dashboard":                {"", "{}", `{"dashboard":null}`, oversized},
		"create_loop":                     {"", "{}", `{"loop":{}}`},
		"create_alert_investigation_loop": {"", "{}", `{"loop":{}}`},
		"create_dashboard_report_loop":    {"", "{}", `{"loop":{}}`},
		"create_alert_health_loop":        {"", "{}", `{"loop":{}}`},
		"update_loop":                     {"", "{}", "<html>ok</html>"},
		"set_loop_lifecycle":              {"", "{}", "<html>ok</html>"},
		"preview_loop":                    {"", "{}", "<html>ok</html>"},
		"run_loop":                        {"", "{}", "<html>ok</html>"},
	}
	for name, bodies := range cases {
		fixture := writeToolFixtures[name]
		for i, body := range bodies {
			t.Run(fmt.Sprintf("%s/%d", name, i), func(t *testing.T) {
				t.Parallel()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if read, _, isRead := fixture.read(r); isRead {
						_, _ = w.Write([]byte(read))
						return
					}
					_, _ = w.Write([]byte(body))
				}))
				defer srv.Close()

				session := connectTestSession(t, writeToolTestConfig(srv.URL), srv.Client())
				result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(fixture.args)})
				if err != nil {
					t.Fatalf("call: %v", err)
				}
				text := toolResultText(result)
				if !result.IsError || !strings.HasPrefix(text, name+" may or may not have been applied (") {
					t.Fatalf("unusable 2xx body not reported as an unknown outcome:\n%.500s", text)
				}
			})
		}
	}
}
