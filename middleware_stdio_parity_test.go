package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolArgMiddlewarePreservesExecutionOrder(t *testing.T) {
	type orderArgs struct {
		Env   string `json:"env,omitempty"`
		Limit int    `json:"limit,omitempty"`
	}
	var trace []string
	var seen orderArgs

	origChecks := argumentChecks
	t.Cleanup(func() { argumentChecks = origChecks })
	argumentChecks = map[string]argumentCheck{
		"order_tool": func(raw json.RawMessage, _ func(string) bool) (json.RawMessage, error) {
			trace = append(trace, "check:"+string(raw))
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Errorf("check unmarshal: %v", err)
			}
			if m["env"] != "prod" {
				t.Errorf("check expected env=prod from envAlias, got %v", m["env"])
			}
			if _, ok := m["environment"]; ok {
				t.Errorf("check expected environment alias to be removed")
			}
			if lim, ok := m["limit"].(float64); !ok || lim != 5 {
				t.Errorf("check expected coerced numeric limit=5, got %#v", m["limit"])
			}
			return raw, nil
		},
	}

	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	gate.deferArgMiddleware = true
	if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "order_tool", Annotations: readOnlyTool("Order")},
		func(_ context.Context, _ *mcp.CallToolRequest, in orderArgs) (*mcp.CallToolResult, any, error) {
			seen = in
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "sibling_tool", Annotations: readOnlyTool("Sibling")},
		func(_ context.Context, _ *mcp.CallToolRequest, in orderArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Env}}}, nil, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}
	if len(gate.argMiddleware.byTool) != 2 {
		t.Fatalf("expected 2 entries in single argMiddleware map, got %d", len(gate.argMiddleware.byTool))
	}
	gate.attachArgMiddleware(server)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "order-test", Version: "1"}, nil).Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-03-26"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if err := cs.Ping(ctx, nil); err != nil {
		t.Fatalf("ping failed: %v", err)
	}
	if _, err := cs.ListTools(ctx, nil); err != nil {
		t.Fatalf("list tools failed: %v", err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "order_tool",
		Arguments: json.RawMessage(`{"environment":"prod","limit":"5"}`),
	})
	if err != nil || res.IsError {
		t.Fatalf("order_tool failed: res=%+v err=%v", res, err)
	}
	if seen.Env != "prod" || seen.Limit != 5 || len(trace) != 1 {
		t.Fatalf("seen=%+v trace=%v", seen, trace)
	}
	sib, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "sibling_tool",
		Arguments: json.RawMessage(`{"environment":"staging","limit":"2"}`),
	})
	if err != nil || sib.IsError || toolResultText(sib) != "staging" {
		t.Fatalf("sibling_tool failed: res=%+v err=%v", sib, err)
	}
}

func TestHasZeroCountMatchesUnmarshalParity(t *testing.T) {
	cases := []string{
		`{"count":0}`,
		`{"count":100}`,
		`{"count":-1}`,
		`{"count":-0}`,
		`{"count":null}`,
		`{"count":5,"count":null}`,
		`{"count":0,"count":null}`,
		`{"logs":[]}`,
		`{}`,
		`null`,
		" \t\r\n null \r\n ",
		`[]`,
		``,
		`"str"`,
		`123`,
		`true`,
		`{bad`,
		`{"count":0} trailing`,
		`{"count":0,}`,
		`{"count":01}`,
		`{"count":100,"count":0}`,
		`{"count":0,"count":5}`,
		`{"count":"bad","count":0}`,
		`{"count":0,"count":"bad"}`,
		`{"COUNT":0}`,
		`{"COUNT":5}`,
		`{"Count":1}`,
		`{"\u0063ount":0}`,
		`{"\u0063ount":5}`,
		`{"\u0043OUNT":5}`,
		`{"count":5,"\u0063ount":0}`,
		`{"\u0063ount":5,"count":0}`,
		`{"\uZZZZ":0}`,
		`{"count":"0"}`,
		`{"count":0.0}`,
		`{"count":1.5}`,
		`{"count":1e2}`,
		`{"count":true}`,
		`{"count":{}}`,
		`{"count":[]}`,
		`{"count":99999999999999999999}`,
		`{"count":-9223372036854775809}`,
		`{"logs":[{"count":0}],"count":100}`,
		`{"logs":[{"count":100}],"count":0}`,
		`{"logs":[{"count":"bad"}]}`,
		`{"body":"line1\n\"quoted\"\\path\/\b\f\r\t\u0041\uD83D\uDE00","count":0}`,
		"{\"body\":\"raw\nnewline\",\"count\":0}",
		"{\"body\":\"\x00\",\"count\":0}",
		`{"count":0,"logs":[{"a":bad}]}`,
		"\u00a0{\"count\":0}",
		`{"count":0,"arr":[1,2,3,true,false,null,{"k":"v"}]}`,
		`{"count":0,"arr":[1,]}`,
		`{"count":0,"s":"bad\escape"}`,
		`{"count":0,"n":1.}`,
		`{"count":0,"n":1e}`,
		`{"count":0,"n":1e+}`,
	}
	for _, tc := range cases {
		var body struct {
			Count int `json:"count"`
		}
		want := json.Unmarshal([]byte(tc), &body) == nil && body.Count == 0
		got := hasZeroCount(tc)
		if got != want {
			t.Errorf("hasZeroCount(%q) = %v, want %v", tc, got, want)
		}
	}
	if emptyServiceResult(nil) || emptyServiceResult(&mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}) {
		t.Error("expected false for nil or error results")
	}
}

func TestReplaceServiceNamePreservesAllFields(t *testing.T) {
	in := logs.GetServiceLogsArgs{
		ServiceName:       "checkout",
		StartTimeISO:      "2026-01-01T00:00:00Z",
		EndTimeISO:        "2026-01-01T01:00:00Z",
		LookbackMinutes:   60,
		Limit:             42,
		SeverityFilters:   []string{"ERROR"},
		BodyFilters:       []string{"timeout"},
		HTTPStatusClass:   "5xx",
		HTTPStatusCode:    "503",
		HTTPStatusField:   "attributes['status']",
		AttributeFilters:  []logs.ServiceLogAttributeFilter{{Field: "attributes['k']", Value: "v"}},
		Env:               "prod",
		Index:             "physical_index:app",
		ResponseMode:      "raw",
		Region:            "us-east-1",
		MessageField:      "attributes['msg']",
		IncludeAttributes: []string{"user_id"},
	}
	got, err := replaceServiceName(in, "checkout-api")
	if err != nil {
		t.Fatal(err)
	}
	want := in
	want.ServiceName = "checkout-api"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	type genericArgs struct {
		ServiceName string `json:"service_name"`
		Count       int    `json:"count"`
	}
	gen, err := replaceServiceName(genericArgs{ServiceName: "old", Count: 7}, "new")
	if err != nil || gen.ServiceName != "new" || gen.Count != 7 {
		t.Fatalf("generic replaceServiceName = %+v, err=%v", gen, err)
	}
}

func TestIsIntegerStringMatchesRegex(t *testing.T) {
	re := regexp.MustCompile(`^-?\d+$`)
	for _, s := range []string{"", "-", "0", "-0", "42", "-42", "042", "+42", " 42", "42 ", "42\n", "4.2", "1e3", "4x2", "99999999999999999999"} {
		if got, want := isIntegerString(s), re.MatchString(s); got != want {
			t.Errorf("isIntegerString(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestRejectLineEdgeCases(t *testing.T) {
	id7, err := jsonrpc.MakeID(json.Number("7"))
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name     string
		line     string
		wantNil  bool
		wantCode int64
		wantID   jsonrpc.ID
	}{
		{"valid request", `{"jsonrpc":"2.0","id":7,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"valid escaped version", `{"jsonrpc":"\u0032.0","id":7,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"valid notification null id", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"valid response", `{"jsonrpc":"2.0","id":7,"result":{}}`, true, 0, jsonrpc.ID{}},
		{"valid batch call and response same id", `[{"jsonrpc":"2.0","id":7,"method":"ping"},{"jsonrpc":"2.0","id":7,"result":{}}]`, true, 0, jsonrpc.ID{}},
		{"batch duplicate string id", `[{"jsonrpc":"2.0","id":"a","method":"ping"},{"jsonrpc":"2.0","id":"a","method":"ping"}]`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"batch id beyond int64", `[{"jsonrpc":"2.0","id":9223372036854775808,"method":"ping"}]`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"batch syntax error", `[{"jsonrpc":"2.0","id":7,"method":"ping"},]`, false, jsonrpc.CodeParseError, jsonrpc.ID{}},
		{"batch non-object element", `[{"jsonrpc":"2.0","id":7,"method":"ping"},1]`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"syntax error in params", `{"jsonrpc":"2.0","id":7,"method":"ping","params":{bad}}`, false, jsonrpc.CodeParseError, jsonrpc.ID{}},
		{"type error jsonrpc echoes id", `{"jsonrpc":123,"id":7,"method":"ping"}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"type error jsonrpc with broken tail", `{"jsonrpc":123,`, false, jsonrpc.CodeParseError, jsonrpc.ID{}},
		{"type error error field on response no echo", `{"jsonrpc":"2.0","id":7,"error":"oops"}`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"type error error field on request echoes id", `{"jsonrpc":"2.0","id":7,"method":"ping","error":"oops"}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"method wrong type echoes id", `{"jsonrpc":"2.0","id":7,"method":123}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"duplicate id last wins valid", `{"jsonrpc":"2.0","id":1.5,"id":7,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"duplicate id last wins invalid", `{"jsonrpc":"2.0","id":7,"id":1.5,"method":"ping"}`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		// The SDK matches keys case-sensitively; encoding/json does not.
		{"uppercase JSONRPC key echoes id", `{"JSONRPC":"2.0","id":7,"method":"ping"}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"unicode-folded jsonrpc key echoes id", `{"jſonrpc":"2.0","id":7,"method":"ping"}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"capitalised Method key without id", `{"jsonrpc":"2.0","Method":"ping"}`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"uppercase JSONRPC key in batch", `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"JSONRPC":"2.0","id":7,"method":"ping"}]`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"capitalised Method key in batch", `[{"jsonrpc":"2.0","Method":"ping"}]`, false, jsonrpc.CodeInvalidRequest, jsonrpc.ID{}},
		{"escaped exact jsonrpc key", `{"json\u0072pc":"2.0","id":7,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"escaped uppercase JSONRPC key echoes id", `{"JSON\u0052PC":"2.0","id":7,"method":"ping"}`, false, jsonrpc.CodeInvalidRequest, id7},
		{"case variant JSONRPC after exact key", `{"jsonrpc":"2.0","JSONRPC":"1.0","id":7,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"uppercase ID key is a notification", `{"jsonrpc":"2.0","ID":1.5,"method":"ping"}`, true, 0, jsonrpc.ID{}},
		{"uppercase ID key does not repeat a batch call", `[{"jsonrpc":"2.0","ID":7,"method":"ping"},{"jsonrpc":"2.0","id":7,"method":"ping"}]`, true, 0, jsonrpc.ID{}},
		{"capitalised Error key is ignored", `{"jsonrpc":"2.0","id":7,"method":"ping","Error":"oops"}`, true, 0, jsonrpc.ID{}},
		{"nested Code extension on error response", `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"failed","Code":"opaque"}}`, true, 0, jsonrpc.ID{}},
		{"nested Code extension on error batch", `[{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"failed","Code":"opaque"}}]`, true, 0, jsonrpc.ID{}},
		{"escaped nested Code extension on error response", `{"jsonrpc":"2.0","id":7,"error":{"code":-32603,"message":"failed","\u0043ode":"opaque"}}`, true, 0, jsonrpc.ID{}},
		{"nested capitalised Code without lowercase code", `{"jsonrpc":"2.0","id":7,"error":{"Code":-32603,"Message":"failed"}}`, true, 0, jsonrpc.ID{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rejectLine([]byte(tc.line))
			if tc.wantNil {
				if got != nil {
					t.Fatalf("got rejection %+v, want nil", got.Error)
				}
				assertSDKDecodes(t, tc.line)
				return
			}
			if got == nil || got.Error == nil {
				t.Fatalf("expected rejection code %d, got nil", tc.wantCode)
			}
			wireErr := got.Error.(*jsonrpc.Error)
			if wireErr.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d", wireErr.Code, tc.wantCode)
			}
			if got.ID != tc.wantID {
				t.Fatalf("id = %v, want %v", got.ID, tc.wantID)
			}
		})
	}
}

// assertSDKDecodes fails unless the SDK's stdio transport reads line, since a
// forwarded line it cannot read ends the session.
func assertSDKDecodes(t *testing.T, line string) {
	t.Helper()
	if err := sdkReadLine(line); err != nil {
		t.Fatalf("forwarded %.200s, but the SDK cannot read it: %v", line, err)
	}
}

// sdkReadLine returns the error the SDK's stdio transport reports for line.
func sdkReadLine(line string) error {
	transport := &mcp.IOTransport{Reader: io.NopCloser(strings.NewReader(line + "\n")), Writer: nopWriteCloser{io.Discard}}
	conn, err := transport.Connect(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Read(context.Background())
	return err
}

// TestRejectLineMatchesSDKAcrossNestingLimit checks the filter against the SDK
// at its JSON nesting limit, for requests and responses, singly and batched,
// and that a rejected line leaves the next request usable.
func TestRejectLineMatchesSDKAcrossNestingLimit(t *testing.T) {
	nested := func(depth int) string { return strings.Repeat("[", depth) + strings.Repeat("]", depth) }
	request := func(depth int) string {
		return `{"jsonrpc":"2.0","id":7,"method":"ping","params":{"a":` + nested(depth-2) + `}}`
	}
	response := func(depth int) string { return `{"jsonrpc":"2.0","id":7,"result":` + nested(depth-1) + `}` }
	const limit = 1000
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	for _, depth := range []int{limit - 1, limit, limit + 1} {
		lines := map[string]string{
			"request":        request(depth),
			"response":       response(depth),
			"batch request":  "[" + request(depth-1) + "]",
			"batch response": "[" + response(depth-1) + "]",
		}
		for kind, line := range lines {
			t.Run(fmt.Sprintf("%s depth %d", kind, depth), func(t *testing.T) {
				sdkErr := sdkReadLine(line)
				if (sdkErr == nil) != (depth <= limit) {
					t.Fatalf("SDK read error = %v at depth %d; the limit assumption is stale", sdkErr, depth)
				}
				src := strings.NewReader(line + "\n" + ping)
				var out bytes.Buffer
				f := &messageFilter{Closer: io.NopCloser(src), in: bufio.NewReaderSize(src, stdioReadBufferSize), out: &out}
				got, err := io.ReadAll(f)
				if err != nil {
					t.Fatalf("ReadAll: %v", err)
				}
				want := line + "\n" + ping
				if sdkErr != nil {
					want = ping
				}
				if string(got) != want {
					t.Fatalf("forwarded %.120q, want only SDK-readable lines (SDK error: %v)", got, sdkErr)
				}
			})
		}
	}
}

func TestMessageFilterRecoversAfterOversizedLine(t *testing.T) {
	oversized := `{"` + strings.Repeat("x", maxMessageLength+10) + "\"}\n"
	valid := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	src := strings.NewReader(oversized + valid)
	var out bytes.Buffer
	f := &messageFilter{
		Closer: io.NopCloser(src),
		in:     bufio.NewReaderSize(src, stdioReadBufferSize),
		out:    &out,
	}
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if string(got) != valid {
		t.Fatalf("forwarded = %q, want %q", got, valid)
	}
	if !strings.Contains(out.String(), "message longer than 16777215 bytes") {
		t.Fatalf("missing too-long error reply: %q", out.String())
	}
}
