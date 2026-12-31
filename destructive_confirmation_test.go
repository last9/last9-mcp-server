package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDestructiveConfirmationTarget(t *testing.T) {
	tests := []struct {
		name      string
		tool      string
		arguments string
		want      []string
	}{
		{name: "alert", tool: "delete_alert", arguments: `{"entity_id":"group-2","id":"rule-7"}`, want: []string{"entity_id group-2", "ID rule-7"}},
		{name: "channel", tool: "delete_notification_channel", arguments: `{"channel_id":42}`, want: []string{"channel_id 42"}},
		{name: "dashboard", tool: "delete_dashboard", arguments: `{"id":"dashboard-3"}`, want: []string{"ID dashboard-3"}},
		{name: "snapshot", tool: "delete_dashboard_snapshot", arguments: `{"id":"snapshot-4"}`, want: []string{"ID snapshot-4"}},
		{name: "loop", tool: "delete_loop", arguments: `{"loop_id":"loop-1"}`, want: []string{"loop_id loop-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := destructiveConfirmationResult(tt.tool, json.RawMessage(tt.arguments), "state", "")
			message := result.InputRequests[destructiveConfirmationRequest].(*mcp.ElicitParams).Message
			for _, want := range tt.want {
				if !strings.Contains(message, want) {
					t.Errorf("message %q missing %q", message, want)
				}
			}
		})
	}
}

func TestDeleteNotificationChannelConfirmationResolvesName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/notification_settings/" {
			t.Errorf("request = %s %s, want GET /notification_settings/", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`[{"id":42,"name":"primary on-call","type":"slack"}]`))
	}))
	t.Cleanup(server.Close)

	resolver := deleteNotificationChannelTargetResolver(server.Client(), writeToolTestConfig(server.URL))
	result, target, err := resolver(context.Background(), json.RawMessage(`{"channel_id":42}`))
	if err != nil || result != nil || target != `named "primary on-call"` {
		t.Fatalf("result = %#v, target = %q, err = %v", result, target, err)
	}
	confirmation := destructiveConfirmationResult("delete_notification_channel", json.RawMessage(`{"channel_id":42}`), "state", target)
	message := confirmation.InputRequests[destructiveConfirmationRequest].(*mcp.ElicitParams).Message
	for _, want := range []string{`named "primary on-call"`, "channel_id 42"} {
		if !strings.Contains(message, want) {
			t.Errorf("message %q missing %q", message, want)
		}
	}
}

func TestRegisteredDeleteReturnsInputRequired(t *testing.T) {
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	gate.confirmer.key = []byte("secret")
	tool := &mcp.Tool{Name: "delete_widget", Annotations: writeTool("Delete Widget", true, true)}
	if err := registerIfAllowed(server, gate, tool, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		t.Fatal("delete ran before confirmation")
		return nil, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		Capabilities:   &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}},
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "delete_widget", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.NeedsInput() || result.InputRequests[destructiveConfirmationRequest] == nil {
		t.Fatalf("result = %#v, want input_required confirmation", result)
	}
}

func TestConfirmDestructiveWrite(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		called++
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "deleted"}}}, nil, nil
	})
	req := destructiveCallRequest(t, &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}})

	first, _, err := handler(context.Background(), req, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if first.InputRequests["confirm"] == nil || first.RequestState == "" || called != 0 {
		t.Fatalf("first result = %#v, calls = %d; want signed input request and no write", first, called)
	}

	req.Params.RequestState = first.RequestState
	req.Params.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "decline"}}
	declined, _, err := handler(context.Background(), req, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if called != 0 || len(declined.Content) != 1 || declined.Content[0].(*mcp.TextContent).Text != "Deletion declined; nothing was changed." {
		t.Fatalf("declined result = %#v, calls = %d", declined, called)
	}

	req.Params.RequestState = ""
	req.Params.InputResponses = nil
	second, _, err := handler(context.Background(), req, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = second.RequestState
	req.Params.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	accepted, _, err := handler(context.Background(), req, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 || accepted.Content[0].(*mcp.TextContent).Text != "deleted" {
		t.Fatalf("accepted result = %#v, calls = %d", accepted, called)
	}
	if _, _, err := handler(context.Background(), req, struct{}{}); err != nil || called != 2 {
		t.Fatalf("err = %v, calls = %d; want the ticket accepted again", err, called)
	}
}

func TestConfirmDestructiveWriteFallbackAndTamper(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		called++
		return &mcp.CallToolResult{}, nil, nil
	})

	if _, _, err := handler(context.Background(), destructiveCallRequest(t, nil), struct{}{}); err != nil || called != 1 {
		t.Fatalf("legacy call error = %v, calls = %d; want unchanged execution", err, called)
	}

	req := destructiveCallRequest(t, &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}})
	first, _, err := handler(context.Background(), req, struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = first.RequestState + "tampered"
	req.Params.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
	if _, _, err := handler(context.Background(), req, struct{}{}); err == nil {
		t.Fatal("tampered requestState accepted")
	}
	if called != 1 {
		t.Fatalf("calls = %d, want no write after tampering", called)
	}
}

type widgetArgs struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ChannelID int64  `json:"channel_id,omitempty"`
}

var formCapabilities = &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}}

func acceptConfirmation() mcp.InputResponseMap {
	return mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}}
}

func countingDelete(called *int) mcp.ToolHandlerFor[widgetArgs, any] {
	return func(context.Context, *mcp.CallToolRequest, widgetArgs) (*mcp.CallToolResult, any, error) {
		*called++
		return &mcp.CallToolResult{}, nil, nil
	}
}

func TestConfirmDestructiveWriteRetryWithoutCapabilityStaysConfirmed(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	args := widgetArgs{ID: "widget-7", Name: "primary"}
	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(context.Background(), req, args)
	if err != nil {
		t.Fatal(err)
	}

	retry := destructiveCallRequest(t, &mcp.ClientCapabilities{})
	retry.Params.RequestState = first.RequestState
	retry.Params.InputResponses = mcp.InputResponseMap{"confirm": &mcp.ElicitResult{Action: "decline"}}
	if _, _, err := handler(context.Background(), retry, args); err != nil {
		t.Fatal(err)
	}
	retry.Params.RequestState = "forged.state"
	retry.Params.InputResponses = acceptConfirmation()
	if _, _, err := handler(context.Background(), retry, args); err == nil {
		t.Fatal("forged requestState from a client without elicitation accepted")
	}
	if called != 0 {
		t.Fatalf("calls = %d, want no write after decline or forged state", called)
	}
}

func TestConfirmDestructiveWriteSharesStateAcrossRegistrations(t *testing.T) {
	called := 0
	store := newDestructiveConfirmationStore()
	shared := newDestructiveConfirmer([]byte("secret"), store)
	issuer := confirmDestructiveWrite(shared, "delete_widget", countingDelete(&called))
	confirmer := confirmDestructiveWrite(shared, "delete_widget", countingDelete(&called))
	args := widgetArgs{ID: "widget-7", Name: "primary"}
	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := issuer(context.Background(), req, args)
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = first.RequestState
	req.Params.InputResponses = acceptConfirmation()
	if _, _, err := confirmer(context.Background(), req, args); err != nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want the other registration to accept the state", err, called)
	}
	if _, _, err := issuer(context.Background(), req, args); err != nil || called != 2 {
		t.Fatalf("err = %v, calls = %d; want the issuer to accept the state again", err, called)
	}
}

func TestToolGatesShareConfirmationStore(t *testing.T) {
	all, filtered := newToolGate(toolsets.Filter{}), newToolGate(toolsets.Filter{})
	if all.confirmer == nil || all.confirmer.states != filtered.confirmer.states {
		t.Fatal("toolset servers must share one destructive-confirmation store")
	}
}

func TestConfirmDestructiveWriteReadsRequestCapabilities(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	req := destructiveCallRequest(t, nil)
	req.Params.Meta = mcp.Meta{mcp.MetaKeyClientCapabilities: map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}}
	result, _, err := handler(context.Background(), req, widgetArgs{ID: "widget-7"})
	if err != nil {
		t.Fatal(err)
	}
	if called != 0 || result.InputRequests[destructiveConfirmationRequest] == nil {
		t.Fatalf("result = %#v, calls = %d; want confirmation from request capabilities", result, called)
	}
}

func TestConfirmDestructiveWriteAcceptsReorderedArguments(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	args := widgetArgs{ID: "widget-7", Name: "primary"}
	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(context.Background(), req, args)
	if err != nil {
		t.Fatal(err)
	}
	req.Params.Arguments = []byte(`{"name":"primary","id":"widget-7"}`)
	req.Params.RequestState = first.RequestState
	req.Params.InputResponses = acceptConfirmation()
	if _, _, err := handler(context.Background(), req, args); err != nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want reordered arguments accepted", err, called)
	}

	second, _, err := handler(context.Background(), destructiveCallRequest(t, formCapabilities), args)
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = second.RequestState
	if _, _, err := handler(context.Background(), req, widgetArgs{ID: "widget-8", Name: "primary"}); err == nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want a changed target rejected", err, called)
	}
}

func TestConfirmDestructiveWriteShowsExactLargeChannelID(t *testing.T) {
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_notification_channel", countingDelete(new(int)))
	result, _, err := handler(context.Background(), destructiveCallRequest(t, formCapabilities), widgetArgs{ChannelID: 9007199254740993})
	if err != nil {
		t.Fatal(err)
	}
	message := result.InputRequests[destructiveConfirmationRequest].(*mcp.ElicitParams).Message
	if !strings.Contains(message, "channel_id 9007199254740993") {
		t.Fatalf("message %q missing exact channel_id", message)
	}
}

func askToDeleteWidget(t *testing.T, ctx context.Context, handler mcp.ToolHandlerFor[widgetArgs, any]) *mcp.CallToolRequest {
	t.Helper()
	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(ctx, req, widgetArgs{ID: "widget-7"})
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = first.RequestState
	req.Params.InputResponses = acceptConfirmation()
	return req
}

func contextWithoutEmail(t *testing.T) (context.Context, string) {
	t.Helper()
	claims := taskUserClaims("asha@example.test", "token-a")
	delete(claims, "email")
	token := testUserJWT(t, claims)
	return auth.WithRequestToken(context.Background(), token), token
}

func TestConfirmationWorksOnAnotherServer(t *testing.T) {
	called := 0
	asking := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	answering := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	req := askToDeleteWidget(t, context.Background(), asking)

	if _, _, err := answering(context.Background(), req, widgetArgs{ID: "widget-7"}); err != nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want one delete on the other server", err, called)
	}
}

func TestConfirmationSurvivesTokenRefresh(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	req := askToDeleteWidget(t, callerWithToken(t, "asha@example.test", "token-a"), handler)

	refreshed := callerWithToken(t, "asha@example.test", "token-b")
	if _, _, err := handler(refreshed, req, widgetArgs{ID: "widget-7"}); err != nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want one delete after a token refresh", err, called)
	}
}

func TestConfirmationRefusedForAnotherUser(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	req := askToDeleteWidget(t, callerWithToken(t, "asha@example.test", "token-a"), handler)

	_, _, err := handler(callerWithToken(t, "ravi@example.test", "token-a"), req, widgetArgs{ID: "widget-7"})

	if err == nil || err.Error() != "invalid destructive-write confirmation state" || called != 0 {
		t.Fatalf("err = %v, calls = %d; want another user's answer refused", err, called)
	}
}

func TestConfirmationNeedsOwner(t *testing.T) {
	called, resolved := 0, 0
	resolver := func(context.Context, json.RawMessage) (*mcp.CallToolResult, string, error) {
		resolved++
		return nil, "", nil
	}
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called), resolver)
	ctx, _ := contextWithoutEmail(t)

	_, _, err := handler(ctx, destructiveCallRequest(t, formCapabilities), widgetArgs{ID: "widget-7"})

	want := "cannot ask the user to confirm: token has no email claim"
	if err == nil || err.Error() != want || called != 0 || resolved != 0 {
		t.Fatalf("err = %v, calls = %d, resolver calls = %d; want %q and neither", err, called, resolved, want)
	}
}

func TestDeleteWithoutPromptIgnoresMissingOwner(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(&called))
	ctx, _ := contextWithoutEmail(t)

	if _, _, err := handler(ctx, destructiveCallRequest(t, nil), widgetArgs{ID: "widget-7"}); err != nil || called != 1 {
		t.Fatalf("err = %v, calls = %d; want the delete to run once", err, called)
	}
}

func TestRefusedTicketIsLogged(t *testing.T) {
	handler := confirmDestructiveWrite(testDestructiveConfirmer(), "delete_widget", countingDelete(new(int)))
	req := askToDeleteWidget(t, callerWithToken(t, "asha@example.test", "token-a"), handler)
	ravi := callerWithToken(t, "ravi@example.test", "token-a")
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	if _, _, err := handler(ravi, req, widgetArgs{ID: "widget-7"}); err == nil {
		t.Fatal("another user's answer accepted")
	}

	logged := output.String()
	for _, want := range []string{`"msg":"confirmation ticket refused"`, `"tool":"delete_widget"`, "different owner"} {
		if !strings.Contains(logged, want) {
			t.Errorf("log %q missing %q", logged, want)
		}
	}
	raw, _ := auth.RequestTokenFromContext(ravi)
	for name, secret := range map[string]string{"ticket": req.Params.RequestState, "token": raw, "email": "@example.test", "arguments": "widget-7"} {
		if secret == "" || strings.Contains(logged, secret) {
			t.Errorf("log %q leaks or cannot check the %s", logged, name)
		}
	}
}

func destructiveCallRequest(t *testing.T, capabilities *mcp.ClientCapabilities) *mcp.CallToolRequest {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	serverSession, err := server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{Capabilities: capabilities})
	clientSession, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return &mcp.CallToolRequest{Session: serverSession, Params: &mcp.CallToolParamsRaw{Name: "delete_widget", Arguments: []byte(`{"id":"widget-7","name":"primary"}`)}}
}

func testDestructiveConfirmer() *destructiveConfirmer {
	return newDestructiveConfirmer([]byte("secret"), newDestructiveConfirmationStore())
}

func TestRegisteredDeleteLoopConfirmsNamedLoopOnce(t *testing.T) {
	var deletes []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		deletes = append(deletes, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(api.Close)

	cfg := writeToolTestConfig(api.URL)
	cfg.SigningKeys.Confirmation.Bytes = ticketKey
	server := newRegisterTestServer(t)
	if _, err := registerTools(server, cfg, api.Client()); err != nil {
		t.Fatal(err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		Capabilities:   formCapabilities,
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	ctx := context.Background()

	first, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "delete_loop", Arguments: map[string]any{"loop_id": "loop-1"}})
	if err != nil {
		t.Fatal(err)
	}
	request, _ := first.InputRequests[destructiveConfirmationRequest].(*mcp.ElicitParams)
	if request == nil || !strings.Contains(request.Message, "loop_id loop-1") {
		t.Fatalf("first result = %#v; want a confirmation naming loop_id loop-1", first)
	}

	if _, ok := newTicketSigner(ticketKey).verifiedPayload(first.RequestState); !ok {
		t.Fatal("ticket is not signed with the configured confirmation key")
	}

	accepted, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:           "delete_loop",
		Arguments:      map[string]any{"loop_id": "loop-1"},
		RequestState:   first.RequestState,
		InputResponses: acceptConfirmation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if accepted.IsError || len(deletes) != 1 || !strings.HasSuffix(deletes[0], "/loops/loops/loop-1") {
		t.Fatalf("accepted result = %#v, deletes = %v; want one DELETE of loop-1 without a second confirmation", accepted, deletes)
	}
}

func TestDestructiveConfirmationStoreExpiryEvictionAndReorder(t *testing.T) {
	store := newDestructiveConfirmationStore()
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	store.issue("s1", base.Add(10*time.Second))
	store.issue("s2", base.Add(20*time.Second))
	store.issue("s0", base)
	store.issue("s1", base.Add(30*time.Second))

	if store.head.state != "s0" || store.tail.state != "s1" {
		t.Fatalf("order head=%q tail=%q, want s0..s1", store.head.state, store.tail.state)
	}
	if store.consume("s0", base.Add(destructiveConfirmationTTL)) {
		t.Fatal("consume accepted expired confirmation")
	}
	if !store.consume("s2", base.Add(21*time.Second)) {
		t.Fatal("consume rejected valid confirmation s2")
	}

	fillBase := base.Add(time.Minute)
	for i := range maxDestructiveConfirmations {
		store.issue(string(rune(i))+":"+time.Duration(i).String(), fillBase.Add(time.Duration(i)*time.Nanosecond))
	}
	store.issue("overflow", fillBase.Add(time.Millisecond))
	if len(store.issued) != maxDestructiveConfirmations {
		t.Fatalf("len(issued) = %d, want %d", len(store.issued), maxDestructiveConfirmations)
	}
	if store.consume("s1", fillBase) {
		t.Fatal("oldest entry s1 was not evicted at capacity")
	}
	if !store.consume("overflow", fillBase.Add(time.Millisecond)) {
		t.Fatal("newly issued overflow entry missing")
	}
}

func TestRegisteredLoopLifecyclePromptsOnlyBeforeGoingLive(t *testing.T) {
	var writes atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"loop-1","version":3}`))
	}))
	t.Cleanup(api.Close)

	server := newRegisterTestServer(t)
	if _, err := registerTools(server, writeToolTestConfig(api.URL), api.Client()); err != nil {
		t.Fatal(err)
	}
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		Capabilities:   formCapabilities,
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	ctx := context.Background()

	call := func(args map[string]any, state string, responses mcp.InputResponseMap) *mcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "set_loop_lifecycle", Arguments: args, RequestState: state, InputResponses: responses})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}

	for name, args := range map[string]map[string]any{
		"publish":        {"loop_id": "loop-1", "version": 3, "status": "published"},
		"back to safe":   {"loop_id": "loop-1", "version": 3, "action_mode": "simulated"},
		"invalid status": {"loop_id": "loop-1", "version": 3, "action_mode": "live", "status": "bogus"},
	} {
		if result := call(args, "", nil); len(result.InputRequests) != 0 {
			t.Errorf("%s prompted the user: %#v", name, result.InputRequests)
		}
	}
	if got := writes.Load(); got != 2 {
		t.Fatalf("writes = %d, want 2: the invalid call must not reach the API", got)
	}

	live := map[string]any{"loop_id": "loop-1", "version": 3, "action_mode": "live", "confirm_live": true}
	first := call(live, "", nil)
	request, _ := first.InputRequests[destructiveConfirmationRequest].(*mcp.ElicitParams)
	if request == nil || !strings.Contains(request.Message, "Make loop loop-1 live?") || writes.Load() != 2 {
		t.Fatalf("result = %#v, writes = %d; want a prompt and no write, even with confirm_live set", first, writes.Load())
	}
	declined := call(live, first.RequestState, mcp.InputResponseMap{destructiveConfirmationRequest: &mcp.ElicitResult{Action: "decline"}})
	if declined.IsError || writes.Load() != 2 {
		t.Fatalf("declined result = %#v, writes = %d; want no write", declined, writes.Load())
	}

	delete(live, "confirm_live")
	second := call(live, "", nil)
	if accepted := call(live, second.RequestState, acceptConfirmation()); accepted.IsError || writes.Load() != 3 {
		t.Fatalf("accepted result = %#v, writes = %d; want one write without a second confirmation", accepted, writes.Load())
	}
}

func TestRegisteredLoopLifecycleRefusesLiveWithoutElicitation(t *testing.T) {
	tests := []struct {
		name               string
		capabilities       *mcp.ClientCapabilities
		disableElicitation bool
	}{
		{name: "no elicitation capability", capabilities: nil, disableElicitation: false},
		{name: "disable_elicitation flag with form client", capabilities: formCapabilities, disableElicitation: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var writes atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"loop-1","version":3}`))
			}))
			t.Cleanup(api.Close)

			cfg := writeToolTestConfig(api.URL)
			cfg.DisableElicitation = tt.disableElicitation
			server := newRegisterTestServer(t)
			if _, err := registerTools(server, cfg, api.Client()); err != nil {
				t.Fatal(err)
			}
			clientTransport, serverTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Server.Connect(context.Background(), serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = serverSession.Close() })
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
				Capabilities:   tt.capabilities,
				MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
			})
			session, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = session.Close() })
			ctx := context.Background()

			call := func(args map[string]any) *mcp.CallToolResult {
				t.Helper()
				result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "set_loop_lifecycle", Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}

			for name, args := range map[string]map[string]any{
				"publish":   {"loop_id": "loop-1", "version": 3, "status": "published"},
				"enable":    {"loop_id": "loop-1", "version": 3, "enabled": true},
				"simulated": {"loop_id": "loop-1", "version": 3, "action_mode": "simulated"},
			} {
				result := call(args)
				if result.IsError || len(result.InputRequests) != 0 {
					t.Errorf("%s result = %#v; want success without prompt", name, result)
				}
			}
			invalid := call(map[string]any{"loop_id": "loop-1", "version": 3, "action_mode": "live", "status": "bogus"})
			if !invalid.IsError || len(invalid.InputRequests) != 0 || !strings.Contains(invalid.Content[0].(*mcp.TextContent).Text, "status") {
				t.Fatalf("invalid result = %#v; want status validation error without prompt", invalid)
			}
			if got := writes.Load(); got != 3 {
				t.Fatalf("writes = %d, want 3 after non-live calls and invalid call", got)
			}

			for name, args := range map[string]map[string]any{
				"live without confirm_live": {"loop_id": "loop-1", "version": 3, "action_mode": "live"},
				"live with confirm_live":    {"loop_id": "loop-1", "version": 3, "action_mode": "live", "confirm_live": true},
				"multi-field with live":     {"loop_id": "loop-1", "version": 3, "status": "published", "enabled": true, "action_mode": "live", "confirm_live": true},
			} {
				result := call(args)
				if !result.IsError || len(result.InputRequests) != 0 {
					t.Errorf("%s result = %#v; want error refusal without prompt", name, result)
					continue
				}
				text := result.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(text, "Last9 UI") || !strings.Contains(text, "loop-1") {
					t.Errorf("%s text = %q; want Last9 UI guidance naming loop-1", name, text)
				}
				if !strings.Contains(text, "not available in this session") {
					t.Errorf("%s text = %q; want a reason that also holds when the server disabled prompts", name, text)
				}
			}
			if got := writes.Load(); got != 3 {
				t.Fatalf("writes = %d, want 3: refused live calls must not reach the API", got)
			}
		})
	}
}
