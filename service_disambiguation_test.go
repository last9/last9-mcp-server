package main

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/telemetry/logs"
)

func TestServiceDisambiguationElicitsAndContinuesWithChoice(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"), newDestructiveConfirmationStore())
	var called []string
	handler := disambiguateService(confirmer, "get_service_logs", func(_ context.Context, _ *mcp.CallToolRequest, in logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
		called = append(called, in.ServiceName)
		if in.ServiceName == "checkout-api" {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":1}`}}}, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}, nil, nil
	}, func(context.Context, string) ([]string, error) {
		return []string{"checkout-api", "checkout-worker"}, nil
	})

	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(context.Background(), req, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	if first == nil || !first.NeedsInput() {
		t.Fatalf("result = %#v, want input_required", first)
	}
	input := first.InputRequests[serviceChoiceRequest].(*mcp.ElicitParams)
	properties := input.RequestedSchema["properties"].(map[string]any)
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

func TestServiceDisambiguationPreservesLegacyResult(t *testing.T) {
	want := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0,"hint":"unchanged"}`}}}
	resolverCalled := false
	handler := disambiguateService(newDestructiveConfirmer([]byte("key"), newDestructiveConfirmationStore()), "get_service_logs",
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return want, nil, nil
		},
		func(context.Context, string) ([]string, error) { resolverCalled = true; return nil, nil })
	got, _, err := handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil || got != want || resolverCalled {
		t.Fatalf("got=%#v resolverCalled=%v err=%v", got, resolverCalled, err)
	}
}

func TestServiceDisambiguationRejectsTamperedState(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"), newDestructiveConfirmationStore())
	handler := disambiguateService(confirmer, "get_service_logs",
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}, nil, nil
		}, func(context.Context, string) ([]string, error) {
			return []string{"checkout-api", "checkout-worker"}, nil
		})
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
