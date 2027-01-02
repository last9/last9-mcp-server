package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/toolsets"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type integerArgsTestInput struct {
	ChannelID int    `json:"channel_id"`
	Limit     *int   `json:"limit,omitempty"`
	Name      string `json:"name,omitempty"`
	Rule      *struct {
		EvalWindow *int `json:"eval_window,omitempty"`
	} `json:"rule,omitempty"`
	Versions []int `json:"versions,omitempty"`
}

// callIntegerArgsTool serves one tool taking integerArgsTestInput and calls it with args,
// returning the input its handler saw (nil when the call never reached it) and the result.
func callIntegerArgsTool(t *testing.T, args string) (*integerArgsTestInput, *mcp.CallToolResult) {
	t.Helper()
	server := newRegisterTestServer(t)
	var seen *integerArgsTestInput
	handler := func(_ context.Context, _ *mcp.CallToolRequest, in integerArgsTestInput) (*mcp.CallToolResult, any, error) {
		seen = &in
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
	}
	gate := newToolGate(toolsets.Filter{})
	if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "int_tool"}, handler); err != nil {
		t.Fatalf("register: %v", err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatalf("register admitted: %v", err)
	}
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "int-test", Version: Version}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "int_tool", Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	return seen, res
}

func intPtr(n int) *int { return &n }

func TestIntegerArgsAcceptNumberLikeStrings(t *testing.T) {
	cases := []struct {
		name string
		args string
		want integerArgsTestInput
	}{
		{"quoted id", `{"channel_id":"42"}`, integerArgsTestInput{ChannelID: 42}},
		{"negative", `{"channel_id":"-7"}`, integerArgsTestInput{ChannelID: -7}},
		{"zero", `{"channel_id":"0"}`, integerArgsTestInput{ChannelID: 0}},
		{"leading zero", `{"channel_id":"042"}`, integerArgsTestInput{ChannelID: 42}},
		{"number untouched", `{"channel_id":42}`, integerArgsTestInput{ChannelID: 42}},
		{"nullable integer", `{"channel_id":1,"limit":"5"}`, integerArgsTestInput{ChannelID: 1, Limit: intPtr(5)}},
		{"string param keeps digits", `{"channel_id":1,"name":"42"}`, integerArgsTestInput{ChannelID: 1, Name: "42"}},
		{"array items", `{"channel_id":1,"versions":["1",2]}`, integerArgsTestInput{ChannelID: 1, Versions: []int{1, 2}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seen, res := callIntegerArgsTool(t, tc.args)
			if res.IsError || seen == nil {
				t.Fatalf("call rejected: %s", toolResultText(res))
			}
			got, _ := json.Marshal(seen)
			want, _ := json.Marshal(tc.want)
			if string(got) != string(want) {
				t.Fatalf("handler saw %s, want %s", got, want)
			}
		})
	}
}

func TestIntegerArgsCoerceNestedObjectProperties(t *testing.T) {
	seen, res := callIntegerArgsTool(t, `{"channel_id":1,"rule":{"eval_window":"5"}}`)
	if res.IsError || seen == nil {
		t.Fatalf("call rejected: %s", toolResultText(res))
	}
	if seen.Rule == nil || seen.Rule.EvalWindow == nil || *seen.Rule.EvalWindow != 5 {
		t.Fatalf("rule.eval_window = %+v, want 5", seen.Rule)
	}
}

func TestIntegerArgsRejectNonIntegerStrings(t *testing.T) {
	for _, value := range []string{"4x2", "4.2", "", " 42", "+42", "1e3", "99999999999999999999"} {
		t.Run(value, func(t *testing.T) {
			arg, _ := json.Marshal(value)
			seen, res := callIntegerArgsTool(t, `{"channel_id":`+string(arg)+`}`)
			if seen != nil || !res.IsError {
				t.Fatalf("want a validation error, handler saw %+v", seen)
			}
			text := toolResultText(res)
			if !strings.Contains(text, "channel_id") || !strings.Contains(text, "integer") {
				t.Fatalf("error should name channel_id and its integer type: %s", text)
			}
		})
	}
}

func TestIntegerArgsKeepRejectingUnknownProperties(t *testing.T) {
	seen, res := callIntegerArgsTool(t, `{"channel_id":"42","channel":"42"}`)
	if seen != nil || !res.IsError {
		t.Fatalf("want unknown property rejected, handler saw %+v", seen)
	}
}

// Seven tools pass a hand-built map InputSchema instead of inferring one from their args.
func TestIntegerArgsReadHandBuiltSchemas(t *testing.T) {
	schema, err := inputSchemaFor[struct{}](&mcp.Tool{InputSchema: logs.GetLogsInputSchema()})
	if err != nil {
		t.Fatalf("input schema: %v", err)
	}
	got := coerceIntegerArguments(schema, json.RawMessage(`{"limit":"5","logjson_query":[]}`))
	if string(got) != `{"limit":5,"logjson_query":[]}` {
		t.Fatalf("coerced args = %s", got)
	}
}

func TestIntegerArgsLeaveStringUnionsAlone(t *testing.T) {
	schema := &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{
		"id": {Types: []string{"integer", "string"}},
	}}
	if got := coerceIntegerArguments(schema, json.RawMessage(`{"id":"42"}`)); string(got) != `{"id":"42"}` {
		t.Fatalf("coerced a value the schema accepts as a string: %s", got)
	}
}

// TestServedToolsAcceptQuotedIntegerIDs covers the served tool from the eval that
// regressed: attach_notification_channel with channel_id "7" reaches the API as 7.
func TestServedToolsAcceptQuotedIntegerIDs(t *testing.T) {
	var mu sync.Mutex
	var writes []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(writeToolFixtures["attach_notification_channel"].reads[r.URL.Path]))
			return
		}
		mu.Lock()
		writes = append(writes, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"id":9,"name":"oncall","service_fqid":"group-1","severity":"breach"}`))
	}))
	defer api.Close()

	session := connectTestSession(t, writeToolTestConfig(api.URL), api.Client())
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "attach_notification_channel",
		Arguments: json.RawMessage(`{"channel_id":"7","alert_group_id":"group-1","severity":"breach"}`),
	})
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if res.IsError {
		t.Fatalf("quoted channel_id rejected: %s", toolResultText(res))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 1 || writes[0] != "POST /notification_settings/7/attach" {
		t.Fatalf("writes = %v, want one POST /notification_settings/7/attach", writes)
	}
}

// The SDK validates arguments as float64, which rounds 19-digit epoch nanoseconds; a
// value one nanosecond below a whole second must still sample that second.
func TestIntegerOrStringArgsKeepNanosecondTimestampsExact(t *testing.T) {
	var mu sync.Mutex
	var sampled []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if r.URL.Path == "/alerts/monitor/history" {
			sampled = append(sampled, r.URL.Query().Get("start_time"), r.URL.Query().Get("end_time"))
			mu.Unlock()
			_, _ = io.WriteString(w, `{"rules":{}}`)
			return
		}
		sampled = append(sampled, r.URL.Query().Get("timestamp"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"alert_rules":[]}`)
	}))
	defer api.Close()
	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	server := newTestServer(t)
	if _, err := registerTools(server, cfg, api.Client()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cs, _ := serveInMemory(t, ctx, server)
	defer cs.Close()

	for _, args := range []string{
		`{"start_time":1718000000999999999,"end_time":1718000060999999999,"step":60}`,
		`{"start_time":"1718000000999999999","end_time":"1718000060999999999","step":60}`,
	} {
		mu.Lock()
		sampled = nil
		mu.Unlock()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_alert_rule_state", Arguments: json.RawMessage(args)})
		if err != nil || res.IsError {
			t.Fatalf("%s: err=%v result=%+v", args, err, res)
		}
		mu.Lock()
		got := slices.Sorted(slices.Values(sampled))
		mu.Unlock()
		if !slices.Equal(got, []string{"1718000000", "1718000060"}) {
			t.Errorf("%s sampled %v, want [1718000000 1718000060]", args, got)
		}
	}
}
