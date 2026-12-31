package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/events"
	"last9-mcp/internal/models"
	"last9-mcp/internal/signingkeys"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// streamStartTimeout bounds HTTP events/stream calls that return as soon as the
// server answers (an error, or the first active frame). Loaded -race CI runners
// can take well over 100ms to get there; a passing run never waits this long.
const streamStartTimeout = 5 * time.Second

func testEventKeys() signingkeys.Keys {
	return signingkeys.Keys{
		Cursor:  signingkeys.Key{Bytes: bytes.Repeat([]byte{1}, 32)},
		Webhook: signingkeys.Key{Bytes: bytes.Repeat([]byte{2}, 32)},
	}
}

func TestEventsCapabilitiesCoexistWithSkills(t *testing.T) {
	server, err := buildServer(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.ListEventsParams, *events.ListEventsResult](client, "events/list"); err != nil {
		t.Fatal(err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	caps := cs.InitializeResult().Capabilities
	if caps.Resources == nil || !caps.Resources.ListChanged || caps.Extensions[skillsExtension] == nil {
		t.Fatalf("skills capabilities clobbered: %#v", caps)
	}
	disc, err := cs.Discover(context.Background(), &mcp.DiscoverParams{})
	if err != nil {
		t.Fatalf("server/discover failed: %v", err)
	}
	if disc.Capabilities == nil || disc.Capabilities.Extensions[events.ExtensionID] == nil {
		t.Fatalf("missing events capability on server/discover: %#v", disc.Capabilities)
	}

	listed, err := mcp.CallCustomMethod[*events.ListEventsParams, *events.ListEventsResult](
		context.Background(), cs, "events/list", &events.ListEventsParams{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Events) != 8 {
		t.Fatalf("events/list count = %d, want 8", len(listed.Events))
	}
}

func TestEventsRequireDiscoveryProtocolRevision(t *testing.T) {
	server, err := buildServer(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "legacy", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.ListEventsParams, *events.ListEventsResult](client, "events/list"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if cs.InitializeResult().Capabilities.Extensions[events.ExtensionID] != nil {
		t.Fatal("legacy initialize advertised Events")
	}
	_, err = mcp.CallCustomMethod[*events.ListEventsParams, *events.ListEventsResult](
		context.Background(), cs, "events/list", &events.ListEventsParams{},
	)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != events.CodeUnsupported {
		t.Fatalf("events/list error = %v, want unsupported protocol error (%d)", err, events.CodeUnsupported)
	}
	if !strings.Contains(rpcErr.Message, "Mcp-Protocol-Version: 2026-07-28") {
		t.Fatalf("events/list error message = %q, want Mcp-Protocol-Version hint", rpcErr.Message)
	}
}

func TestReadOnlyEventsOmitWebhookDelivery(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.ToolFilter.ReadOnly = true
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "read-only-events", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.ListEventsParams, *events.ListEventsResult](client, "events/list"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](client, "events/subscribe"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](client, "events/unsubscribe"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := mcp.CallCustomMethod[*events.ListEventsParams, *events.ListEventsResult](
		context.Background(), cs, "events/list", &events.ListEventsParams{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Events) == 0 {
		t.Fatal("read-only events/list returned no events")
	}
	for _, descriptor := range list.Events {
		if !slices.Equal(descriptor.Delivery, []string{events.DeliveryModePoll, events.DeliveryModePush}) {
			t.Errorf("%s delivery = %v, want [poll push] on a read-only server", descriptor.Name, descriptor.Delivery)
		}
	}

	_, subscribeErr := mcp.CallCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](
		context.Background(), cs, "events/subscribe", &events.SubscribeEventsParams{},
	)
	_, subscribeRealErr := mcp.CallCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](
		context.Background(), cs, "events/subscribe", &events.SubscribeEventsParams{
			Name:     events.EventAlertStateChanged,
			Delivery: events.DeliveryConfig{Mode: events.DeliveryModeWebhook, URL: "https://example.com/webhook"},
		},
	)
	_, unsubscribeErr := mcp.CallCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](
		context.Background(), cs, "events/unsubscribe", &events.UnsubscribeEventsParams{},
	)
	for method, err := range map[string]error{
		"events/subscribe":            subscribeErr,
		"events/subscribe (concrete)": subscribeRealErr,
		"events/unsubscribe":          unsubscribeErr,
	} {
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != events.CodeUnsupported {
			t.Errorf("%s error = %v, want code %d", method, err, events.CodeUnsupported)
			continue
		}
		var data struct {
			Feature          string   `json:"feature"`
			FallbackDelivery []string `json:"fallbackDelivery"`
			Hint             string   `json:"hint"`
		}
		if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
			t.Errorf("%s error data = %s, unmarshal failed: %v", method, rpcErr.Data, err)
			continue
		}
		if data.Feature != events.DeliveryModeWebhook {
			t.Errorf("%s feature = %q, want %q", method, data.Feature, events.DeliveryModeWebhook)
		}
		if !slices.Equal(data.FallbackDelivery, []string{events.DeliveryModePoll, events.DeliveryModePush}) {
			t.Errorf("%s fallbackDelivery = %v, want [poll push]", method, data.FallbackDelivery)
		}
		if data.Hint == "" {
			t.Errorf("%s hint is empty, want actionable guidance", method)
		}
	}
}

func TestUserScopesGateWebhookMutationsOverHTTP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		readOnly     bool
		scopes       string
		wantRefusals bool
	}{
		{name: "no header keeps webhook mutations"},
		{name: "write scope keeps webhook mutations", scopes: "read write"},
		{name: "read scope refuses webhook mutations", scopes: "read", wantRefusals: true},
		{name: "write scope never widens a read-only startup", readOnly: true, scopes: "write", wantRefusals: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var webhookCalls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, "subscription") {
					webhookCalls.Add(1)
				}
				http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
			}))
			t.Cleanup(upstream.Close)

			cfg := testToolRegistrationConfig()
			cfg.APIBaseURL = upstream.URL
			cfg.SigningKeys = testEventKeys()
			cfg.ToolFilter.ReadOnly = tt.readOnly
			registry := newSessionRegistry()
			build := toolsetServerBuilderWithSharedRegistry(cfg, registry)
			startup, err := build(cfg.ToolFilter.Tools)
			if err != nil {
				t.Fatalf("build startup server: %v", err)
			}
			server := httptest.NewServer(servingHTTPServer(cfg, startup, build, registry).Handler())
			t.Cleanup(server.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			t.Cleanup(cancel)
			client := mcp.NewClient(&mcp.Implementation{Name: "scope-events", Version: "1"}, nil)
			if err := mcp.AddSendingCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](client, "events/subscribe"); err != nil {
				t.Fatal(err)
			}
			if err := mcp.AddSendingCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](client, "events/unsubscribe"); err != nil {
				t.Fatal(err)
			}
			headers := map[string]string{
				"Mcp-Name": events.EventAlertStateChanged,
			}
			if tt.scopes != "" {
				headers[userScopesHeader] = tt.scopes
			}
			session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
				Endpoint:   server.URL + "/mcp",
				HTTPClient: &http.Client{Transport: headerTransport(headers)},
			}, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(func() { _ = session.Close() })

			_, subscribeErr := mcp.CallCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](
				ctx, session, "events/subscribe", &events.SubscribeEventsParams{
					Name:     events.EventAlertStateChanged,
					Delivery: events.DeliveryConfig{Mode: events.DeliveryModeWebhook, URL: "https://example.com/webhook"},
				},
			)
			_, unsubscribeErr := mcp.CallCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](
				ctx, session, "events/unsubscribe", &events.UnsubscribeEventsParams{ID: "sub-1"},
			)
			for method, err := range map[string]error{"events/subscribe": subscribeErr, "events/unsubscribe": unsubscribeErr} {
				var rpcErr *jsonrpc.Error
				want := events.WebhookReadOnlyError()
				refused := errors.As(err, &rpcErr) && rpcErr.Code == want.Code && rpcErr.Message == want.Message
				if refused != tt.wantRefusals {
					t.Errorf("%s error = %v, want read-only refusal %v", method, err, tt.wantRefusals)
				}
			}
			upstream.Close()
			if calls := webhookCalls.Load(); (calls == 0) != tt.wantRefusals {
				t.Errorf("upstream subscription calls = %d, want none only for read-only refusals", calls)
			}
		})
	}
}

func TestReadOnlyEventsListSubscriptionsWithoutSecretsAndHideTest(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/mcp_event_subscriptions" {
			t.Errorf("unexpected API call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"subscriptions":[{"id":"sub-1","event_name":"last9.alert.state_changed",` +
			`"callback_url":"https://client.example.com/hook","status":"active","delivery_status":"healthy",` +
			`"authorization_context":"sealed-caller-token","secret":"whsec_leak"}]}`))
	}))
	defer api.Close()
	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	cfg.ToolFilter.ReadOnly = true
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "read-only-subscriptions", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.ListSubscriptionsParams, *events.ListSubscriptionsResult](client, "events/subscriptions/list"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*events.TestEventParams, *events.TestEventResult](client, "events/test"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	listed, err := mcp.CallCustomMethod[*events.ListSubscriptionsParams, *events.ListSubscriptionsResult](
		context.Background(), cs, "events/subscriptions/list", &events.ListSubscriptionsParams{},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Subscriptions) != 1 || listed.Subscriptions[0].CallbackURL != "https://client.example.com/hook" {
		t.Fatalf("subscriptions = %+v, want sub-1 with its callback", listed.Subscriptions)
	}
	raw, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{"sealed-caller-token", "whsec_leak"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("events/subscriptions/list leaked %q: %s", leaked, raw)
		}
	}

	_, err = mcp.CallCustomMethod[*events.TestEventParams, *events.TestEventResult](
		context.Background(), cs, "events/test", &events.TestEventParams{ID: "sub-1"},
	)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeMethodNotFound {
		t.Fatalf("read-only events/test error = %v, want Method not found", err)
	}
}

type anyIDParams struct {
	mcp.ParamsBase
	ID any `json:"id"`
}

func TestEventsTestNonStringIDDoesNotEchoParams(t *testing.T) {
	server, err := buildServer(testToolRegistrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "non-string-id", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*anyIDParams, *events.TestEventResult](client, "events/test"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	params := &anyIDParams{ID: 123}
	params.Meta = mcp.Meta{"note": "sentinel-meta"}
	_, err = mcp.CallCustomMethod[*anyIDParams, *events.TestEventResult](context.Background(), cs, "events/test", params)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "id must be a string" {
		t.Fatalf("events/test error = %v, want invalid params %q", err, "id must be a string")
	}
}

func TestCallerContextSetsTokenAndIdentity(t *testing.T) {
	ctx := callerContext(context.Background(), "caller-token", true)
	if token, ok := auth.RequestTokenFromContext(ctx); !ok || token != "caller-token" {
		t.Fatalf("request token = %q, %v", token, ok)
	}
	if identity, ok := auth.CallerIdentityFromContext(ctx); !ok || identity == (auth.CallerIdentity{}) {
		t.Fatalf("caller identity = %x, %v", identity, ok)
	}
}

func TestSessionRegistryUsesDedicatedWebhookDispatcher(t *testing.T) {
	alerts := toolsets.Set{"alerts": {}}
	recovery := events.NewManager(http.DefaultClient, models.Config{}, alerts)
	registry := newSessionRegistryForEvents(recovery)
	first := events.NewManager(http.DefaultClient, models.Config{}, nil)
	second := events.NewManager(http.DefaultClient, models.Config{}, nil)
	registry.addEventManager(first)
	registry.addEventManager(second)
	if registry.recoveryManager != recovery {
		t.Fatal("serving manager replaced the dedicated recovery manager")
	}
	for _, manager := range registry.eventManagers {
		if manager == recovery {
			t.Fatal("dedicated recovery manager was registered as a serving manager")
		}
	}
}

func TestHTTPEventsListPollHeaderValidationAndStreamSSE(t *testing.T) {
	var alertCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/mcp_event_subscriptions" {
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []any{}})
			return
		}
		state := "normal"
		if alertCalls.Add(1) >= 2 {
			state = "firing"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{{
				"alert_group_id": "ag-1",
				"rule_id":        "rule-1",
				"rule_name":      "High Latency",
				"state":          state,
				"alerts":         []any{},
			}},
		})
	}))
	defer upstream.Close()

	cfg := models.Config{
		APIBaseURL: upstream.URL,
		TokenManager: &auth.TokenManager{
			AccessToken: "api-tok",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
	srv, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	mgr := events.NewManager(upstream.Client(), cfg, nil)
	mgr.SetStreamTimingForTests(20, 15)
	var tick atomic.Int64
	base := time.Unix(1765965600, 0).UTC()
	mgr.SetClockForTests(func() time.Time {
		return base.Add(time.Duration(tick.Add(1)) * time.Second)
	})

	httpSrv := NewHTTPServer(srv, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	}).WithEventsManagerForTests(mgr)
	ts := httptest.NewServer(httpSrv.Handler())
	defer ts.Close()

	// Mcp-Name mismatch on events/poll returns HTTP 400 and HeaderMismatch (-32020).
	req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"events/poll","params":{"name":"last9.alert.state_changed","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(events.EventNameHeader, "last9.wrong.event")
	req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "events/poll")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var errBody bytes.Buffer
	_, _ = errBody.ReadFrom(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(errBody.String(), `"code":-32020`) {
		t.Fatalf("expected HTTP 400 and header mismatch -32020, got status=%d body=%s", resp.StatusCode, errBody.String())
	}

	// Raw SSE follows the same discovery revision gate as standard Events methods.
	legacyCtx, legacyCancel := context.WithTimeout(context.Background(), streamStartTimeout)
	defer legacyCancel()
	legacyReq, _ := http.NewRequestWithContext(legacyCtx, http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"events/stream","params":{"name":"last9.alert.state_changed"}}`))
	legacyReq.Header.Set("Content-Type", "application/json")
	legacyReq.Header.Set("Accept", "text/event-stream")
	legacyReq.Header.Set("Mcp-Protocol-Version", "2025-06-18")
	legacyResp, err := http.DefaultClient.Do(legacyReq)
	if err != nil {
		t.Fatal(err)
	}
	var legacyBody bytes.Buffer
	_, _ = legacyBody.ReadFrom(legacyResp.Body)
	legacyResp.Body.Close()
	if !strings.Contains(legacyBody.String(), `"code":-32026`) || !strings.Contains(legacyBody.String(), "Mcp-Protocol-Version: 2026-07-28") {
		t.Fatalf("legacy events/stream response = %s, want unsupported error (-32026) with Mcp-Protocol-Version hint", legacyBody.String())
	}

	// SSE events/stream streams active + event frames over HTTP and stops on client cancel.
	ctx, cancel := context.WithTimeout(context.Background(), 220*time.Millisecond)
	defer cancel()
	streamReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"events/stream","params":{"name":"last9.alert.state_changed","heartbeatMs":15,"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`))
	streamReq.Header.Set("Content-Type", "application/json")
	streamReq.Header.Set("Accept", "application/json, text/event-stream")
	streamReq.Header.Set("Mcp-Protocol-Version", "2026-07-28")
	streamReq.Header.Set("Mcp-Method", "events/stream")
	streamReq.Header.Set(events.EventNameHeader, "last9.alert.state_changed")
	streamResp, err := http.DefaultClient.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	defer streamResp.Body.Close()
	if ct := streamResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	var frames []string
	scanner := bufio.NewScanner(streamResp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			frames = append(frames, strings.TrimPrefix(line, "data: "))
		}
	}
	joined := strings.Join(frames, "\n")
	if !strings.Contains(joined, events.NotifyActive) || !strings.Contains(joined, events.NotifyEvent) {
		t.Fatalf("expected active and event SSE frames, got: %s", joined)
	}
	for _, field := range []string{`"cursor":`, `"truncated":false`, `"io.modelcontextprotocol/subscriptionId":2`} {
		if !strings.Contains(joined, field) {
			t.Fatalf("active SSE frame missing %s: %s", field, joined)
		}
	}
}

func TestEventsPollRequestStaysUnderResponseBound(t *testing.T) {
	start := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	series := make([]map[string]any, 60)
	for i := range series {
		series[i] = map[string]any{
			"metric": map[string]any{
				"event_name": fmt.Sprintf("deploy-%03d", i), "event_state": "start", "service_name": "checkout", "env": "prod",
			},
			"values": [][]any{{float64(start.Unix()), "1"}},
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(series)
	}))
	defer upstream.Close()

	mgr := events.NewManager(upstream.Client(), models.Config{
		APIBaseURL:        upstream.URL,
		PrometheusReadURL: upstream.URL + "/prom",
		TokenManager:      &auth.TokenManager{AccessToken: "api-tok", ExpiresAt: time.Now().Add(time.Hour)},
	}, nil)
	now := start.Add(-time.Second)
	mgr.SetClockForTests(func() time.Time { return now })
	bootstrap, err := mgr.Poll(context.Background(), &events.PollEventsParams{Name: events.EventChangeEventRecorded})
	if err != nil {
		t.Fatal(err)
	}
	now = start.Add(time.Hour)

	server := mcp.NewServer(&mcp.Implementation{Name: "events-test", Version: "1"}, nil)
	if err := registerEventsMethods(eventMethodRegistration{server: server, manager: mgr, registry: newSessionRegistry()}); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.PollEventsParams, *events.PollEventsResult](client, "events/poll"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	result, err := mcp.CallCustomMethod[*events.PollEventsParams, *events.PollEventsResult](
		context.Background(), cs, "events/poll",
		&events.PollEventsParams{Name: events.EventChangeEventRecorded, Cursor: bootstrap.Cursor},
	)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > 32*1024 {
		t.Fatalf("events/poll result = %d bytes, want at most 32 KiB", len(body))
	}
	if !result.Truncated || len(result.Events) == 0 || len(result.Events) >= len(series) {
		t.Fatalf("events = %d, truncated = %v, want a byte-capped batch", len(result.Events), result.Truncated)
	}
}

func TestUserTokenMiddlewareEnforcesEventsMethods(t *testing.T) {
	verifier := newUserTokenVerifier(func(_ context.Context, token string) error {
		claims, err := auth.ExtractClaimsFromToken(token)
		if err == nil && claims["forged"] == true {
			return &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized}
		}
		return nil
	})
	mw := userTokenMiddleware(models.Config{
		APIBaseURL:        "https://api.example.test",
		UserTokenFallback: false,
	}, verifier)

	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "https://api.example.test"})
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "https://api.example.test", "forged": true})

	called := false
	handler := mw(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
		called = true
		if got, ok := auth.RequestTokenFromContext(ctx); !ok || got != valid {
			t.Errorf("request token = %q, %v", got, ok)
		}
		return &events.ListEventsResult{ResultType: "complete"}, nil
	})

	reqMissing := &mcp.ServerRequest[*events.ListEventsParams]{
		Params: &events.ListEventsParams{},
	}
	if _, err := handler(context.Background(), "events/list", reqMissing); err == nil {
		t.Fatal("expected missing token error on events/list")
	} else {
		var rpcErr *jsonrpc.Error
		if err != nil && (!strings.Contains(err.Error(), "user token required") || called) {
			t.Fatalf("err = %v called=%v", err, called)
		}
		_ = rpcErr
	}

	reqForged := &mcp.ServerRequest[*events.ListEventsParams]{
		Params: &events.ListEventsParams{
			ParamsBase: mcp.ParamsBase{Meta: mcp.Meta{"last9_user_token": forged}},
		},
	}
	if _, err := handler(context.Background(), "events/list", reqForged); err == nil || called {
		t.Fatalf("expected forged token rejection on events/list, err=%v called=%v", err, called)
	}

	reqValid := &mcp.ServerRequest[*events.ListEventsParams]{
		Params: &events.ListEventsParams{
			ParamsBase: mcp.ParamsBase{Meta: mcp.Meta{"last9_user_token": valid}},
		},
	}
	if _, err := handler(context.Background(), "events/list", reqValid); err != nil || !called {
		t.Fatalf("valid token failed: err=%v called=%v", err, called)
	}
}

func TestHTTPEventsStreamEnforcesUserTokenInHTTPMode(t *testing.T) {
	cfg := models.Config{
		HTTPMode:          true,
		APIBaseURL:        "https://api.example.test",
		UserTokenFallback: false,
	}
	srv, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	httpSrv := NewHTTPServer(srv, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	})
	ts := httptest.NewServer(httpSrv.Handler())
	defer ts.Close()

	// A Mcp-Method naming another method skips our events/stream inspection; that
	// is safe only because the SDK then rejects the header/body mismatch itself.
	for _, tc := range []struct {
		name, mcpMethod, wantCode string
	}{
		{"no Mcp-Method", "", `"code":-32001`},
		{"Mcp-Method events/stream", "events/stream", `"code":-32001`},
		{"Mcp-Method contradicting the body", "tools/call", `"code":-32020`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"events/stream","params":{"name":"last9.alert.state_changed","_meta":{"io.modelcontextprotocol/protocolVersion":"`+eventsProtocolVersion+`"}}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Mcp-Protocol-Version", eventsProtocolVersion)
			req.Header.Set(events.EventNameHeader, "last9.alert.state_changed")
			if tc.mcpMethod != "" {
				req.Header.Set("Mcp-Method", tc.mcpMethod)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var body bytes.Buffer
			_, _ = body.ReadFrom(resp.Body)
			if !strings.Contains(body.String(), tc.wantCode) {
				t.Fatalf("status=%d body=%s, want %s", resp.StatusCode, body.String(), tc.wantCode)
			}
		})
	}
}

func TestUserTokenMiddlewareEnforcesEventsMethodsInShadowMode(t *testing.T) {
	verifier := newUserTokenVerifier(func(_ context.Context, token string) error {
		claims, err := auth.ExtractClaimsFromToken(token)
		if err != nil {
			return err
		}
		if claims["forged"] == true {
			return &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized}
		}
		if claims["boom"] == true {
			return errors.New("verifier unavailable")
		}
		return nil
	})
	mw := userTokenMiddleware(models.Config{
		APIBaseURL:        "https://api.example.test",
		UserTokenFallback: true,
	}, verifier)

	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "https://api.example.test", "sub": "user-a"})
	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "https://api.example.test", "forged": true})
	unverifiable := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": "https://api.example.test", "boom": true})

	for _, method := range []string{"events/list", "events/poll", "events/subscribe"} {
		t.Run(method, func(t *testing.T) {
			called := false
			var gotReqToken string
			var gotCaller auth.CallerIdentity
			var hasReqToken, hasCaller bool
			handler := mw(func(ctx context.Context, _ string, _ mcp.Request) (mcp.Result, error) {
				called = true
				gotReqToken, hasReqToken = auth.RequestTokenFromContext(ctx)
				gotCaller, hasCaller = auth.CallerIdentityFromContext(ctx)
				return &events.ListEventsResult{ResultType: "complete"}, nil
			})

			cases := []struct {
				name  string
				token string
			}{
				{name: "missing"},
				{name: "forged", token: forged},
				{name: "verifier_error", token: unverifiable},
			}
			for _, tc := range cases {
				called = false
				params := &events.ListEventsParams{}
				if tc.token != "" {
					params.Meta = mcp.Meta{"last9_user_token": tc.token}
				}
				_, err := handler(context.Background(), method, &mcp.ServerRequest[*events.ListEventsParams]{Params: params})
				var rpcErr *jsonrpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpcCodeUnauthorized || called {
					t.Fatalf("%s %s: err=%v called=%v", method, tc.name, err, called)
				}
			}

			called = false
			_, err := handler(context.Background(), method, &mcp.ServerRequest[*events.ListEventsParams]{
				Params: &events.ListEventsParams{
					ParamsBase: mcp.ParamsBase{Meta: mcp.Meta{"last9_user_token": valid}},
				},
			})
			if err != nil || !called {
				t.Fatalf("%s valid: err=%v called=%v", method, err, called)
			}
			if !hasReqToken || gotReqToken != valid {
				t.Fatalf("%s request token = %q, %v", method, gotReqToken, hasReqToken)
			}
			if !hasCaller || gotCaller == (auth.CallerIdentity{}) {
				t.Fatalf("%s caller identity = %x, %v", method, gotCaller, hasCaller)
			}
		})
	}

	toolCalled := false
	toolHandler := mw(func(context.Context, string, mcp.Request) (mcp.Result, error) {
		toolCalled = true
		return &mcp.CallToolResult{}, nil
	})
	if _, err := toolHandler(context.Background(), "tools/call", &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "get_current_time"},
	}); err != nil || !toolCalled {
		t.Fatalf("shadow mode tools/call failed: err=%v called=%v", err, toolCalled)
	}
}

func TestHTTPEventsStreamEnforcesUserTokenInShadowMode(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := models.Config{
		HTTPMode:          true,
		APIBaseURL:        upstream.URL,
		SigningKeys:       testEventKeys(),
		UserTokenFallback: true,
		TokenManager:      &auth.TokenManager{AccessToken: "api-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
	srv, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	httpSrv := NewHTTPServer(srv, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	})
	httpSrv.verifier = newUserTokenVerifier(func(_ context.Context, token string) error {
		claims, err := auth.ExtractClaimsFromToken(token)
		if err == nil && claims["forged"] == true {
			return &utils.UpstreamHTTPError{StatusCode: http.StatusUnauthorized}
		}
		return nil
	})
	mgr := events.NewManager(upstream.Client(), cfg, nil)
	mgr.SetStreamTimingForTests(20, 15)
	httpSrv.eventsOverride = mgr
	ts := httptest.NewServer(httpSrv.Handler())
	defer ts.Close()

	call := func(ctx context.Context, token string) (*http.Response, error) {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"events/stream","params":{"name":"last9.alert.state_changed"}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", eventsProtocolVersion)
		req.Header.Set(events.EventNameHeader, "last9.alert.state_changed")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return http.DefaultClient.Do(req)
	}

	forged := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL, "forged": true})
	for _, tc := range []struct{ name, token string }{
		{name: "missing"},
		{name: "forged", token: forged},
	} {
		resp, err := call(context.Background(), tc.token)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		resp.Body.Close()
		if !strings.Contains(body.String(), `"code":-32001`) {
			t.Fatalf("%s: expected -32001 on HTTP events/stream in shadow mode, got %s", tc.name, body.String())
		}
	}

	valid := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL, "sub": "user-a"})
	ctx, cancel := context.WithTimeout(context.Background(), streamStartTimeout)
	defer cancel()
	resp, err := call(ctx, valid)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scanner := bufio.NewScanner(resp.Body)
	foundActive := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), events.NotifyActive) {
			foundActive = true
			break
		}
	}
	if !foundActive {
		t.Fatal("valid verified token did not start HTTP events/stream in shadow mode")
	}
}

func TestRawNarrowedEventsStreamBindsCursorToVerifiedCaller(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := models.Config{
		HTTPMode: true, APIBaseURL: upstream.URL, SigningKeys: testEventKeys(),
		TokenManager: &auth.TokenManager{AccessToken: "api-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
	alerts, err := toolsets.Parse("alerts")
	if err != nil {
		t.Fatal(err)
	}
	mgr := events.NewManager(upstream.Client(), cfg, alerts)
	mgr.SetStreamTimingForTests(20, 15)
	userA := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL, "sub": "user-a"})
	userB := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL, "sub": "user-b"})
	baseline, err := mgr.Poll(callerContext(context.Background(), userA, true), &events.PollEventsParams{Name: events.EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Shutdown(context.Background())
	httpServer := NewHTTPServer(server, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	})
	httpServer.verifier = newUserTokenVerifier(func(context.Context, string) error { return nil })
	httpServer.eventsManagers[toolSetKey(alerts)] = mgr
	ts := httptest.NewServer(httpServer.Handler())
	defer ts.Close()

	call := func(ctx context.Context, token string) (*http.Response, error) {
		body, marshalErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "events/stream",
			"params": map[string]any{"name": events.EventAlertStateChanged, "cursor": baseline.Cursor},
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Mcp-Protocol-Version", eventsProtocolVersion)
		req.Header.Set(events.EventNameHeader, events.EventAlertStateChanged)
		req.Header.Set("X-Last9-Toolsets", "alerts")
		return http.DefaultClient.Do(req)
	}

	other, err := call(context.Background(), userB)
	if err != nil {
		t.Fatal(err)
	}
	otherBody := new(bytes.Buffer)
	_, _ = otherBody.ReadFrom(other.Body)
	other.Body.Close()
	if !strings.Contains(otherBody.String(), "event cursor belongs to a different caller") {
		t.Fatalf("cross-caller stream response = %s", otherBody.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), streamStartTimeout)
	defer cancel()
	same, err := call(ctx, userA)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(same.Body)
	foundActive := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), events.NotifyActive) {
			foundActive = true
			break
		}
	}
	same.Body.Close()
	if !foundActive {
		t.Fatal("same caller did not resume raw narrowed stream")
	}
}

func TestRawEventsStreamResumesAcrossTokenRenewal(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := models.Config{
		HTTPMode: true, APIBaseURL: upstream.URL, SigningKeys: testEventKeys(),
		TokenManager: &auth.TokenManager{AccessToken: "api-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
	mgr := events.NewManager(upstream.Client(), cfg, nil)
	mgr.SetStreamTimingForTests(20, 15)
	userA1 := testUserJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"exp": time.Now().Add(time.Hour).Unix(), "jti": "jti-1", "aud": upstream.URL, "sub": "user-a",
	})
	userA2 := testUserJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"exp": time.Now().Add(2 * time.Hour).Unix(), "jti": "jti-2", "aud": upstream.URL, "sub": "user-a",
	})
	userB := testUserJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"exp": time.Now().Add(time.Hour).Unix(), "jti": "jti-b", "aud": upstream.URL, "sub": "user-b",
	})
	baseline, err := mgr.Poll(callerContext(context.Background(), userA1, true), &events.PollEventsParams{Name: events.EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Shutdown(context.Background())
	httpServer := NewHTTPServer(server, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	})
	httpServer.verifier = newUserTokenVerifier(func(context.Context, string) error { return nil })
	httpServer.eventsOverride = mgr
	ts := httptest.NewServer(httpServer.Handler())
	defer ts.Close()

	call := func(ctx context.Context, token string) (*http.Response, error) {
		body, marshalErr := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "events/stream",
			"params": map[string]any{"name": events.EventAlertStateChanged, "cursor": baseline.Cursor},
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Mcp-Protocol-Version", eventsProtocolVersion)
		req.Header.Set(events.EventNameHeader, events.EventAlertStateChanged)
		return http.DefaultClient.Do(req)
	}

	other, err := call(context.Background(), userB)
	if err != nil {
		t.Fatal(err)
	}
	otherBody := new(bytes.Buffer)
	_, _ = otherBody.ReadFrom(other.Body)
	other.Body.Close()
	if !strings.Contains(otherBody.String(), "event cursor belongs to a different caller") {
		t.Fatalf("cross-caller stream response = %s", otherBody.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), streamStartTimeout)
	defer cancel()
	renewed, err := call(ctx, userA2)
	if err != nil {
		t.Fatal(err)
	}
	defer renewed.Body.Close()
	scanner := bufio.NewScanner(renewed.Body)
	foundActive := false
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), events.NotifyActive) {
			foundActive = true
			break
		}
	}
	if !foundActive {
		t.Fatal("renewed token did not resume raw SSE stream")
	}
}

func TestPollCursorWorksOnStreamWithRandomKeys(t *testing.T) {
	for _, name := range []string{"LAST9_EVENTS_CURSOR_KEY", "LAST9_EVENTS_WEBHOOK_KEY", "LAST9_CONFIRMATION_KEY"} {
		t.Setenv(name, "")
	}
	keys, err := signingkeys.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := models.Config{
		HTTPMode:     true,
		APIBaseURL:   upstream.URL,
		SigningKeys:  keys,
		TokenManager: &auth.TokenManager{AccessToken: "api-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
	verifier := newUserTokenVerifier(func(context.Context, string) error { return nil })
	srv, err := buildServer(cfg, userTokenMiddleware(cfg, verifier))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	httpSrv := NewHTTPServer(srv, cfg, func(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
		c := cfg
		c.ToolFilter.Tools = allowed
		return buildServer(c)
	})
	httpSrv.verifier = verifier
	ts := httptest.NewServer(httpSrv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), streamStartTimeout)
	defer cancel()
	token := testUserJWT(t, map[string]any{"exp": time.Now().Add(time.Hour).Unix(), "aud": upstream.URL, "sub": "user-a"})
	client := mcp.NewClient(&mcp.Implementation{Name: "poll-cursor", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.PollEventsParams, *events.PollEventsResult](client, "events/poll"); err != nil {
		t.Fatal(err)
	}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: ts.URL + "/mcp",
		HTTPClient: &http.Client{Transport: headerTransport(map[string]string{
			"Authorization":        "Bearer " + token,
			events.EventNameHeader: events.EventAlertStateChanged,
		})},
	}, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	polled, err := mcp.CallCustomMethod[*events.PollEventsParams, *events.PollEventsResult](
		ctx, session, "events/poll", &events.PollEventsParams{Name: events.EventAlertStateChanged},
	)
	if err != nil {
		t.Fatalf("events/poll: %v", err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}

	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "events/stream",
		"params": map[string]any{"name": events.EventAlertStateChanged, "cursor": polled.Cursor},
	})
	if err != nil {
		t.Fatal(err)
	}
	streamCtx, stopStream := context.WithCancel(ctx)
	defer stopStream()
	req, _ := http.NewRequestWithContext(streamCtx, http.MethodPost, ts.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Protocol-Version", eventsProtocolVersion)
	req.Header.Set(events.EventNameHeader, events.EventAlertStateChanged)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var frames strings.Builder
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		frames.WriteString(scanner.Text() + "\n")
		if strings.Contains(scanner.Text(), events.NotifyActive) {
			break
		}
	}
	stopStream()
	ts.Close()
	streamBody := frames.String()
	if strings.Contains(streamBody, "invalid event cursor") || !strings.Contains(streamBody, "notifications/events/active") {
		t.Fatalf("stream did not accept the poll cursor: %s", streamBody)
	}
}

func TestNotifyTransportDeliversNotifications(t *testing.T) {
	reg := newSessionRegistry()
	st, ct := mcp.NewInMemoryTransports()
	wrapped := wrapNotifyTransport(st, reg)

	srv, err := buildServerWithRegistry(models.Config{}, reg)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := srv.Server.Connect(context.Background(), wrapped, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	sender := sessionNotificationSender{reg: reg, sessionID: ss.ID()}
	cursor := "cursor-1"
	active := events.ActiveNotificationParams{
		Cursor: &cursor, Truncated: true, HeartbeatMs: 1200,
		Meta: map[string]any{events.SubscriptionIDMetaKey: "sub-test"},
	}
	raw, err := json.Marshal(active)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"cursor":"cursor-1","truncated":true,"heartbeatMs":1200,"_meta":{"io.modelcontextprotocol/subscriptionId":"sub-test"}}`
	if string(raw) != want {
		t.Fatalf("active notification = %s, want %s", raw, want)
	}
	if err := sender.SendNotification(context.Background(), events.NotifyActive, active); err != nil {
		t.Fatalf("SendNotification failed: %v", err)
	}
}

type stubRoundTripFunc func(*http.Request) (*http.Response, error)

func (f stubRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type countingSubscriptionStore struct {
	listCalls atomic.Int32
}

func (s *countingSubscriptionStore) CreateOrRefresh(_ context.Context, record events.SubscriptionRecord) (events.SubscriptionRecord, error) {
	if record.ID == "" {
		record.ID = "sub-1"
	}
	record.DeliveryStatus = "healthy"
	return record, nil
}

func (s *countingSubscriptionStore) Delete(context.Context, string) error { return nil }

func (s *countingSubscriptionStore) ListActive(context.Context) ([]events.SubscriptionRecord, error) {
	s.listCalls.Add(1)
	return nil, nil
}

func (s *countingSubscriptionStore) Deliver(context.Context, events.SubscriptionRecord, events.EventOccurrence, string) error {
	return nil
}

func (s *countingSubscriptionStore) CommitCursor(context.Context, events.SubscriptionRecord, string) error {
	return nil
}

func hasRunningWebhookDispatcher() bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	return bytes.Contains(buf, []byte("events.(*Manager).startWebhookDispatcher"))
}

func TestStdioStartupDoesNotPollWebhooksUntilSubscribe(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.SigningKeys = testEventKeys()
	reg := newStdioSessionRegistry(cfg)
	defer reg.closeEventManagers()
	if reg.recoveryManager == nil {
		t.Fatal("stdio session registry missing lazy recovery manager")
	}
	recoveryStore := &countingSubscriptionStore{}
	reg.recoveryManager.SetSubscriptionStoreForTests(recoveryStore)
	reg.recoveryManager.SetWebhookTimingForTests(5)

	srv, err := buildServerWithRegistry(cfg, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())

	time.Sleep(40 * time.Millisecond)
	if got := recoveryStore.listCalls.Load(); got != 0 {
		t.Fatalf("idle stdio startup made %d ListActive calls, want 0", got)
	}
	if hasRunningWebhookDispatcher() {
		t.Fatal("idle stdio startup started a webhook dispatcher goroutine")
	}

	// Verify invoking events/subscribe lazy-starts the registry's recovery dispatcher.
	stubClient := &http.Client{
		Transport: stubRoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"timestamp":1765965600,"window":900,"alert_rules":[]}`)),
			}, nil
		}),
	}
	servingMgr := events.NewManager(stubClient, cfg, nil)
	servingMgr.SetSubscriptionStoreForTests(&countingSubscriptionStore{})
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := registerEventsMethods(eventMethodRegistration{
		server:         mcpSrv,
		manager:        servingMgr,
		registry:       reg,
		allowMutations: true,
	}); err != nil {
		t.Fatal(err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpSrv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](client, "events/subscribe"); err != nil {
		t.Fatal(err)
	}
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	if _, err := mcp.CallCustomMethod[*events.SubscribeEventsParams, *events.SubscribeEventsResult](
		context.Background(), cs, "events/subscribe", &events.SubscribeEventsParams{
			Name: events.EventAlertStateChanged,
			Delivery: events.DeliveryConfig{
				Mode:   events.DeliveryModeWebhook,
				URL:    "https://callback.example/hook",
				Secret: "whsec_dGVzdA==",
			},
		},
	); err != nil {
		t.Fatalf("events/subscribe failed: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for recoveryStore.listCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := recoveryStore.listCalls.Load(); got == 0 {
		t.Fatal("events/subscribe did not lazy-start the recovery webhook dispatcher")
	}
}

func TestReadOnlyModeStartsNoWebhookPoller(t *testing.T) {
	cfg := testToolRegistrationConfig()
	cfg.ToolFilter.ReadOnly = true

	stdioReg := newStdioSessionRegistry(cfg)
	defer stdioReg.closeEventManagers()
	if stdioReg.recoveryManager != nil {
		t.Fatal("read-only stdio registry created a recovery manager")
	}
	stdioReg.startWebhookDispatcher()

	_, httpReg := toolsetServerBuilderWithRegistry(cfg)
	defer httpReg.closeEventManagers()
	if httpReg.recoveryManager != nil {
		t.Fatal("read-only HTTP registry created a recovery manager")
	}
	httpReg.startWebhookDispatcher()

	if hasRunningWebhookDispatcher() {
		t.Fatal("read-only mode started a webhook dispatcher goroutine")
	}
}

// TestEventsHeaderMiddlewareTagsStreamWithRequestID covers the stdio/in-memory
// transport site; HTTP tags the stream in http_server.go instead.
func TestEventsHeaderMiddlewareTagsStreamWithRequestID(t *testing.T) {
	mustID := func(v any) jsonrpc.ID {
		id, err := jsonrpc.MakeID(v)
		if err != nil {
			t.Fatalf("MakeID(%v): %v", v, err)
		}
		return id
	}
	tests := []struct {
		name   string
		method string
		id     jsonrpc.ID
		preset any
		want   any
	}{
		{name: "string_id", method: "events/stream", id: mustID("req-1"), want: "req-1"},
		{name: "integer_id", method: "events/stream", id: mustID(float64(7)), want: int64(7)},
		{name: "missing_id", method: "events/stream", want: nil},
		{name: "preset_kept", method: "events/stream", id: mustID("req-2"), preset: "http-id", want: "http-id"},
		{name: "other_method", method: "events/poll", id: mustID("req-3"), want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := &events.StreamEventsParams{Name: "last9.alert.state_changed", SubscriptionID: tt.preset}
			req := &mcp.ServerRequest[*events.StreamEventsParams]{Params: params, ID: tt.id}
			handler := eventsHeaderMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return nil, nil
			})
			if _, err := handler(context.Background(), tt.method, req); err != nil {
				t.Fatalf("handler: %v", err)
			}
			if params.SubscriptionID != tt.want {
				t.Fatalf("SubscriptionID = %#v, want %#v", params.SubscriptionID, tt.want)
			}
		})
	}
}

func TestHTTPMcpNameConformance(t *testing.T) {
	srv := &HTTPServer{config: models.Config{HTTPMode: false}}
	tests := []struct {
		name      string
		method    string
		params    string
		header    string
		wantCode  int
		wantRPC   int64
		wantAllow bool
	}{
		{name: "poll_missing_header", method: "events/poll", header: "", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_mismatch_header", method: "events/poll", header: "other.event", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_matching_header", method: "events/poll", header: "last9.alert.state_changed", wantAllow: true},
		{name: "subscribe_missing_header", method: "events/subscribe", header: "", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "subscribe_mismatch_header", method: "events/subscribe", header: "other.event", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "subscribe_matching_header", method: "events/subscribe", header: "last9.alert.state_changed", wantAllow: true},
		{name: "stream_missing_header", method: "events/stream", header: "", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "stream_mismatch_header", method: "events/stream", header: "other.event", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "stream_base64_mismatch_header", method: "events/stream", header: base64Header("other.event"), wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "unsubscribe_missing_header", method: "events/unsubscribe", header: "", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "unsubscribe_mismatch_header", method: "events/unsubscribe", header: "other.event", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "unsubscribe_matching_header", method: "events/unsubscribe", header: "last9.alert.state_changed", wantAllow: true},
		{name: "unsubscribe_by_id_without_name", method: "events/unsubscribe", params: `{"id":"sub-1"}`, wantAllow: true},
		{name: "poll_base64_matching_header", method: "events/poll", header: base64Header("last9.alert.state_changed"), wantAllow: true},
		{name: "poll_base64_mismatch_header", method: "events/poll", header: base64Header("other.event"), wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_base64_undecodable_header", method: "events/poll", header: "=?base64?not*base64?=", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_base64_sentinel_name", method: "events/poll", params: `{"name":"=?base64?x?="}`, header: base64Header("=?base64?x?="), wantAllow: true},
		{name: "poll_literal_sentinel_name", method: "events/poll", params: `{"name":"=?base64?x?="}`, header: "=?base64?x?=", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_base64_empty_payload", method: "events/poll", header: "=?base64??=", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "poll_base64_standard_alphabet", method: "events/poll", params: `{"name":"?>?"}`, header: "=?base64?Pz4/?=", wantAllow: true},
		{name: "poll_base64_url_safe_alphabet", method: "events/poll", params: `{"name":"?>?"}`, header: "=?base64?Pz4_?=", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := tt.params
			if params == "" {
				params = `{"name":"last9.alert.state_changed"}`
			}
			body := `{"jsonrpc":"2.0","id":1,"method":"` + tt.method + `","params":` + params + `}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
			if tt.header != "" {
				req.Header.Set(events.EventNameHeader, tt.header)
			}
			rec := httptest.NewRecorder()
			handled := srv.tryServeEventsStream(rec, req, toolsets.Set{})
			if tt.wantAllow {
				if handled {
					t.Fatalf("expected matching header request to pass through, got handled=true status=%d body=%s", rec.Code, rec.Body.String())
				}
				return
			}
			if !handled {
				t.Fatal("expected invalid Mcp-Name request to be rejected")
			}
			if rec.Code != tt.wantCode {
				t.Fatalf("HTTP status = %d, want %d (body=%s)", rec.Code, tt.wantCode, rec.Body.String())
			}
			var resp struct {
				Error struct {
					Code int64 `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v (body=%s)", err, rec.Body.String())
			}
			if resp.Error.Code != tt.wantRPC {
				t.Fatalf("JSON-RPC code = %d, want %d", resp.Error.Code, tt.wantRPC)
			}
		})
	}
}

// events/stream must reject a bad Mcp-Name before the user-token check, as the
// pre-filter does for poll, subscribe and unsubscribe; auth still gates valid headers.
func TestHTTPStreamMcpNameBeforeAuth(t *testing.T) {
	srv := &HTTPServer{config: models.Config{HTTPMode: true}}
	tests := []struct {
		name     string
		header   string
		wantCode int
		wantRPC  int64
	}{
		{name: "missing_header", header: "", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "mismatch_header", header: "other.event", wantCode: http.StatusBadRequest, wantRPC: events.CodeHeaderMismatch},
		{name: "matching_header_without_token", header: "last9.alert.state_changed", wantCode: http.StatusOK, wantRPC: jsonrpcCodeUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":1,"method":"events/stream","params":{"name":"last9.alert.state_changed"}}`
			req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Mcp-Protocol-Version", "2026-07-28")
			if tt.header != "" {
				req.Header.Set(events.EventNameHeader, tt.header)
			}
			rec := httptest.NewRecorder()
			if !srv.tryServeEventsStream(rec, req, toolsets.Set{}) {
				t.Fatal("expected events/stream to be handled")
			}
			if rec.Code != tt.wantCode {
				t.Fatalf("HTTP status = %d, want %d (body=%s)", rec.Code, tt.wantCode, rec.Body.String())
			}
			var resp struct {
				Error struct {
					Code int64 `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v (body=%s)", err, rec.Body.String())
			}
			if resp.Error.Code != tt.wantRPC {
				t.Fatalf("JSON-RPC code = %d, want %d", resp.Error.Code, tt.wantRPC)
			}
		})
	}
}

// base64Header encodes v in the SEP-2243 sentinel form clients use for header-unsafe values.
func base64Header(v string) string {
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(v)) + "?="
}

// The SDK path re-checks Mcp-Name after the HTTP pre-filter, so it must accept
// the same Base64 sentinel form or valid requests fail there.
func TestEventsHeaderMiddlewareMcpName(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		wantErr bool
	}{
		{name: "absent", header: ""},
		{name: "plain_match", header: "last9.alert.state_changed"},
		{name: "plain_mismatch", header: "other.event", wantErr: true},
		{name: "base64_match", header: base64Header("last9.alert.state_changed")},
		{name: "base64_mismatch", header: base64Header("other.event"), wantErr: true},
		{name: "base64_undecodable", header: "=?base64?not*base64?=", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header := http.Header{}
			if tt.header != "" {
				header.Set(events.EventNameHeader, tt.header)
			}
			req := &mcp.ServerRequest[*events.PollEventsParams]{
				Params: &events.PollEventsParams{Name: "last9.alert.state_changed"},
				Extra:  &mcp.RequestExtra{Header: header},
			}
			handler := eventsHeaderMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
				return nil, nil
			})
			_, err := handler(context.Background(), "events/poll", req)
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("handler: %v", err)
				}
				return
			}
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != events.CodeHeaderMismatch {
				t.Fatalf("err = %v, want JSON-RPC code %d", err, events.CodeHeaderMismatch)
			}
		})
	}
}

func TestNormalizedJSONRPCID(t *testing.T) {
	tests := []struct {
		name string
		in   json.RawMessage
		want any
	}{
		{name: "empty", in: nil, want: nil},
		{name: "whitespace", in: json.RawMessage("  \t\n "), want: nil},
		{name: "null", in: json.RawMessage("null"), want: nil},
		{name: "padded_null", in: json.RawMessage(" null "), want: nil},
		{name: "integer", in: json.RawMessage(" 2 "), want: json.RawMessage("2")},
		{name: "string", in: json.RawMessage(`"req-1"`), want: json.RawMessage(`"req-1"`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizedJSONRPCID(tt.in)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("normalizedJSONRPCID(%q) = %#v, want nil", tt.in, got)
				}
				return
			}
			gotRaw, ok := got.(json.RawMessage)
			if !ok {
				t.Fatalf("normalizedJSONRPCID(%q) type = %T, want json.RawMessage", tt.in, got)
			}
			wantRaw := tt.want.(json.RawMessage)
			if string(gotRaw) != string(wantRaw) {
				t.Fatalf("normalizedJSONRPCID(%q) = %q, want %q", tt.in, gotRaw, wantRaw)
			}
		})
	}
}

// interruptedAlertSender accepts limit events, then fails like a dropped stream connection.
type interruptedAlertSender struct {
	events []events.EventOccurrence
	limit  int
}

func (s *interruptedAlertSender) SendNotification(_ context.Context, method string, params any) error {
	if method != events.NotifyEvent {
		return nil
	}
	if len(s.events) == s.limit {
		return errors.New("fixture disconnect")
	}
	s.events = append(s.events, params.(events.EventOccurrence))
	return nil
}

// A stream started from a size-cut poll cursor and resumed from its first event cursor must still
// deliver every alert the poll observed, even after upstream recovers.
func TestAlertSnapshotSurvivesStreamReconnect(t *testing.T) {
	for _, recoverUpstream := range []bool{false, true} {
		t.Run(fmt.Sprintf("recover=%v", recoverUpstream), func(t *testing.T) {
			var phase atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				state := "normal"
				if phase.Load() == 1 {
					state = "firing"
				}
				rules := make([]map[string]any, 60)
				for i := range rules {
					id := fmt.Sprintf("rule-%03d", i)
					rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": state, "last_fired_at": 1797753600, "alerts": []any{}}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1797753600, "window": 900, "alert_rules": rules})
			}))
			defer upstream.Close()
			mgr := events.NewManager(upstream.Client(), models.Config{
				APIBaseURL:   upstream.URL,
				TokenManager: &auth.TokenManager{AccessToken: "fixture-token", ExpiresAt: time.Now().Add(time.Hour)},
			}, nil)
			mgr.SetClockForTests(func() time.Time { return time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC) })
			server := mcp.NewServer(&mcp.Implementation{Name: "events-test", Version: "1"}, nil)
			if err := registerEventsMethods(eventMethodRegistration{server: server, manager: mgr, registry: newSessionRegistry()}); err != nil {
				t.Fatal(err)
			}
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			if err := mcp.AddSendingCustomMethod[*events.PollEventsParams, *events.PollEventsResult](client, "events/poll"); err != nil {
				t.Fatal(err)
			}
			st, ct := mcp.NewInMemoryTransports()
			ss, err := server.Connect(context.Background(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			cs, err := client.Connect(context.Background(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			poll := func(cursor *string) *events.PollEventsResult {
				t.Helper()
				r, err := mcp.CallCustomMethod[*events.PollEventsParams, *events.PollEventsResult](context.Background(), cs, "events/poll", &events.PollEventsParams{Name: events.EventAlertStateChanged, Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			bootstrap := poll(nil)
			phase.Store(1)
			first := poll(bootstrap.Cursor)
			delivered := append([]events.EventOccurrence(nil), first.Events...)
			t.Logf("first poll delivered %d", len(first.Events))
			if recoverUpstream {
				phase.Store(2)
			}
			cursor := first.Cursor
			if first.Truncated {
				sender := &interruptedAlertSender{limit: 1}
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				_, err := events.RunStream(ctx, mgr, &events.StreamEventsParams{Name: events.EventAlertStateChanged, Cursor: cursor}, sender)
				cancel()
				if err == nil || len(sender.events) != 1 {
					t.Fatalf("expected one event then disconnect: events=%d err=%v", len(sender.events), err)
				}
				delivered = append(delivered, sender.events...)
				cursor = sender.events[0].Cursor
			}
			for page := 0; page < 20; page++ {
				r := poll(cursor)
				delivered = append(delivered, r.Events...)
				cursor = r.Cursor
				if !r.Truncated {
					break
				}
				if page == 19 {
					t.Fatal("did not drain")
				}
			}
			seen := map[string]bool{}
			for _, e := range delivered {
				if e.Data["state"] != "firing" {
					continue
				}
				if seen[e.EventID] {
					t.Fatalf("duplicate %s", e.EventID)
				}
				seen[e.EventID] = true
			}
			if len(seen) != 60 {
				t.Fatalf("delivered %d of 60 already-observed firing transitions", len(seen))
			}
		})
	}
}

func TestKeyedUnsubscribeEndToEndWithMcpNameHeader(t *testing.T) {
	var deletedID atomic.Value
	deletedID.Store("")
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions":
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"sub-keyed-1","event_name":"last9.alert.state_changed","arguments":{"state":"firing"},"callback_url":"https://client.example.com/hook","status":"active"}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/mcp_event_subscriptions/sub-keyed-1":
			deletedID.Store("sub-keyed-1")
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected API call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()

	cfg := testToolRegistrationConfig()
	cfg.APIBaseURL = api.URL
	cfg.SigningKeys = testEventKeys()

	t.Run("matching_mcp_name_over_http", func(t *testing.T) {
		registry := newSessionRegistry()
		build := toolsetServerBuilderWithSharedRegistry(cfg, registry)
		startup, err := build(cfg.ToolFilter.Tools)
		if err != nil {
			t.Fatal(err)
		}
		defer startup.Shutdown(context.Background())
		httpSrv := httptest.NewServer(servingHTTPServer(cfg, startup, build, registry).Handler())
		defer httpSrv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client := mcp.NewClient(&mcp.Implementation{Name: "http-keyed-unsub", Version: "1"}, nil)
		if err := mcp.AddSendingCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](client, "events/unsubscribe"); err != nil {
			t.Fatal(err)
		}
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   httpSrv.URL + "/mcp",
			HTTPClient: &http.Client{Transport: headerTransport(map[string]string{events.EventNameHeader: events.EventAlertStateChanged})},
		}, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
		if err != nil {
			t.Fatal(err)
		}
		defer session.Close()

		res, err := mcp.CallCustomMethod[*events.UnsubscribeEventsParams, *events.UnsubscribeEventsResult](
			ctx, session, "events/unsubscribe", &events.UnsubscribeEventsParams{
				Name:      events.EventAlertStateChanged,
				Arguments: json.RawMessage(`{"state":"firing"}`),
				Delivery:  &events.UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
			},
		)
		if err != nil || res.ResultType != "complete" {
			t.Fatalf("events/unsubscribe = %+v, %v; want complete", res, err)
		}
		if got := deletedID.Load().(string); got != "sub-keyed-1" {
			t.Fatalf("deleted ID = %q, want sub-keyed-1", got)
		}
	})

	t.Run("header_middleware_enforces_mcp_name_for_keyed_unsubscribe", func(t *testing.T) {
		handler := eventsHeaderMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) {
			return &events.UnsubscribeEventsResult{ResultType: "complete"}, nil
		})
		for _, tc := range []struct {
			name     string
			header   string
			params   *events.UnsubscribeEventsParams
			wantCode int64
		}{
			{
				name:   "matching_name",
				header: events.EventAlertStateChanged,
				params: &events.UnsubscribeEventsParams{Name: events.EventAlertStateChanged},
			},
			{
				name:     "mismatched_name",
				header:   events.EventChangeEventRecorded,
				params:   &events.UnsubscribeEventsParams{Name: events.EventAlertStateChanged},
				wantCode: events.CodeHeaderMismatch,
			},
			{
				name:   "id_only_allows_any_header",
				header: events.EventAlertStateChanged,
				params: &events.UnsubscribeEventsParams{ID: "sub-1"},
			},
		} {
			hdr := http.Header{}
			if tc.header != "" {
				hdr.Set(events.EventNameHeader, tc.header)
			}
			_, err := handler(context.Background(), "events/unsubscribe", &mcp.ServerRequest[*events.UnsubscribeEventsParams]{
				Params: tc.params,
				Extra:  &mcp.RequestExtra{Header: hdr},
			})
			if tc.wantCode == 0 {
				if err != nil {
					t.Errorf("%s: err = %v, want nil", tc.name, err)
				}
				continue
			}
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != tc.wantCode {
				t.Errorf("%s: err = %v, want code %d", tc.name, err, tc.wantCode)
			}
		}
	})

	t.Run("non_string_name_or_delivery_does_not_echo_meta", func(t *testing.T) {
		server, err := buildServer(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer server.Shutdown(context.Background())

		type anyKeyUnsubscribeParams struct {
			mcp.ParamsBase
			Name     any `json:"name,omitempty"`
			Delivery any `json:"delivery,omitempty"`
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "non-string-unsub", Version: "1"}, nil)
		if err := mcp.AddSendingCustomMethod[*anyKeyUnsubscribeParams, *events.UnsubscribeEventsResult](client, "events/unsubscribe"); err != nil {
			t.Fatal(err)
		}
		st, ct := mcp.NewInMemoryTransports()
		ss, err := server.Server.Connect(context.Background(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer ss.Close()
		cs, err := client.Connect(context.Background(), ct, &mcp.ClientSessionOptions{ProtocolVersion: eventsProtocolVersion})
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()

		for _, tc := range []struct {
			name    string
			params  *anyKeyUnsubscribeParams
			wantMsg string
		}{
			{
				name: "non_string_name",
				params: &anyKeyUnsubscribeParams{
					ParamsBase: mcp.ParamsBase{Meta: mcp.Meta{"note": "sentinel-meta"}},
					Name:       123,
					Delivery:   map[string]any{"url": "https://client.example.com/hook"},
				},
				wantMsg: "name must be a string",
			},
			{
				name: "non_object_delivery",
				params: &anyKeyUnsubscribeParams{
					ParamsBase: mcp.ParamsBase{Meta: mcp.Meta{"note": "sentinel-meta"}},
					Name:       events.EventAlertStateChanged,
					Delivery:   "not-an-object",
				},
				wantMsg: "delivery must be an object with a string url",
			},
		} {
			_, err = mcp.CallCustomMethod[*anyKeyUnsubscribeParams, *events.UnsubscribeEventsResult](
				context.Background(), cs, "events/unsubscribe", tc.params,
			)
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != tc.wantMsg {
				t.Errorf("%s: err = %v, want invalid params %q", tc.name, err, tc.wantMsg)
			}
			if err != nil && strings.Contains(err.Error(), "sentinel-meta") {
				t.Errorf("%s: error echoed _meta: %v", tc.name, err)
			}
		}
	})
}
