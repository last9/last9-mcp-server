package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func TestAPISubscriptionStoreReportsUnavailableCreateEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	_, err := store.CreateOrRefresh(context.Background(), SubscriptionRecord{EventName: EventChangeEventRecorded})
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v, want JSON-RPC error", err)
	}
	if rpcErr.Code != CodeUnsupported || !strings.Contains(rpcErr.Message, "unavailable") {
		t.Fatalf("error = %v, want unavailable capability error", rpcErr)
	}
}

func TestAPISubscriptionStoreReportsUnavailableDeleteEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	err := store.Delete(context.Background(), "missing")
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v, want JSON-RPC error", err)
	}
	if rpcErr.Code != CodeUnsupported || !strings.Contains(rpcErr.Message, "unavailable") {
		t.Fatalf("error = %v, want unavailable capability error", rpcErr)
	}
}

func TestAPISubscriptionStoreReportsMissingSubscription(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions" {
			_, _ = w.Write([]byte(`{"subscriptions":[]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	err := store.Delete(context.Background(), "missing")
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v, want JSON-RPC error", err)
	}
	if rpcErr.Code != CodeNotFound || !strings.Contains(rpcErr.Message, "not found") {
		t.Fatalf("error = %v, want missing subscription error", rpcErr)
	}
}

// The memory store reports any unknown id as not found; a malformed id the
// backend rejects with 400 must read the same, not as an internal error.
func TestAPISubscriptionStoreReportsMalformedIDAsMissing(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid subscription_id"}`))
	}))
	defer server.Close()

	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	err := store.Delete(context.Background(), "not-a-uuid")
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound || rpcErr.Message != "subscription not found" {
		t.Fatalf("error = %v, want CodeNotFound %q", err, "subscription not found")
	}
	if !slices.Equal(requests, []string{http.MethodDelete}) {
		t.Fatalf("upstream requests = %v, want one DELETE", requests)
	}
}

func TestAPISubscriptionStoreReportsUncertainWriteOutcome(t *testing.T) {
	faults := map[string]http.HandlerFunc{
		"gateway timeout": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) },
		"dropped connection": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
	}
	for name, fault := range faults {
		t.Run(name, func(t *testing.T) {
			var testPosts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sub-1/test") {
					testPosts.Add(1)
				}
				fault(w, r)
			}))
			defer server.Close()
			store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))

			_, createWithID := store.CreateOrRefresh(context.Background(), SubscriptionRecord{ID: "sub-1", EventName: EventChangeEventRecorded})
			_, createWithoutID := store.CreateOrRefresh(context.Background(), SubscriptionRecord{EventName: EventChangeEventRecorded})
			deleteErr := store.Delete(context.Background(), "sub-1")
			_, testErr := store.Test(context.Background(), "sub-1")
			// Each test POST makes the backend send a synthetic event, so a
			// lost response must never be retried behind the caller's back.
			if got := testPosts.Load(); got != 1 {
				t.Errorf("events/test sent %d test POSTs, want exactly 1", got)
			}
			cases := []struct {
				name string
				err  error
				want []string
			}{
				{"subscribe with id", createWithID, []string{"events/subscribe may or may not have been applied", `Retry events/subscribe with id "sub-1"`}},
				{"subscribe without id", createWithoutID, []string{"events/subscribe may or may not have been applied", "server-assigned id", "Retry with an explicit id"}},
				{"unsubscribe", deleteErr, []string{"events/unsubscribe may or may not have been applied", `Retry events/unsubscribe with id "sub-1"`, "subscription not found"}},
				{"test", testErr, []string{"events/test may or may not have been applied", "events/subscriptions/list", "callback", "fresh synthetic event"}},
			}
			for _, tc := range cases {
				var rpcErr *jsonrpc.Error
				if !errors.As(tc.err, &rpcErr) {
					t.Fatalf("%s: error = %v, want JSON-RPC error", tc.name, tc.err)
				}
				for _, want := range tc.want {
					if !strings.Contains(rpcErr.Message, want) {
						t.Errorf("%s: message = %q, want it to contain %q", tc.name, rpcErr.Message, want)
					}
				}
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestAPISubscriptionStoreListActiveReportsUnavailable(t *testing.T) {
	client := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}),
	}
	store := NewAPISubscriptionStore(client, testConfig("https://api.example.test"))
	_, err := store.ListActive(context.Background())
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) {
		t.Fatalf("error = %v, want JSON-RPC error", err)
	}
	if rpcErr.Code != CodeUnsupported || !strings.Contains(rpcErr.Message, "unavailable") {
		t.Fatalf("error = %v, want unavailable capability error", rpcErr)
	}
}

func TestNextWebhookPollInterval(t *testing.T) {
	base := 10 * time.Second
	unsupported := NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable", webhookUnavailableErrorData())
	transient := errors.New("temporary failure")

	cases := []struct {
		name    string
		current time.Duration
		active  int
		err     error
		want    time.Duration
	}{
		{"active resets backoff", 60 * time.Second, 2, nil, base},
		{"active with delivery error keeps base", base, 1, transient, base},
		{"empty doubles", base, 0, nil, 20 * time.Second},
		{"empty caps at 6x", 40 * time.Second, 0, nil, 60 * time.Second},
		{"transient error caps at 6x", 40 * time.Second, 0, transient, 60 * time.Second},
		{"unsupported doubles past 6x", 40 * time.Second, 0, unsupported, 80 * time.Second},
		{"unsupported caps at 60x", 320 * time.Second, 0, unsupported, 600 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextWebhookPollInterval(base, tc.current, tc.active, tc.err); got != tc.want {
				t.Fatalf("nextWebhookPollInterval = %v, want %v", got, tc.want)
			}
		})
	}
}

type countingListStore struct {
	calls atomic.Int32
	subs  []SubscriptionRecord
	err   error
}

func (s *countingListStore) CreateOrRefresh(_ context.Context, r SubscriptionRecord) (SubscriptionRecord, error) {
	return r, nil
}
func (s *countingListStore) Delete(context.Context, string) error { return nil }
func (s *countingListStore) ListActive(context.Context) ([]SubscriptionRecord, error) {
	s.calls.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	return s.subs, nil
}
func (s *countingListStore) Deliver(context.Context, SubscriptionRecord, EventOccurrence, string) error {
	return nil
}
func (s *countingListStore) CommitCursor(context.Context, SubscriptionRecord, string) error {
	return nil
}

func TestWebhookDispatcherKeepsBaseIntervalWhenOneDeliveryFails(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	store := &countingListStore{subs: []SubscriptionRecord{
		{ID: "sub-1", EventName: "unknown_event", AuthorizationContext: sealedTestToken(t, mgr, "", "")},
	}}
	mgr.SetSubscriptionStoreForTests(store)

	active, err := mgr.dispatchScheduledWebhooks(context.Background())
	if active != 1 || err == nil {
		t.Fatalf("dispatch = (%d, %v), want 1 active subscription and a delivery error", active, err)
	}
	base := 10 * time.Second
	if got := nextWebhookPollInterval(base, base, active, err); got != base {
		t.Fatalf("nextWebhookPollInterval = %v, want %v while subscriptions are active", got, base)
	}
}

func TestWebhookDispatcher404BacksOffWithoutErrorLogs(t *testing.T) {
	previousLogger := slog.Default()
	handler := &webhookLogHandler{records: make(chan slog.Record, 16)}
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	store := &countingListStore{
		err: NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable", webhookUnavailableErrorData()),
	}
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)
	mgr.SetWebhookTimingForTests(5)
	mgr.StartWebhookDispatcher()
	time.Sleep(120 * time.Millisecond)
	mgr.Close()

	if got := len(handler.records); got != 0 {
		t.Fatalf("404 webhook poll logged %d errors, want 0", got)
	}
	calls := store.calls.Load()
	if calls < 1 || calls > 6 {
		t.Fatalf("404 webhook poll calls over 120ms (5ms base) = %d, want between 1 and 6 with backoff", calls)
	}
}

func TestStartWebhookDispatcherWakesBackedOffPoller(t *testing.T) {
	store := &countingListStore{}
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)
	// An hour-long base interval means only a wake can trigger the second poll.
	mgr.SetWebhookTimingForTests(time.Hour.Milliseconds())
	mgr.StartWebhookDispatcher()
	t.Cleanup(mgr.Close)
	waitForListCalls(t, store, 1)

	mgr.StartWebhookDispatcher()
	waitForListCalls(t, store, 2)
}

func waitForListCalls(t *testing.T, store *countingListStore, want int32) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for store.calls.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("ListActive calls = %d, want %d", store.calls.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAPISubscriptionStoreSendsSealedTokenOnCreate(t *testing.T) {
	sealed := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			AuthorizationContext string `json:"authorization_context"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		sealed <- body.AuthorizationContext
		_, _ = w.Write([]byte(`{"id":"sub"}`))
	}))
	defer server.Close()
	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	if _, err := store.CreateOrRefresh(context.Background(), SubscriptionRecord{AuthorizationContext: "sealed-token"}); err != nil {
		t.Fatal(err)
	}
	if got := <-sealed; got != "sealed-token" {
		t.Fatalf("authorization_context = %q, want the sealed token", got)
	}
}

func TestParseBoundedSince(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)

	valid, err := parseBoundedSince(now.Add(-30*time.Minute).Format(time.RFC3339), now)
	if err != nil {
		t.Fatalf("expected valid since, got %v", err)
	}
	if !valid.Equal(now.Add(-30 * time.Minute)) {
		t.Fatalf("got %v, want %v", valid, now.Add(-30*time.Minute))
	}
	for _, bad := range []string{
		"not-a-timestamp",
		now.Add(-2 * time.Hour).Format(time.RFC3339),
		now.Add(5 * time.Minute).Format(time.RFC3339),
	} {
		if _, err := parseBoundedSince(bad, now); err == nil {
			t.Fatalf("parseBoundedSince(%q) = nil, want error", bad)
		}
	}
}

func TestWebhookDispatcherSkipsPausedBackoffAndInvestigationCompleted(t *testing.T) {
	previousLogger := slog.Default()
	handler := &webhookLogHandler{records: make(chan slog.Record, 16)}
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	store := &countingListStore{subs: []SubscriptionRecord{
		{ID: "sub-paused", EventName: EventAlertStateChanged, Status: "paused"},
		{ID: "sub-backoff", EventName: EventAlertStateChanged, Status: "active", NextRetryAt: now.Add(time.Minute)},
		{ID: "sub-inv", EventName: EventInvestigationCompleted, Status: "active"},
	}}
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.now = func() time.Time { return now }
	mgr.SetSubscriptionStoreForTests(store)

	active, err := mgr.dispatchScheduledWebhooks(context.Background())
	if active != 3 || err != nil {
		t.Fatalf("dispatch = (%d, %v), want (3, nil)", active, err)
	}
	if got := len(handler.records); got != 0 {
		t.Fatalf("skipped subscriptions logged %d records, want 0", got)
	}
}

// The pause and backoff guards only work in production if the API store
// decodes status and next_retry_at, so dispatch runs through the real store.
func TestDispatchHonorsPauseAndBackoffTheAPIReports(t *testing.T) {
	const callbackURL = "https://subscriber.example/hook"
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name        string
		status      string
		nextRetryAt string
		wantPolls   int32
	}{
		{"active", "active", "", 1},
		{"paused", "paused", "", 0},
		{"backoff ends in 1s", "active", now.Add(time.Second).Format(time.RFC3339), 0},
		{"backoff ends now", "active", now.Format(time.RFC3339), 1},
		{"backoff ended 1s ago", "active", now.Add(-time.Second).Format(time.RFC3339), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var polls atomic.Int32
			var sealed string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/mcp_event_subscriptions") {
					sub := map[string]any{
						"id": "sub-1", "event_name": EventAlertStateChanged, "callback_url": callbackURL,
						"status": tc.status, "authorization_context": sealed,
					}
					if tc.nextRetryAt != "" {
						sub["next_retry_at"] = tc.nextRetryAt
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []map[string]any{sub}})
					return
				}
				polls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []any{}})
			}))
			defer server.Close()
			mgr := NewManager(server.Client(), testConfig(server.URL), nil)
			mgr.now = func() time.Time { return now }
			sealed = sealedTestToken(t, mgr, "", callbackURL)
			mgr.SetSubscriptionStoreForTests(NewAPISubscriptionStore(server.Client(), testConfig(server.URL)))

			if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := polls.Load(); got != tc.wantPolls {
				t.Fatalf("upstream polls = %d, want %d", got, tc.wantPolls)
			}
		})
	}
}

func TestListSubscriptionsOmitsSecretsAndAuthorizationContext(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	store := &countingListStore{subs: []SubscriptionRecord{
		{
			ID:                   "sub-1",
			EventName:            EventAlertStateChanged,
			CallbackURL:          "https://client.example.com/hook",
			Secret:               "whsec_super_secret",
			AuthorizationContext: "sealed-caller-token",
			Status:               "active",
			DeliveryStatus:       "healthy",
			RefreshBefore:        now.Add(58 * time.Minute).Format(time.RFC3339),
			ExpiresAt:            now.Add(time.Hour),
			FailureCount:         1,
			LastError:            "temporary 503",
		},
	}}
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)

	res, err := mgr.ListSubscriptions(context.Background())
	if err != nil {
		t.Fatalf("ListSubscriptions failed: %v", err)
	}
	if len(res.Subscriptions) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(res.Subscriptions))
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"whsec_super_secret", "sealed-caller-token", "authorization_context", "authorizationContext", "secret"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("ListSubscriptions JSON leaked %q: %s", forbidden, raw)
		}
	}
}

func TestTestSubscriptionViaMemoryStore(t *testing.T) {
	var receivedBody []byte
	var receivedSig string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedSig = r.Header.Get("webhook-signature")
		receivedBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer hook.Close()

	store := NewMemorySubscriptionStore()
	store.httpClient = hook.Client()
	store.items["sub-test-1"] = SubscriptionRecord{
		ID:             "sub-test-1",
		EventName:      EventAlertStateChanged,
		CallbackURL:    hook.URL,
		Secret:         "whsec_c2VjcmV0",
		DeliveryStatus: "healthy",
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
	}
	mgr := NewManager(hook.Client(), models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)

	res, err := mgr.TestSubscription(context.Background(), &TestEventParams{ID: "sub-test-1"})
	if err != nil {
		t.Fatalf("TestSubscription failed: %v", err)
	}
	if !res.Delivered || res.SubscriptionID != "sub-test-1" || !strings.HasPrefix(res.EventID, "evt_test_") {
		t.Fatalf("unexpected TestSubscription result: %+v", res)
	}
	if !strings.HasPrefix(receivedSig, "v1,") || !strings.Contains(string(receivedBody), `"synthetic":true`) {
		t.Fatalf("unexpected webhook delivery: sig=%q body=%s", receivedSig, receivedBody)
	}
}

func TestTestSubscriptionUsesFreshWebhookID(t *testing.T) {
	var mu sync.Mutex
	var headerIDs, bodyIDs []string
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			EventID string `json:"eventId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		headerIDs = append(headerIDs, r.Header.Get("webhook-id"))
		bodyIDs = append(bodyIDs, payload.EventID)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	store := NewMemorySubscriptionStore()
	store.httpClient = hook.Client()
	store.items["sub-1"] = SubscriptionRecord{
		ID:          "sub-1",
		EventName:   EventAlertStateChanged,
		CallbackURL: hook.URL,
		Secret:      "whsec_c2VjcmV0",
		ExpiresAt:   time.Now().UTC().Add(time.Hour),
	}

	var resultIDs []string
	for range 2 {
		res, err := store.Test(context.Background(), "sub-1")
		if err != nil || !res.Delivered {
			t.Fatalf("Test = %+v, %v", res, err)
		}
		resultIDs = append(resultIDs, res.EventID)
	}
	hook.Close()

	if resultIDs[0] == resultIDs[1] {
		t.Fatalf("webhook ids = %q, want distinct per test delivery", resultIDs)
	}
	if !slices.Equal(headerIDs, resultIDs) || !slices.Equal(bodyIDs, resultIDs) {
		t.Fatalf("header ids = %q, body ids = %q, result ids = %q", headerIDs, bodyIDs, resultIDs)
	}
}

func TestExpiredSubscriptionCannotBeTested(t *testing.T) {
	var deliveries atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		deliveries.Add(1)
	}))
	defer hook.Close()

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store := NewMemorySubscriptionStore()
	store.httpClient = hook.Client()
	store.now = func() time.Time { return now }
	store.items["sub-1"] = SubscriptionRecord{
		ID:          "sub-1",
		EventName:   EventAlertStateChanged,
		CallbackURL: hook.URL,
		Secret:      "whsec_c2VjcmV0",
		ExpiresAt:   now.Add(time.Minute),
	}

	if res, err := store.Test(context.Background(), "sub-1"); err != nil || !res.Delivered {
		t.Fatalf("Test while active = %+v, %v; want delivered", res, err)
	}
	now = now.Add(2 * time.Minute)
	_, err := store.Test(context.Background(), "sub-1")
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
		t.Fatalf("Test after expiry error = %v, want code %d", err, CodeNotFound)
	}
	if got := deliveries.Load(); got != 1 {
		t.Fatalf("deliveries = %d, want 1 (none after expiry)", got)
	}
	if _, ok := store.items["sub-1"]; ok {
		t.Fatal("expired subscription still stored, want it removed as ListActive does")
	}
}

func TestAPISubscriptionStoreTestDistinguishesMissingRouteFromMissingSubscription(t *testing.T) {
	cases := []struct {
		name      string
		listFound bool
		wantCode  int64
	}{
		{"backend without subscriptions", false, CodeUnsupported},
		{"unknown subscription", true, CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.listFound && r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions" {
					_, _ = w.Write([]byte(`{"subscriptions":[]}`))
					return
				}
				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
			_, err := store.Test(context.Background(), "missing")
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != tc.wantCode {
				t.Fatalf("error = %v, want code %d", err, tc.wantCode)
			}
		})
	}
}

func TestTestSubscriptionReportsFailedDelivery(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer hook.Close()

	store := NewMemorySubscriptionStore()
	store.httpClient = hook.Client()
	store.items["sub-test-1"] = SubscriptionRecord{
		ID:          "sub-test-1",
		EventName:   EventAlertStateChanged,
		CallbackURL: hook.URL,
		Secret:      "whsec_c2VjcmV0",
		ExpiresAt:   time.Now().UTC().Add(time.Hour),
	}
	mgr := NewManager(hook.Client(), models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)

	res, err := mgr.TestSubscription(context.Background(), &TestEventParams{ID: "sub-test-1"})
	if err != nil {
		t.Fatalf("TestSubscription failed: %v", err)
	}
	if res.Delivered || res.DeliveryStatus != "failing" || !strings.Contains(res.Error, "status 500") {
		t.Fatalf("failed delivery result = %+v, want delivered=false, failing, status 500", res)
	}
}

// Both stores report why a test delivery failed; the API's text is sanitized
// like any other upstream text.
func TestAPISubscriptionStoreTestReportsFailureReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"delivered":false,"subscription_id":"sub-1","event_id":"evt_test_1",` +
			`"delivery_status":"failing","error":"callback https://client.example/hook?token=abc returned 500"}`))
	}))
	defer server.Close()

	store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
	res, err := store.Test(context.Background(), "sub-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Delivered || res.DeliveryStatus != "failing" || res.Error != "callback [redacted-url] returned 500" {
		t.Fatalf("result = %+v, want a failing delivery with the sanitized reason", res)
	}
}

func TestMemoryTestFailureAppearsInSubscriptionList(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer hook.Close()

	store := NewMemorySubscriptionStore()
	store.httpClient = hook.Client()
	store.items["sub-test-1"] = SubscriptionRecord{
		ID:             "sub-test-1",
		EventName:      EventAlertStateChanged,
		CallbackURL:    hook.URL,
		Secret:         "whsec_c2VjcmV0",
		ExpiresAt:      time.Now().UTC().Add(time.Hour),
		DeliveryStatus: "healthy",
	}
	mgr := NewManager(hook.Client(), models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)
	listed := func() SubscriptionSummary {
		t.Helper()
		list, err := mgr.ListSubscriptions(context.Background())
		if err != nil || len(list.Subscriptions) != 1 {
			t.Fatalf("ListSubscriptions = %+v, %v; want one subscription", list, err)
		}
		return list.Subscriptions[0]
	}

	res, err := mgr.TestSubscription(context.Background(), &TestEventParams{ID: "sub-test-1"})
	if err != nil || res.Delivered {
		t.Fatalf("TestSubscription = %+v, %v; want failed delivery", res, err)
	}
	got := listed()
	if got.DeliveryStatus != "failing" || got.FailureCount != 1 || got.LastError != res.Error {
		t.Fatalf("after failed test: status %q, failures %d, error %q; want failing, 1, %q", got.DeliveryStatus, got.FailureCount, got.LastError, res.Error)
	}

	fail.Store(false)
	res, err = mgr.TestSubscription(context.Background(), &TestEventParams{ID: "sub-test-1"})
	if err != nil || !res.Delivered || res.DeliveryStatus != "healthy" {
		t.Fatalf("TestSubscription = %+v, %v; want healthy delivery", res, err)
	}
	got = listed()
	if got.DeliveryStatus != "healthy" || got.FailureCount != 0 || got.LastError != "" || got.LastDeliveredAt == "" {
		t.Fatalf("after successful test: %+v; want healthy, no failures, delivery time set", got)
	}
}

func TestMemoryTestDoesNotRecreateDeletedSubscription(t *testing.T) {
	store := NewMemorySubscriptionStore()
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		store.mu.Lock()
		delete(store.items, "sub-test-1")
		store.mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer hook.Close()
	store.httpClient = hook.Client()
	store.items["sub-test-1"] = SubscriptionRecord{
		ID:          "sub-test-1",
		EventName:   EventAlertStateChanged,
		CallbackURL: hook.URL,
		Secret:      "whsec_c2VjcmV0",
		ExpiresAt:   time.Now().UTC().Add(time.Hour),
	}

	if _, err := store.Test(context.Background(), "sub-test-1"); err != nil {
		t.Fatalf("Test failed: %v", err)
	}
	if _, ok := store.items["sub-test-1"]; ok {
		t.Fatal("failed test delivery recreated a subscription deleted mid-delivery")
	}

	store.items["sub-test-1"] = SubscriptionRecord{
		ID:          "sub-test-1",
		EventName:   EventAlertStateChanged,
		CallbackURL: hook.URL,
		Secret:      "whsec_c2VjcmV0",
		ExpiresAt:   time.Now().UTC().Add(time.Hour),
	}
	if err := store.Deliver(context.Background(), store.items["sub-test-1"], EventOccurrence{EventID: "evt-1"}, "cursor-1"); err == nil {
		t.Fatal("Deliver succeeded, want the callback's 500")
	}
	if _, ok := store.items["sub-test-1"]; ok {
		t.Fatal("failed scheduled delivery recreated a subscription deleted mid-delivery")
	}
}

func TestMemoryDeliveryOutcomeIgnoresRefreshedSubscription(t *testing.T) {
	// Only what each caller records on the store is asserted here; the returned
	// delivery results are covered by the callers' own tests.
	deliver := map[string]func(*testing.T, *MemorySubscriptionStore, SubscriptionRecord){
		"events/test": func(t *testing.T, store *MemorySubscriptionStore, record SubscriptionRecord) {
			if _, err := store.Test(context.Background(), record.ID); err != nil {
				t.Fatalf("Test failed: %v", err)
			}
		},
		"scheduled": func(_ *testing.T, store *MemorySubscriptionStore, record SubscriptionRecord) {
			store.Deliver(context.Background(), record, EventOccurrence{EventID: "evt-1", Name: record.EventName}, "cursor-1")
		},
	}
	for caller, send := range deliver {
		for _, oldStatus := range []int{http.StatusOK, http.StatusInternalServerError} {
			t.Run(fmt.Sprintf("%s/%d", caller, oldStatus), func(t *testing.T) {
				newHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var challenge struct {
						Challenge string `json:"challenge"`
					}
					if err := json.NewDecoder(r.Body).Decode(&challenge); err != nil {
						t.Errorf("decode challenge: %v", err)
					}
					if err := json.NewEncoder(w).Encode(challenge); err != nil {
						t.Errorf("echo challenge: %v", err)
					}
				}))
				defer newHook.Close()

				store := NewMemorySubscriptionStore()
				oldHook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, err := store.CreateOrRefresh(context.Background(), SubscriptionRecord{
						ID:          "sub-test-1",
						EventName:   EventAlertStateChanged,
						CallbackURL: newHook.URL,
						ExpiresAt:   time.Now().UTC().Add(time.Hour),
					})
					if err != nil {
						t.Errorf("refresh during delivery failed: %v", err)
					}
					w.WriteHeader(oldStatus)
				}))
				defer oldHook.Close()
				store.httpClient = oldHook.Client()
				store.items["sub-test-1"] = SubscriptionRecord{
					ID:          "sub-test-1",
					EventName:   EventAlertStateChanged,
					CallbackURL: oldHook.URL,
					Secret:      "whsec_c2VjcmV0",
					ExpiresAt:   time.Now().UTC().Add(time.Hour),
				}

				send(t, store, store.items["sub-test-1"])
				got := store.items["sub-test-1"]
				if got.CallbackURL != newHook.URL {
					t.Fatalf("callback = %q, want refreshed %q", got.CallbackURL, newHook.URL)
				}
				if got.DeliveryStatus != "healthy" || got.FailureCount != 0 || got.LastError != "" || got.LastDeliveredAt != "" {
					t.Fatalf("refreshed subscription took the old callback's outcome: %+v", got)
				}
			})
		}
	}
}

func TestTestSubscriptionRejectsMissingID(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(NewMemorySubscriptionStore())
	for _, params := range []*TestEventParams{nil, {ID: "  "}} {
		_, err := mgr.TestSubscription(context.Background(), params)
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams {
			t.Fatalf("params %+v: error = %v, want invalid params", params, err)
		}
	}
}

// A callback URL can carry tokens in its path or query, so a rejection must
// never quote it back into error text and logs.
func TestSubscribeRejectsMalformedURLWithoutEchoingIt(t *testing.T) {
	mgr := NewManager(http.DefaultClient, testConfig("http://unused.test"), nil)
	mgr.SetSubscriptionStoreForTests(NewMemorySubscriptionStore())
	for _, raw := range []string{"ht!tp://%%sentinel-host", "https://sentinel-host/%zz", "https://[sentinel-host"} {
		_, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: raw, Secret: "whsec_c2VjcmV0"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams {
			t.Fatalf("url %q: error = %v, want invalid params", raw, err)
		}
		if strings.Contains(rpcErr.Message, "sentinel") {
			t.Errorf("url %q: error echoes the URL: %q", raw, rpcErr.Message)
		}
	}
}

// The SDK's own decode error echoes the raw params, _meta included, so a
// non-string id must decode and be refused by the handler instead.
func TestSubscriptionIDMethodsRejectNonStringIDWithoutEcho(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(NewMemorySubscriptionStore())
	raw := []byte(`{"id":123,"_meta":{"note":"sentinel-meta"}}`)

	var testParams TestEventParams
	var unsubscribeParams UnsubscribeEventsParams
	for name, params := range map[string]any{"events/test": &testParams, "events/unsubscribe": &unsubscribeParams} {
		if err := json.Unmarshal(raw, params); err != nil {
			t.Fatalf("%s: decoding a non-string id failed, so the SDK would echo the params: %v", name, err)
		}
	}
	_, testErr := mgr.TestSubscription(context.Background(), &testParams)
	_, unsubscribeErr := mgr.Unsubscribe(context.Background(), &unsubscribeParams)
	for name, err := range map[string]error{"events/test": testErr, "events/unsubscribe": unsubscribeErr} {
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "id must be a string" {
			t.Errorf("%s error = %v, want invalid params %q", name, err, "id must be a string")
		}
	}
	if testParams.Meta["note"] != "sentinel-meta" {
		t.Errorf("_meta = %v, want it decoded", testParams.Meta)
	}
}

func TestWebhookDispatcherSkipsChangeEventRecordedWithoutWarn(t *testing.T) {
	previousLogger := slog.Default()
	handler := &webhookLogHandler{records: make(chan slog.Record, 16)}
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	store := &countingListStore{subs: []SubscriptionRecord{
		{ID: "sub-change-1", EventName: EventChangeEventRecorded, AuthorizationContext: ""},
	}}
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(store)

	active, err := mgr.dispatchScheduledWebhooks(context.Background())
	if active != 1 || err != nil {
		t.Fatalf("dispatch = (%d, %v), want (1, nil)", active, err)
	}
	if got := len(handler.records); got != 0 {
		t.Fatalf("change event skip logged %d records, want 0", got)
	}
}

type cappingCreateStore struct {
	countingListStore
	cappedExpiry time.Time
}

func (s *cappingCreateStore) CreateOrRefresh(_ context.Context, r SubscriptionRecord) (SubscriptionRecord, error) {
	r.ID = "sub-capped-1"
	r.ExpiresAt = s.cappedExpiry
	r.RefreshBefore = s.cappedExpiry.Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	r.DeliveryStatus = "healthy"
	return r, nil
}

func TestSubscribeReportsCappedByTokenExpiry(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	capped := now.Add(10 * time.Minute)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer api.Close()
	mgr := NewManager(api.Client(), testConfig(api.URL), nil)
	mgr.now = func() time.Time { return now }
	mgr.SetSubscriptionStoreForTests(&cappingCreateStore{cappedExpiry: capped})

	res, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name: EventAlertStateChanged,
		Delivery: DeliveryConfig{
			Mode:   DeliveryModeWebhook,
			URL:    "https://client.example.com/hook",
			Secret: "whsec_c2VjcmV0",
		},
		TTLMs: int64(time.Hour / time.Millisecond),
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if !res.CappedByTokenExpiry {
		t.Fatalf("CappedByTokenExpiry = false, want true")
	}
	wantEffective := int64(10 * time.Minute / time.Millisecond)
	if res.EffectiveTTLMs != wantEffective {
		t.Fatalf("EffectiveTTLMs = %d, want %d", res.EffectiveTTLMs, wantEffective)
	}
}

func TestSubscribeOmitsCappedByTokenExpiryWhenTTLHonoured(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	// The API stamps expiry slightly after the request; within the slack that is not a cap.
	honoured := now.Add(time.Hour - 2*time.Second)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer api.Close()
	mgr := NewManager(api.Client(), testConfig(api.URL), nil)
	mgr.now = func() time.Time { return now }
	mgr.SetSubscriptionStoreForTests(&cappingCreateStore{cappedExpiry: honoured})

	res, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name: EventAlertStateChanged,
		Delivery: DeliveryConfig{
			Mode:   DeliveryModeWebhook,
			URL:    "https://client.example.com/hook",
			Secret: "whsec_c2VjcmV0",
		},
		TTLMs: int64(time.Hour / time.Millisecond),
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	encoded, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "cappedByTokenExpiry") {
		t.Fatalf("result = %s, want cappedByTokenExpiry omitted", encoded)
	}
	if want := honoured.Sub(now).Milliseconds(); res.EffectiveTTLMs != want {
		t.Fatalf("EffectiveTTLMs = %d, want %d", res.EffectiveTTLMs, want)
	}
}

// slowHandshakeStore keeps the requested expiry but advances the clock, as a
// slow callback challenge does inside CreateOrRefresh.
type slowHandshakeStore struct {
	countingListStore
	advance func()
}

func (s *slowHandshakeStore) CreateOrRefresh(_ context.Context, r SubscriptionRecord) (SubscriptionRecord, error) {
	s.advance()
	r.ID = "sub-slow-1"
	return r, nil
}

func TestSubscribeHandshakeLatencyIsNotTokenExpiryCap(t *testing.T) {
	start := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	handshake := 6 * time.Second
	now := start
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer api.Close()
	mgr := NewManager(api.Client(), testConfig(api.URL), nil)
	mgr.now = func() time.Time { return now }
	mgr.SetSubscriptionStoreForTests(&slowHandshakeStore{advance: func() { now = now.Add(handshake) }})

	res, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name: EventAlertStateChanged,
		Delivery: DeliveryConfig{
			Mode:   DeliveryModeWebhook,
			URL:    "https://client.example.com/hook",
			Secret: "whsec_c2VjcmV0",
		},
		TTLMs: int64(time.Hour / time.Millisecond),
	})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if res.CappedByTokenExpiry {
		t.Fatalf("CappedByTokenExpiry = true after a %v handshake with the requested expiry kept", handshake)
	}
	if want := (time.Hour - handshake).Milliseconds(); res.EffectiveTTLMs != want {
		t.Fatalf("EffectiveTTLMs = %d, want %d", res.EffectiveTTLMs, want)
	}
}

func TestUnsubscribeByKeyViaMemoryStore(t *testing.T) {
	now := time.Now().UTC()
	newStore := func() (*MemorySubscriptionStore, *Manager) {
		store := NewMemorySubscriptionStore()
		mgr := NewManager(http.DefaultClient, models.Config{}, nil)
		mgr.SetSubscriptionStoreForTests(store)
		return store, mgr
	}

	t.Run("matches_event_args_and_url_and_preserves_siblings", func(t *testing.T) {
		store, mgr := newStore()
		store.items["sub-match"] = SubscriptionRecord{
			ID: "sub-match", EventName: EventAlertStateChanged,
			Arguments:   json.RawMessage(`{"service_name":"checkout","env":"prod"}`),
			CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}
		store.items["sub-other-args"] = SubscriptionRecord{
			ID: "sub-other-args", EventName: EventAlertStateChanged,
			Arguments:   json.RawMessage(`{"service_name":"billing","env":"prod"}`),
			CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}
		store.items["sub-other-url"] = SubscriptionRecord{
			ID: "sub-other-url", EventName: EventAlertStateChanged,
			Arguments:   json.RawMessage(`{"service_name":"checkout","env":"prod"}`),
			CallbackURL: "https://other.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}
		store.items["sub-other-event"] = SubscriptionRecord{
			ID: "sub-other-event", EventName: EventChangeEventRecorded,
			Arguments:   json.RawMessage(`{"service_name":"checkout","env":"prod"}`),
			CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}

		// Reordered keys and whitespace still match sub-match.
		res, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: json.RawMessage(`{ "env" : "prod" , "service_name" : "checkout" }`),
			Delivery:  &UnsubscribeDeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://client.example.com/hook"},
		})
		if err != nil || res.ResultType != "complete" {
			t.Fatalf("Unsubscribe = %+v, %v; want complete", res, err)
		}
		if _, ok := store.items["sub-match"]; ok {
			t.Fatal("matched subscription still present after unsubscribe")
		}
		for _, kept := range []string{"sub-other-args", "sub-other-url", "sub-other-event"} {
			if _, ok := store.items[kept]; !ok {
				t.Fatalf("sibling subscription %s was unexpectedly removed", kept)
			}
		}

		_, err = mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: json.RawMessage(`{"env":"prod","service_name":"checkout"}`),
			Delivery:  &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
			t.Fatalf("second keyed unsubscribe err = %v, want code %d", err, CodeNotFound)
		}
	})

	t.Run("empty_arguments_equivalence", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			stored    json.RawMessage
			requested json.RawMessage
		}{
			{"nil_stored_empty_object_requested", nil, json.RawMessage(`{}`)},
			{"empty_object_stored_nil_requested", json.RawMessage(`{}`), nil},
			{"empty_object_stored_null_requested", json.RawMessage(`{}`), json.RawMessage(`null`)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store, mgr := newStore()
				store.items["sub-empty"] = SubscriptionRecord{
					ID: "sub-empty", EventName: EventAlertStateChanged, Arguments: tc.stored,
					CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
				}
				if _, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
					Name:      EventAlertStateChanged,
					Arguments: tc.requested,
					Delivery:  &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
				}); err != nil {
					t.Fatalf("Unsubscribe: %v", err)
				}
				if len(store.items) != 0 {
					t.Fatalf("remaining items = %d, want 0", len(store.items))
				}
			})
		}
	})

	t.Run("deletes_all_duplicate_matches", func(t *testing.T) {
		store, mgr := newStore()
		for _, id := range []string{"sub-dup-1", "sub-dup-2"} {
			store.items[id] = SubscriptionRecord{
				ID: id, EventName: EventAlertStateChanged,
				CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
			}
		}
		if _, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		}); err != nil {
			t.Fatalf("Unsubscribe: %v", err)
		}
		if len(store.items) != 0 {
			t.Fatalf("remaining items = %d, want 0", len(store.items))
		}
	})

	t.Run("validation_errors_avoid_store_calls", func(t *testing.T) {
		store := &countingListStore{}
		mgr := NewManager(http.DefaultClient, models.Config{}, nil)
		mgr.SetSubscriptionStoreForTests(store)

		cases := []struct {
			name     string
			params   *UnsubscribeEventsParams
			wantCode int64
		}{
			{"nil_params", nil, jsonrpc.CodeInvalidParams},
			{"empty_params", &UnsubscribeEventsParams{}, jsonrpc.CodeInvalidParams},
			{"missing_name", &UnsubscribeEventsParams{Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"}}, jsonrpc.CodeInvalidParams},
			{"missing_delivery_url", &UnsubscribeEventsParams{Name: EventAlertStateChanged, Delivery: &UnsubscribeDeliveryConfig{}}, jsonrpc.CodeInvalidParams},
			{"http_url_rejected", &UnsubscribeEventsParams{Name: EventAlertStateChanged, Delivery: &UnsubscribeDeliveryConfig{URL: "http://sentinel.example.com/hook"}}, jsonrpc.CodeInvalidParams},
			{"malformed_url_rejected", &UnsubscribeEventsParams{Name: EventAlertStateChanged, Delivery: &UnsubscribeDeliveryConfig{URL: "https://sentinel.example.com/%zz"}}, jsonrpc.CodeInvalidParams},
			{"non_object_arguments", &UnsubscribeEventsParams{Name: EventAlertStateChanged, Arguments: json.RawMessage(`[1,2]`), Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"}}, jsonrpc.CodeInvalidParams},
			{"non_webhook_mode", &UnsubscribeEventsParams{Name: EventAlertStateChanged, Delivery: &UnsubscribeDeliveryConfig{Mode: DeliveryModePoll, URL: "https://client.example.com/hook"}}, CodeUnsupported},
		}
		for _, tc := range cases {
			_, err := mgr.Unsubscribe(context.Background(), tc.params)
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != tc.wantCode {
				t.Errorf("%s: err = %v, want code %d", tc.name, err, tc.wantCode)
				continue
			}
			if strings.Contains(rpcErr.Message, "sentinel") {
				t.Errorf("%s: error leaked URL: %q", tc.name, rpcErr.Message)
			}
		}
		if got := store.calls.Load(); got != 0 {
			t.Fatalf("ListActive called %d times on invalid params, want 0", got)
		}
	})

	t.Run("non_string_or_non_object_key_fields_do_not_fail_unmarshal", func(t *testing.T) {
		store := &countingListStore{}
		mgr := NewManager(http.DefaultClient, models.Config{}, nil)
		mgr.SetSubscriptionStoreForTests(store)

		for _, tc := range []struct {
			name    string
			raw     string
			wantMsg string
		}{
			{"non_string_name", `{"name":123,"delivery":{"url":"https://client.example.com/hook"},"_meta":{"note":"sentinel-meta"}}`, "name must be a string"},
			{"non_object_delivery", `{"name":"last9.alert.state_changed","delivery":"bad","_meta":{"note":"sentinel-meta"}}`, "delivery must be an object with a string url"},
			{"non_string_delivery_url", `{"name":"last9.alert.state_changed","delivery":{"url":123},"_meta":{"note":"sentinel-meta"}}`, "delivery must be an object with a string url"},
		} {
			var params UnsubscribeEventsParams
			if err := json.Unmarshal([]byte(tc.raw), &params); err != nil {
				t.Fatalf("%s: Unmarshal failed (SDK would echo _meta): %v", tc.name, err)
			}
			if params.Meta["note"] != "sentinel-meta" {
				t.Fatalf("%s: _meta = %v, want decoded", tc.name, params.Meta)
			}
			_, err := mgr.Unsubscribe(context.Background(), &params)
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != tc.wantMsg {
				t.Errorf("%s: err = %v, want invalid params %q", tc.name, err, tc.wantMsg)
			}
		}
		if got := store.calls.Load(); got != 0 {
			t.Fatalf("ListActive called %d times on malformed key fields, want 0", got)
		}
	})

	t.Run("read_only_rejects_keyed_unsubscribe_without_store_calls", func(t *testing.T) {
		store := &countingListStore{}
		cfg := models.Config{}
		cfg.ToolFilter.ReadOnly = true
		mgr := NewManager(http.DefaultClient, cfg, nil)
		mgr.SetSubscriptionStoreForTests(store)

		_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeUnsupported {
			t.Fatalf("read-only err = %v, want code %d", err, CodeUnsupported)
		}
		if got := store.calls.Load(); got != 0 {
			t.Fatalf("ListActive called %d times in read-only mode, want 0", got)
		}
	})
}

func TestUnsubscribeByKeyViaAPISubscriptionStore(t *testing.T) {
	t.Run("resolves_jsonb_formatted_args_and_deletes_match", func(t *testing.T) {
		var mu sync.Mutex
		var deleted []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions":
				_, _ = w.Write([]byte(`{"subscriptions":[` +
					`{"id":"sub-other","event_name":"last9.alert.state_changed","arguments":{"env":"staging","service_name":"checkout"},"callback_url":"https://client.example.com/hook","status":"active"},` +
					`{"id":"sub-target","event_name":"last9.alert.state_changed","arguments":{"env":"prod","service_name":"checkout"},"callback_url":"https://client.example.com/hook","status":"active"}` +
					`]}`))
			case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/mcp_event_subscriptions/"):
				mu.Lock()
				deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/mcp_event_subscriptions/"))
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			default:
				t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		mgr := NewManager(server.Client(), testConfig(server.URL), nil)
		res, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: json.RawMessage(`{"service_name":"checkout","env":"prod"}`),
			Delivery:  &UnsubscribeDeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://client.example.com/hook"},
		})
		if err != nil || res.ResultType != "complete" {
			t.Fatalf("Unsubscribe = %+v, %v; want complete", res, err)
		}
		if !slices.Equal(deleted, []string{"sub-target"}) {
			t.Fatalf("deleted IDs = %v, want [sub-target]", deleted)
		}
	})

	t.Run("backend_without_subscriptions_returns_unsupported", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		mgr := NewManager(server.Client(), testConfig(server.URL), nil)
		_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeUnsupported {
			t.Fatalf("err = %v, want code %d", err, CodeUnsupported)
		}
	})

	t.Run("no_matching_subscription_returns_not_found_without_delete", func(t *testing.T) {
		var deletes atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions" {
				_, _ = w.Write([]byte(`{"subscriptions":[{"id":"sub-1","event_name":"last9.alert.state_changed","arguments":{},"callback_url":"https://other.example.com/hook","status":"active"}]}`))
				return
			}
			if r.Method == http.MethodDelete {
				deletes.Add(1)
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		mgr := NewManager(server.Client(), testConfig(server.URL), nil)
		_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
			t.Fatalf("err = %v, want code %d", err, CodeNotFound)
		}
		if got := deletes.Load(); got != 0 {
			t.Fatalf("DELETE calls = %d, want 0", got)
		}
	})

	t.Run("concurrent_delete_race_returns_not_found", func(t *testing.T) {
		var listCalls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions":
				if listCalls.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"subscriptions":[{"id":"sub-race","event_name":"last9.alert.state_changed","arguments":{},"callback_url":"https://client.example.com/hook","status":"active"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"subscriptions":[]}`))
			case r.Method == http.MethodDelete && r.URL.Path == "/mcp_event_subscriptions/sub-race":
				w.WriteHeader(http.StatusNotFound)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		mgr := NewManager(server.Client(), testConfig(server.URL), nil)
		_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
			t.Fatalf("err = %v, want code %d", err, CodeNotFound)
		}
	})
}
