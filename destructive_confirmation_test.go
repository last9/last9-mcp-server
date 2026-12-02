package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
	gate.confirmationKey = []byte("secret")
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
	handler := confirmDestructiveWrite("delete_widget", []byte("secret"), func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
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
	if _, _, err := handler(context.Background(), req, struct{}{}); err == nil {
		t.Fatal("consumed requestState accepted again")
	}
	if called != 1 {
		t.Fatalf("calls = %d, want one write after replay", called)
	}
}

func TestConfirmDestructiveWriteFallbackAndTamper(t *testing.T) {
	called := 0
	handler := confirmDestructiveWrite("delete_widget", []byte("secret"), func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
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
