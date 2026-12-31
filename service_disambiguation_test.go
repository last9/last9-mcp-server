package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/signingkeys"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/toolsets"
)

func TestServiceDisambiguationElicitsAndContinuesWithChoice(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"))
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
	session := connectServiceLogsSession(t, models.Config{
		SigningKeys: signingkeys.Keys{Confirmation: signingkeys.Key{Bytes: []byte("test-confirmation-key")}},
	})
	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}})
	if err != nil || !first.NeedsInput() {
		t.Fatalf("first=%#v err=%v", first, err)
	}
	second, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}, RequestState: first.RequestState,
		InputResponses: mcp.InputResponseMap{serviceChoiceRequest: &mcp.ElicitResult{Action: "accept", Content: map[string]any{serviceChoiceRequest: "checkout-api"}}},
	})
	if err != nil || second.NeedsInput() || !strings.Contains(toolResultText(second), `"count":1`) {
		t.Fatalf("second=%#v err=%v", second, err)
	}
}

func TestConfirmationStateUsesConfirmationKey(t *testing.T) {
	cfg := models.Config{
		RefreshToken: "test-refresh-token",
		SigningKeys:  signingkeys.Keys{Confirmation: signingkeys.Key{Bytes: []byte("test-confirmation-key")}},
	}
	session := connectServiceLogsSession(t, cfg)
	first, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}})
	if err != nil || !first.NeedsInput() {
		t.Fatalf("first=%#v err=%v", first, err)
	}
	action := ticketAction{Tool: "get_service_logs", Arguments: ticketArguments(t, first.RequestState)}
	if _, err := newTicketSigner(cfg.SigningKeys.Confirmation.Bytes).verify(context.Background(), first.RequestState, action); err != nil {
		t.Fatalf("state was not signed with the confirmation key: %v", err)
	}
	if _, err := newTicketSigner([]byte(cfg.RefreshToken)).verify(context.Background(), first.RequestState, action); !errors.Is(err, errTicketRefused) {
		t.Fatalf("err = %v, want the refresh token's bytes to be refused", err)
	}
}

func ticketArguments(t *testing.T, raw string) json.RawMessage {
	t.Helper()
	encoded, _, _ := strings.Cut(raw, ".")
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var ticket confirmationTicket
	if err := json.Unmarshal(payload, &ticket); err != nil {
		t.Fatal(err)
	}
	return ticket.Arguments
}

func TestServiceChoiceWorksOnAnotherServer(t *testing.T) {
	cfg := models.Config{
		SigningKeys: signingkeys.Keys{Confirmation: signingkeys.Key{Bytes: []byte("test-confirmation-key")}},
	}
	asking, answering := connectServiceLogsSession(t, cfg), connectServiceLogsSession(t, cfg)
	first, err := asking.CallTool(context.Background(), &mcp.CallToolParams{Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}})
	if err != nil || !first.NeedsInput() {
		t.Fatalf("first=%#v err=%v", first, err)
	}
	second, err := answering.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "get_service_logs", Arguments: map[string]any{"service_name": "checkout"}, RequestState: first.RequestState,
		InputResponses: acceptService("checkout-api"),
	})
	if err != nil || second.IsError || !strings.Contains(toolResultText(second), `"count":1`) {
		t.Fatalf("second=%#v err=%v", second, err)
	}
}

func acceptService(name string) mcp.InputResponseMap {
	return mcp.InputResponseMap{serviceChoiceRequest: &mcp.ElicitResult{Action: "accept", Content: map[string]any{serviceChoiceRequest: name}}}
}

func countingSearch(searches *int, body string) mcp.ToolHandlerFor[logs.GetServiceLogsArgs, any] {
	return func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
		*searches++
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: body}}}, nil, nil
	}
}

func twoCheckoutServices(context.Context, string) ([]string, error) {
	return []string{"checkout-api", "checkout-worker"}, nil
}

func askWhichService(t *testing.T, ctx context.Context, handler mcp.ToolHandlerFor[logs.GetServiceLogsArgs, any]) *mcp.CallToolRequest {
	t.Helper()
	req := destructiveCallRequest(t, formCapabilities)
	first, _, err := handler(ctx, req, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	req.Params.RequestState = first.RequestState
	return req
}

func TestServiceChoiceRefusedForAnotherUser(t *testing.T) {
	searches := 0
	handler := disambiguateService(newTestServiceDisambiguator(testDestructiveConfirmer(), countingSearch(&searches, `{"count":0}`), twoCheckoutServices))
	req := askWhichService(t, callerWithToken(t, "asha@example.test", "token-a"), handler)
	req.Params.InputResponses = acceptService("checkout-api")

	_, _, err := handler(callerWithToken(t, "ravi@example.test", "token-a"), req, logs.GetServiceLogsArgs{ServiceName: "checkout"})

	if !errors.Is(err, errInvalidServiceChoiceState) || searches != 1 {
		t.Fatalf("err = %v, searches = %d; want another user's answer refused", err, searches)
	}
}

func TestServiceChoiceMustBeOffered(t *testing.T) {
	searches := 0
	handler := disambiguateService(newTestServiceDisambiguator(testDestructiveConfirmer(), countingSearch(&searches, `{"count":0}`), twoCheckoutServices))
	req := askWhichService(t, context.Background(), handler)
	req.Params.InputResponses = acceptService("payments-api")

	_, _, err := handler(context.Background(), req, logs.GetServiceLogsArgs{ServiceName: "checkout"})

	if !errors.Is(err, errInvalidServiceChoiceState) || searches != 1 {
		t.Fatalf("err = %v, searches = %d; want a service that was not offered refused", err, searches)
	}
}

func TestServiceChoiceNeedsOwner(t *testing.T) {
	searches := 0
	handler := disambiguateService(newTestServiceDisambiguator(testDestructiveConfirmer(), countingSearch(&searches, `{"count":0}`), twoCheckoutServices))
	ctx, _ := contextWithoutEmail(t)

	result, _, err := handler(ctx, destructiveCallRequest(t, formCapabilities), logs.GetServiceLogsArgs{ServiceName: "checkout"})

	want := "cannot ask the user to confirm: token has no email claim"
	if err == nil || err.Error() != want || result != nil {
		t.Fatalf("result = %#v, err = %v; want %q", result, err, want)
	}
}

func TestServiceLogsWithoutQuestionIgnoresMissingOwner(t *testing.T) {
	searches := 0
	handler := disambiguateService(newTestServiceDisambiguator(testDestructiveConfirmer(), countingSearch(&searches, `{"count":1}`), twoCheckoutServices))
	ctx, _ := contextWithoutEmail(t)

	result, _, err := handler(ctx, destructiveCallRequest(t, formCapabilities), logs.GetServiceLogsArgs{ServiceName: "checkout"})

	if err != nil || searches != 1 || toolResultText(result) != `{"count":1}` {
		t.Fatalf("result = %#v, searches = %d, err = %v; want the normal result", result, searches, err)
	}
}

func connectServiceLogsSession(t *testing.T, cfg models.Config) *mcp.ClientSession {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointLogSearch:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read log request: %v", err)
			}
			result := []any{}
			if strings.Contains(string(body), "checkout-api") {
				result = []any{map[string]any{"stream": map[string]any{}, "values": []any{[]any{"1700000000000000000", "line"}}}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"query_result": map[string]any{"status": "success", "data": map[string]any{"resultType": "streams", "result": result}}})
		case constants.EndpointSuggest:
			_ = json.NewEncoder(w).Encode(map[string]any{"suggestions": []any{
				map[string]any{"name": "checkout-api", "type": "service", "score": 0.9},
				map[string]any{"name": "checkout-worker", "type": "service", "score": 0.8},
			}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected request", http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)

	server := newRegisterTestServer(t)
	cfg.APIBaseURL = upstream.URL
	cfg.UseLogSearchAPI = true
	cfg.TokenManager = &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)}
	cfg.ToolFilter = toolsets.Filter{Tools: toolsets.Set{"get_service_logs": {}}}
	if _, err := registerTools(server, cfg, upstream.Client()); err != nil {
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
	return session
}

func TestServiceDisambiguationPreservesLegacyResult(t *testing.T) {
	want := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0,"hint":"unchanged"}`}}}
	resolverCalled := false
	handler := disambiguateService(newTestServiceDisambiguator(newDestructiveConfirmer([]byte("key")),
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return want, nil, nil
		},
		func(context.Context, string) ([]string, error) { resolverCalled = true; return nil, nil }))
	got, _, err := handler(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}, logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil || got != want || resolverCalled {
		t.Fatalf("got=%#v resolverCalled=%v err=%v", got, resolverCalled, err)
	}
}

func TestServiceDisambiguationLogsResolverFailure(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	want := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"count":0}`}}}
	handler := disambiguateService(newTestServiceDisambiguator(newDestructiveConfirmer([]byte("key")),
		func(context.Context, *mcp.CallToolRequest, logs.GetServiceLogsArgs) (*mcp.CallToolResult, any, error) {
			return want, nil, nil
		},
		func(context.Context, string) ([]string, error) {
			return nil, errors.New("request failed for https://user:secret@example.com/suggest")
		}))
	got, _, err := handler(context.Background(), destructiveCallRequest(t, formCapabilities), logs.GetServiceLogsArgs{ServiceName: "checkout"})
	if err != nil || got != want {
		t.Fatalf("got=%#v err=%v", got, err)
	}
	logged := output.String()
	if !strings.Contains(logged, "service-name suggestion fallback failed") || strings.Contains(logged, "secret") {
		t.Fatalf("log = %q, want observable sanitized failure", logged)
	}
}

func TestServiceDisambiguationRejectsTamperedState(t *testing.T) {
	confirmer := newDestructiveConfirmer([]byte("test-key"))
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
