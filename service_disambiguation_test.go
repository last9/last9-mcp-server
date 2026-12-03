package main

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/toolsets"
)

func TestServiceDisambiguationElicitsAndContinuesWithChoice(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"), newDestructiveConfirmationStore())
	var called []string
	handler := disambiguateService(newTestServiceDisambiguator(confirmer, func(_ context.Context, _ *mcp.CallToolRequest, in logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
		called = append(called, in.ServiceName)
		if in.ServiceName == "checkout-api" {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":1}`}}}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}, nil, nil
	}, func(context.Context, string) ([]string, error) {
		return []string{"checkout-api", "checkout-worker"}, nil
	}))

	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(context.Background(), req, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	if first == nil || len(first.InputRequests) == 0 {
		t.Fatalf("result = %#v, want input_required", first)
	}
	input := first.InputRequests[serviceChoiceRequest].(*mcp.ElicitParams)
	properties := input.RequestedSchema.(map[string]any)["properties"].(map[string]any)
	choice := properties[serviceChoiceRequest].(map[string]any)
	if got := choice["enum"].([]string); len(got) != 3 || got[2] != serviceChoiceNone {
		t.Fatalf("enum = %#v", got)
	}

	retry := destructiveCallRequest(t, formCapabilities)
	retry.Params = &mcp.CallToolParamsRaw{
		RequestState: first.RequestState,
		InputResponses: mcp.InputResponseMap{serviceChoiceRequest: &mcp.ElicitResult{
			Action: "accept", Content: map[string]any{serviceChoiceRequest: "checkout-api"},
		}},
	}
	result, _, err := handler(context.Background(), retry, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil || result == nil || len(called) != 2 || called[1] != "checkout-api" {
		t.Fatalf("result=%#v called=%v err=%v", result, called, err)
	}
}

func TestRegisteredServiceDisambiguationRoundTrip(t *testing.T) {
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	gate.confirmer.key = []byte("test-key")
	handler := disambiguateService(newTestServiceDisambiguator(gate.confirmer, func(_ context.Context, _ *mcp.CallToolRequest, in logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
		count := "0"
		if in.ServiceName == "checkout-api" {
			count = "1"
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":` + count + `}`}}}, nil, nil
	}, func(context.Context, string) ([]string, error) {
		return []string{"checkout-api", "checkout-worker"}, nil
	}))
	tool := &mcp.Tool{Name: "get_service_logs", Annotations: readOnlyTool("Get Service Logs")}
	if err := registerIfAllowed(server, gate, tool, handler); err != nil {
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
		Capabilities:   formCapabilities,
		MultiRoundTrip: &mcp.MultiRoundTripOptions{Disabled: true},
	})
	session, err := client.Connect(context.Background(), clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}})
	if err != nil || !first.NeedsInput() {
		t.Fatalf("first=%#v err=%v", first, err)
	}
	second, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}, RequestState: first.RequestState,
		InputResponses: mcp.InputResponseMap{serviceChoiceRequest: &mcp.ElicitResult{Action: "accept", Content: map[string]any{serviceChoiceRequest: "checkout-api"}}},
	})
	if err != nil || second.NeedsInput() || toolResultText(second) != `{"count":1}` {
		t.Fatalf("second=%#v err=%v", second, err)
	}
}

func TestServiceDisambiguationPreservesLegacyResult(t *testing.T) {
	want := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0,"hint":"unchanged"}`}}}
	resolverCalled := false
	handler := disambiguateService(newTestServiceDisambiguator(newDestructiveConfirmer([]byte("key"), newDestructiveConfirmationStore()),
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return want, nil, nil
		},
		func(context.Context, string) ([]string, error) { resolverCalled = true; return nil, nil }))
	got, _, err := handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil || got != want || resolverCalled {
		t.Fatalf("got=%#v resolverCalled=%v err=%v", got, resolverCalled, err)
	}
}

func TestServiceDisambiguationRejectsTamperedState(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"), newDestructiveConfirmationStore())
	handler := disambiguateService(newTestServiceDisambiguator(confirmer,
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}, nil, nil
		}, func(context.Context, string) ([]string, error) {
			return []string{"checkout-api", "checkout-worker"}, nil
		}))
	first, _, _ := handler(context.Background(), destructiveCallRequest(t, formCapabilities), logs.GetServiceLogsArgs{ServiceName: "checkout"})
	retry := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		RequestState:   first.RequestState + "x",
		InputResponses: mcp.InputResponseMap{serviceChoiceRequest: &mcp.ElicitResult{Action: "accept", Content: map[string]any{serviceChoiceRequest: "checkout-api"}}},
	}}
	_, _, err := handler(context.Background(), retry, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if !errors.Is(err, errInvalidServiceChoiceState) {
		t.Fatalf("err = %v", err)
	}
}

func newTestServiceDisambiguator(
	confirmer *destructiveConfirmer,
	next mcp.ToolHandlerFor[logs.GetServiceLogsArgs, any],
	resolve serviceCandidateResolver,
) serviceDisambiguator[logs.GetServiceLogsArgs, any] {
	return serviceDisambiguator[logs.GetServiceLogsArgs, any]{
		confirmer: confirmer,
		toolName:  "get_service_logs",
		next:      next,
		resolve:   resolve,
	}
}
