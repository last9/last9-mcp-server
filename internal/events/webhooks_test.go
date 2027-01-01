package events

import (
	"context"
	"encoding/base64"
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

// A failed subscription listing is not a confirmed absence: key-based
// unsubscribe must not report NotFound, and refresh must not create a duplicate.
func TestWebhookKeyLookupPropagatesListFailure(t *testing.T) {
	faults := map[string]http.HandlerFunc{
		"service unavailable": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"gateway timeout":     func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusGatewayTimeout) },
		"dropped connection": func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
		"truncated body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "4096")
			_, _ = w.Write([]byte(`{"subscriptions":[{"id":"sub`))
		},
	}
	for name, fault := range faults {
		t.Run(name, func(t *testing.T) {
			var writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/mcp_event_subscriptions") {
					if r.Method != http.MethodGet {
						writes.Add(1)
					}
					fault(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"timestamp":1765965600,"window":900,"alert_rules":[]}`))
			}))
			defer server.Close()
			mgr := NewManager(server.Client(), testConfig(server.URL), nil)
			mgr.SetSubscriptionStoreForTests(NewAPISubscriptionStore(server.Client(), testConfig(server.URL)))
			const hookURL = "https://receiver.example/hook"

			_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: &UnsubscribeDeliveryConfig{URL: hookURL},
			})
			var rpcErr *jsonrpc.Error
			if err == nil || (errors.As(err, &rpcErr) && rpcErr.Code == CodeNotFound) {
				t.Fatalf("unsubscribe err = %v, want the listing failure", err)
			}

			_, err = mgr.Subscribe(context.Background(), &SubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="},
			})
			if err == nil {
				t.Fatal("subscribe succeeded, want the listing failure")
			}
			if got := writes.Load(); got != 0 {
				t.Fatalf("sent %d create or delete requests after the listing failed, want 0", got)
			}
		})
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

func newWebhookTestManager(t *testing.T, handler http.HandlerFunc) (*Manager, *MemorySubscriptionStore, *httptest.Server) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp":   1765965600,
			"window":      900,
			"alert_rules": []any{},
		})
	}))
	t.Cleanup(upstream.Close)
	receiver := httptest.NewTLSServer(handler)
	t.Cleanup(receiver.Close)
	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	memStore := NewMemorySubscriptionStore()
	memStore.SetHTTPClientForTests(receiver.Client())
	mgr.SetSubscriptionStoreForTests(memStore)
	return mgr, memStore, receiver
}

func verificationEchoHandler(t *testing.T, extra func(r *http.Request, msg map[string]any, w http.ResponseWriter)) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg map[string]any
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("decode webhook body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg["type"] == "verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		if extra != nil {
			extra(r, msg, w)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

func TestWebhookSubscribeRefreshAndUnsubscribeByKey(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var seenChallengeType, seenChallengeID string
	mgr, store, receiver := newWebhookTestManager(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg map[string]any
		_ = json.Unmarshal(body, &msg)
		if tStr, ok := msg["type"].(string); ok {
			seenChallengeType = tStr
			seenChallengeID = r.Header.Get("webhook-id")
			if _, hasSubID := msg["subscriptionId"]; hasSubID {
				t.Errorf("verification envelope should not include subscriptionId body field: %v", msg)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	callerA := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	callerB := verifiedCaller(t, callerClaims(map[string]any{"email": "b@example.test"}))
	hookURL := receiver.URL + "/hook"

	first, err := mgr.Subscribe(callerA, &SubscribeEventsParams{
		Name:      EventAlertStateChanged,
		Arguments: json.RawMessage(`{"severity":"critical","state":"firing"}`),
		Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenChallengeType != "verification" {
		t.Fatalf("challenge type = %q, want verification", seenChallengeType)
	}
	if !strings.HasPrefix(seenChallengeID, "msg_verification_") {
		t.Fatalf("challenge webhook-id = %q, want msg_verification_ prefix", seenChallengeID)
	}
	if !strings.HasPrefix(first.ID, "sub_") {
		t.Fatalf("subscription id = %q, want sub_ prefix", first.ID)
	}

	// Refresh with reordered argument keys and no ID should reuse the existing subscription.
	refreshed, err := mgr.Subscribe(callerA, &SubscribeEventsParams{
		Name:      EventAlertStateChanged,
		Arguments: json.RawMessage(`{"state":"firing","severity":"critical"}`),
		Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.ID != first.ID {
		t.Fatalf("refreshed id = %q, want %q", refreshed.ID, first.ID)
	}
	active, _ := store.ListActive(context.Background())
	if len(active) != 1 {
		t.Fatalf("active subscriptions after refresh = %d, want 1", len(active))
	}

	// A different caller gets a distinct subscription ID and cannot unsubscribe callerA's subscription.
	other, err := mgr.Subscribe(callerB, &SubscribeEventsParams{
		Name:      EventAlertStateChanged,
		Arguments: json.RawMessage(`{"state":"firing","severity":"critical"}`),
		Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if other.ID == first.ID {
		t.Fatalf("callerB got same subscription id %q as callerA", other.ID)
	}

	// Unsubscribe callerA by (name, arguments, delivery.url) with no id.
	if _, err := mgr.Unsubscribe(callerA, &UnsubscribeEventsParams{
		Name:      EventAlertStateChanged,
		Arguments: json.RawMessage(`{"state":"firing","severity":"critical"}`),
		Delivery:  &UnsubscribeDeliveryConfig{URL: hookURL},
	}); err != nil {
		t.Fatal(err)
	}
	// Second unsubscribe returns NotFound.
	_, err = mgr.Unsubscribe(callerA, &UnsubscribeEventsParams{
		Name:      EventAlertStateChanged,
		Arguments: json.RawMessage(`{"state":"firing","severity":"critical"}`),
		Delivery:  &UnsubscribeDeliveryConfig{URL: hookURL},
	})
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
		t.Fatalf("second unsubscribe err = %v, want CodeNotFound", err)
	}
	// callerB's subscription is still active.
	active, _ = store.ListActive(context.Background())
	if len(active) != 1 || active[0].ID != other.ID {
		t.Fatalf("remaining active subscriptions = %+v, want only %q", active, other.ID)
	}
}

func TestWebhookRefreshByKeyPreservesPendingEvents(t *testing.T) {
	const (
		secretInitial   = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		secretRefreshed = "whsec_ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	)
	var (
		mu             sync.Mutex
		ruleState      = "normal"
		rejectDelivery = true
		seenEvents     []string
		seenWebhookIDs []string
		seenSigs       []string
		seenTimestamps []string
		seenBodies     [][]byte
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		state := ruleState
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{
				{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
			},
		})
	}))
	t.Cleanup(upstream.Close)

	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg map[string]any
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("decode webhook body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg["type"] == "verification" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		mu.Lock()
		reject := rejectDelivery
		if !reject {
			eventID, _ := msg["eventId"].(string)
			seenEvents = append(seenEvents, eventID)
			seenWebhookIDs = append(seenWebhookIDs, r.Header.Get("webhook-id"))
			seenSigs = append(seenSigs, r.Header.Get("webhook-signature"))
			seenTimestamps = append(seenTimestamps, r.Header.Get("webhook-timestamp"))
			seenBodies = append(seenBodies, body)
		} else {
			seenWebhookIDs = append(seenWebhookIDs, r.Header.Get("webhook-id"))
		}
		mu.Unlock()
		if reject {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(receiver.Close)

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	store := NewMemorySubscriptionStore()
	store.SetHTTPClientForTests(receiver.Client())
	mgr.SetSubscriptionStoreForTests(store)

	caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	hookURL := receiver.URL + "/hook"

	// 1. Subscribe while one rule is normal.
	first, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secretInitial},
		TTLMs:    120000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Cursor == nil || *first.Cursor == "" {
		t.Fatal("initial subscribe returned empty cursor")
	}

	// 2. Flip rule to firing and return HTTP 503 on delivery.
	mu.Lock()
	ruleState = "firing"
	mu.Unlock()
	if err := mgr.DispatchWebhooksOnce(caller); err == nil {
		t.Fatal("first dispatch succeeded, want HTTP 503 error")
	}

	// 3. Refresh by key (omit id and cursor), rotating secret and TTL.
	refreshed, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secretRefreshed},
		TTLMs:    240000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.ID != first.ID {
		t.Fatalf("refreshed id = %q, want %q", refreshed.ID, first.ID)
	}
	if refreshed.Cursor == nil || *refreshed.Cursor != *first.Cursor {
		t.Fatalf("refreshed cursor = %v, want preserved %q", refreshed.Cursor, *first.Cursor)
	}
	if refreshed.DeliveryStatus == nil || !refreshed.DeliveryStatus.Active ||
		refreshed.DeliveryStatus.LastError == nil || *refreshed.DeliveryStatus.LastError != "http_5xx" ||
		refreshed.DeliveryStatus.FailedSince == "" {
		t.Fatalf("refreshed deliveryStatus = %+v, want active with preserved http_5xx failure state", refreshed.DeliveryStatus)
	}

	// 4. Allow deliveries and dispatch again: pending event must be retried with refreshed secret.
	mu.Lock()
	rejectDelivery = false
	mu.Unlock()
	if err := mgr.DispatchWebhooksOnce(caller); err != nil {
		t.Fatalf("recovery dispatch failed: %v", err)
	}
	if err := mgr.DispatchWebhooksOnce(caller); err != nil {
		t.Fatalf("follow-up dispatch failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenEvents) != 1 {
		t.Fatalf("accepted events = %d (%v), want 1 retried alert transition", len(seenEvents), seenEvents)
	}
	if len(seenWebhookIDs) != 2 || seenWebhookIDs[0] != seenWebhookIDs[1] {
		t.Fatalf("webhook-ids = %v, want initial 503 attempt and retry to share webhook-id", seenWebhookIDs)
	}
	wantSig, err := SignStandardWebhook(secretRefreshed, seenWebhookIDs[1], seenTimestamps[0], seenBodies[0])
	if err != nil {
		t.Fatal(err)
	}
	if seenSigs[0] != wantSig {
		t.Fatalf("signature = %q, want refreshed signature %q", seenSigs[0], wantSig)
	}
}

func TestWebhookOverlappingKeyedSubscribePreservesPendingEvents(t *testing.T) {
	const (
		secretA = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		secretB = "whsec_ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	)
	var (
		mu             sync.Mutex
		ruleState      = "normal"
		rejectDelivery = true
		verifyCount    int
		seenEvents     []string
		seenWebhookIDs []string
		seenSigs       []string
		seenTimestamps []string
		seenBodies     [][]byte
	)
	verifyStartedA := make(chan struct{})
	verifyStartedB := make(chan struct{})
	releaseVerifyA := make(chan struct{})
	releaseVerifyB := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		state := ruleState
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{
				{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
			},
		})
	}))
	t.Cleanup(upstream.Close)

	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg map[string]any
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("decode webhook body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg["type"] == "verification" {
			mu.Lock()
			verifyCount++
			call := verifyCount
			mu.Unlock()
			switch call {
			case 1:
				close(verifyStartedA)
				<-releaseVerifyA
			case 2:
				close(verifyStartedB)
				<-releaseVerifyB
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		mu.Lock()
		reject := rejectDelivery
		if !reject {
			eventID, _ := msg["eventId"].(string)
			seenEvents = append(seenEvents, eventID)
			seenWebhookIDs = append(seenWebhookIDs, r.Header.Get("webhook-id"))
			seenSigs = append(seenSigs, r.Header.Get("webhook-signature"))
			seenTimestamps = append(seenTimestamps, r.Header.Get("webhook-timestamp"))
			seenBodies = append(seenBodies, body)
		} else {
			seenWebhookIDs = append(seenWebhookIDs, r.Header.Get("webhook-id"))
		}
		mu.Unlock()
		if reject {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(receiver.Close)

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	store := NewMemorySubscriptionStore()
	store.SetHTTPClientForTests(receiver.Client())
	mgr.SetSubscriptionStoreForTests(store)

	caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	hookURL := receiver.URL + "/hook"

	type subResult struct {
		res *SubscribeEventsResult
		err error
	}
	doneA := make(chan subResult, 1)
	go func() {
		res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secretA},
			TTLMs:    120000,
		})
		doneA <- subResult{res: res, err: err}
	}()
	<-verifyStartedA

	mu.Lock()
	ruleState = "firing"
	mu.Unlock()

	doneB := make(chan subResult, 1)
	go func() {
		res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secretB},
			TTLMs:    240000,
		})
		doneB <- subResult{res: res, err: err}
	}()
	<-verifyStartedB

	close(releaseVerifyA)
	outA := <-doneA
	if outA.err != nil {
		t.Fatalf("subscribe A failed: %v", outA.err)
	}
	if outA.res.Cursor == nil || *outA.res.Cursor == "" {
		t.Fatal("subscribe A returned empty cursor")
	}

	if err := mgr.DispatchWebhooksOnce(caller); err == nil {
		t.Fatal("dispatch after A succeeded, want HTTP 503 error")
	}

	close(releaseVerifyB)
	outB := <-doneB
	if outB.err != nil {
		t.Fatalf("subscribe B failed: %v", outB.err)
	}
	if outB.res.ID != outA.res.ID {
		t.Fatalf("subscribe B id = %q, want %q", outB.res.ID, outA.res.ID)
	}
	if outB.res.Cursor == nil || *outB.res.Cursor != *outA.res.Cursor {
		t.Fatalf("subscribe B cursor = %v, want preserved %q", outB.res.Cursor, *outA.res.Cursor)
	}
	if outB.res.DeliveryStatus == nil || !outB.res.DeliveryStatus.Active ||
		outB.res.DeliveryStatus.LastError == nil || *outB.res.DeliveryStatus.LastError != "http_5xx" ||
		outB.res.DeliveryStatus.FailedSince == "" {
		t.Fatalf("subscribe B deliveryStatus = %+v, want active with preserved http_5xx failure state", outB.res.DeliveryStatus)
	}

	mu.Lock()
	rejectDelivery = false
	mu.Unlock()
	if err := mgr.DispatchWebhooksOnce(caller); err != nil {
		t.Fatalf("recovery dispatch failed: %v", err)
	}
	if err := mgr.DispatchWebhooksOnce(caller); err != nil {
		t.Fatalf("follow-up dispatch failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenEvents) != 1 {
		t.Fatalf("accepted events = %d (%v), want 1 retried alert transition", len(seenEvents), seenEvents)
	}
	if len(seenWebhookIDs) != 2 || seenWebhookIDs[0] != seenWebhookIDs[1] {
		t.Fatalf("webhook-ids = %v, want 503 attempt and retry to share webhook-id", seenWebhookIDs)
	}
	wantSig, err := SignStandardWebhook(secretB, seenWebhookIDs[1], seenTimestamps[0], seenBodies[0])
	if err != nil {
		t.Fatal(err)
	}
	if seenSigs[0] != wantSig {
		t.Fatalf("signature = %q, want secret B signature %q", seenSigs[0], wantSig)
	}
}

// A receiver stores each secret under the X-MCP-Subscription-Id it verified,
// so the store must commit a keyed subscribe under the ID it verified, even
// when an overlapping subscribe for the same key committed first.
func TestWebhookOverlappingKeyedSubscribesCommitVerifiedID(t *testing.T) {
	const (
		secret0 = "whsec_YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE="
		secretA = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
		secretB = "whsec_ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
	)
	cases := []struct {
		name    string
		edit    func(hookURL string) (name string, args json.RawMessage, url string)
		failA   bool
		sameIDs bool
	}{
		{name: "event edited", sameIDs: true, edit: func(hookURL string) (string, json.RawMessage, string) {
			return EventInvestigationCompleted, nil, hookURL
		}},
		{name: "url edited", sameIDs: true, edit: func(hookURL string) (string, json.RawMessage, string) {
			return EventAlertStateChanged, nil, hookURL + "/moved"
		}},
		{name: "arguments edited", sameIDs: true, edit: func(hookURL string) (string, json.RawMessage, string) {
			return EventAlertStateChanged, json.RawMessage(`{"rule_name":"other"}`), hookURL
		}},
		{name: "first verification fails", failA: true, edit: func(hookURL string) (string, json.RawMessage, string) {
			return EventInvestigationCompleted, nil, hookURL
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu          sync.Mutex
				ruleState   = "normal"
				secretByID  = map[string]string{}
				hold        = map[string]chan struct{}{}
				started     = map[string]chan struct{}{}
				delivered   = map[string]int{}
				badDelivery []string
			)
			for _, s := range []string{secretA, secretB} {
				hold[s] = make(chan struct{})
				started[s] = make(chan struct{})
			}
			startedA, startedB := started[secretA], started[secretB]
			releaseA, releaseB := hold[secretA], hold[secretB]

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				state := ruleState
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"timestamp": 1765965600,
					"window":    900,
					"alert_rules": []map[string]any{
						{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
					},
				})
			}))
			t.Cleanup(upstream.Close)

			signedBy := func(r *http.Request, body []byte, secret string) bool {
				want, err := SignStandardWebhook(secret, r.Header.Get("webhook-id"), r.Header.Get("webhook-timestamp"), body)
				return err == nil && want == r.Header.Get("webhook-signature")
			}
			receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var msg map[string]any
				if err := json.Unmarshal(body, &msg); err != nil {
					t.Errorf("decode webhook body: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				subID := r.Header.Get("X-MCP-Subscription-Id")
				if msg["type"] == "verification" {
					var secret string
					for _, s := range []string{secret0, secretA, secretB} {
						if signedBy(r, body, s) {
							secret = s
						}
					}
					mu.Lock()
					release, held := hold[secret]
					delete(hold, secret)
					mu.Unlock()
					if held {
						close(started[secret])
						<-release
					}
					challenge := msg["challenge"].(string)
					if tc.failA && secret == secretA {
						challenge = "wrong"
					} else {
						mu.Lock()
						secretByID[subID] = secret
						mu.Unlock()
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]string{"challenge": challenge})
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if !signedBy(r, body, secretByID[subID]) {
					badDelivery = append(badDelivery, subID)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				delivered[subID]++
				w.WriteHeader(http.StatusAccepted)
			}))
			t.Cleanup(receiver.Close)

			mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
			store := NewMemorySubscriptionStore()
			store.SetHTTPClientForTests(receiver.Client())
			mgr.SetSubscriptionStoreForTests(store)
			caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
			hookURL := receiver.URL + "/hook"

			// Occupy the key's derived ID with a subscription edited to another key,
			// so new subscribes for the original key get suffixed IDs.
			original, err := mgr.Subscribe(caller, &SubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret0},
			})
			if err != nil {
				t.Fatal(err)
			}
			editName, editArgs, editURL := tc.edit(hookURL)
			if _, err := mgr.Subscribe(caller, &SubscribeEventsParams{
				ID:        original.ID,
				Name:      editName,
				Arguments: editArgs,
				Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: editURL, Secret: secret0},
			}); err != nil {
				t.Fatal(err)
			}

			type subResult struct {
				res *SubscribeEventsResult
				err error
			}
			subscribe := func(secret string, done chan<- subResult) {
				res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
					Name:     EventAlertStateChanged,
					Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
				})
				done <- subResult{res: res, err: err}
			}
			doneA, doneB := make(chan subResult, 1), make(chan subResult, 1)
			go subscribe(secretA, doneA)
			<-startedA
			go subscribe(secretB, doneB)
			<-startedB

			close(releaseA)
			outA := <-doneA
			if tc.failA != (outA.err != nil) {
				t.Fatalf("subscribe A err = %v, want failure %v", outA.err, tc.failA)
			}
			close(releaseB)
			outB := <-doneB
			if outB.err != nil {
				t.Fatalf("subscribe B failed: %v", outB.err)
			}
			if tc.sameIDs && outB.res.ID != outA.res.ID {
				t.Fatalf("subscribe B id = %q, want A's %q for the same key", outB.res.ID, outA.res.ID)
			}

			mu.Lock()
			ruleState = "firing"
			mu.Unlock()
			if err := mgr.DispatchWebhooksOnce(caller); err != nil {
				t.Fatalf("dispatch failed: %v", err)
			}
			testRes, err := mgr.TestSubscription(caller, &TestEventParams{ID: outB.res.ID})
			if err != nil {
				t.Fatal(err)
			}
			if !testRes.Delivered {
				t.Errorf("events/test to %q not delivered: %s", outB.res.ID, testRes.Error)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(badDelivery) > 0 {
				t.Fatalf("deliveries signed with a secret the receiver never verified for their ID: %v", badDelivery)
			}
			if delivered[outB.res.ID] < 2 {
				t.Fatalf("deliveries to %q = %d, want the alert event and the test event", outB.res.ID, delivered[outB.res.ID])
			}
		})
	}
}

func TestWebhookRefreshExplicitCursorAndSinceOverrides(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

	t.Run("explicit cursor override", func(t *testing.T) {
		var (
			mu             sync.Mutex
			ruleState      = "normal"
			rejectDelivery = true
			delivered      []string
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			state := ruleState
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600,
				"window":    900,
				"alert_rules": []map[string]any{
					{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
				},
			})
		}))
		t.Cleanup(upstream.Close)
		mgr, _, receiver := newWebhookTestManager(t, verificationEchoHandler(t, func(_ *http.Request, msg map[string]any, w http.ResponseWriter) {
			mu.Lock()
			reject := rejectDelivery
			if !reject {
				eventID, _ := msg["eventId"].(string)
				delivered = append(delivered, eventID)
			}
			mu.Unlock()
			if reject {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		mgr.httpClient = upstream.Client()
		mgr.cfg = testConfig(upstream.URL)
		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		hookURL := receiver.URL + "/hook"

		initial, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		ruleState = "firing"
		mu.Unlock()
		if err := mgr.DispatchWebhooksOnce(caller); err == nil {
			t.Fatal("dispatch succeeded, want HTTP 503 error")
		}

		polled, err := mgr.Poll(caller, &PollEventsParams{Name: EventAlertStateChanged})
		if err != nil || polled.Cursor == nil {
			t.Fatalf("Poll = %+v, %v", polled, err)
		}
		firingCursor := *polled.Cursor
		wantCursor, err := mgr.durableCursor(firingCursor, EventAlertStateChanged)
		if err != nil {
			t.Fatal(err)
		}
		refreshed, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
			Cursor:   &firingCursor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if refreshed.Cursor == nil || *refreshed.Cursor != wantCursor || *refreshed.Cursor == *initial.Cursor {
			t.Fatalf("refreshed cursor = %v, want explicit %q (distinct from %q)", refreshed.Cursor, wantCursor, *initial.Cursor)
		}

		mu.Lock()
		rejectDelivery = false
		mu.Unlock()
		if err := mgr.DispatchWebhooksOnce(caller); err != nil {
			t.Fatalf("dispatch after cursor override failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(delivered) != 0 {
			t.Fatalf("delivered = %v, want 0 after explicit firing watermark override", delivered)
		}
	})

	t.Run("explicit since override", func(t *testing.T) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		var (
			mu        sync.Mutex
			delivered []string
		)
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": now.Unix(),
				"window":    900,
				"alert_rules": []map[string]any{
					{
						"rule_id":       "rule-a",
						"rule_name":     "rule-a",
						"state":         "firing",
						"last_fired_at": now.Add(-1 * time.Minute).Unix(),
						"alerts":        []any{},
					},
				},
			})
		}))
		t.Cleanup(upstream.Close)
		receiver := httptest.NewTLSServer(verificationEchoHandler(t, func(_ *http.Request, msg map[string]any, w http.ResponseWriter) {
			mu.Lock()
			eventID, _ := msg["eventId"].(string)
			delivered = append(delivered, eventID)
			mu.Unlock()
			w.WriteHeader(http.StatusAccepted)
		}))
		t.Cleanup(receiver.Close)

		mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
		mgr.now = func() time.Time { return now }
		store := NewMemorySubscriptionStore()
		store.now = func() time.Time { return now }
		store.SetHTTPClientForTests(receiver.Client())
		mgr.SetSubscriptionStoreForTests(store)

		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		hookURL := receiver.URL + "/hook"

		initial, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.DispatchWebhooksOnce(caller); err != nil {
			t.Fatalf("initial dispatch failed: %v", err)
		}
		mu.Lock()
		initialCount := len(delivered)
		mu.Unlock()
		if initialCount != 0 {
			t.Fatalf("initial delivered = %d, want 0 when created without since", initialCount)
		}

		refreshed, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
			Since:    now.Add(-5 * time.Minute).Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		if refreshed.Cursor == nil || *refreshed.Cursor == *initial.Cursor {
			t.Fatalf("refreshed cursor = %v, want new since cursor distinct from %q", refreshed.Cursor, *initial.Cursor)
		}
		if err := mgr.DispatchWebhooksOnce(caller); err != nil {
			t.Fatalf("dispatch after since override failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(delivered) != 1 {
			t.Fatalf("delivered = %v, want 1 alert after explicit since override", delivered)
		}
	})

	t.Run("overlapping explicit cursor override", func(t *testing.T) {
		var (
			mu             sync.Mutex
			ruleState      = "normal"
			rejectDelivery = true
			verifyCount    int
			delivered      []string
		)
		verifyStartedA := make(chan struct{})
		verifyStartedB := make(chan struct{})
		releaseVerifyA := make(chan struct{})
		releaseVerifyB := make(chan struct{})

		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			state := ruleState
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600,
				"window":    900,
				"alert_rules": []map[string]any{
					{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
				},
			})
		}))
		t.Cleanup(upstream.Close)

		receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			var msg map[string]any
			if err := json.Unmarshal(body, &msg); err != nil {
				t.Errorf("decode webhook body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if msg["type"] == "verification" {
				mu.Lock()
				verifyCount++
				call := verifyCount
				mu.Unlock()
				switch call {
				case 1:
					close(verifyStartedA)
					<-releaseVerifyA
				case 2:
					close(verifyStartedB)
					<-releaseVerifyB
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
				return
			}
			mu.Lock()
			reject := rejectDelivery
			if !reject {
				eventID, _ := msg["eventId"].(string)
				delivered = append(delivered, eventID)
			}
			mu.Unlock()
			if reject {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		t.Cleanup(receiver.Close)

		mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
		store := NewMemorySubscriptionStore()
		store.SetHTTPClientForTests(receiver.Client())
		mgr.SetSubscriptionStoreForTests(store)

		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		hookURL := receiver.URL + "/hook"

		type subResult struct {
			res *SubscribeEventsResult
			err error
		}
		doneA := make(chan subResult, 1)
		go func() {
			res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
			})
			doneA <- subResult{res: res, err: err}
		}()
		<-verifyStartedA

		mu.Lock()
		ruleState = "firing"
		mu.Unlock()
		polled, err := mgr.Poll(caller, &PollEventsParams{Name: EventAlertStateChanged})
		if err != nil || polled.Cursor == nil {
			t.Fatalf("Poll = %+v, %v", polled, err)
		}
		firingCursor := *polled.Cursor

		doneB := make(chan subResult, 1)
		go func() {
			res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
				Cursor:   &firingCursor,
			})
			doneB <- subResult{res: res, err: err}
		}()
		<-verifyStartedB

		close(releaseVerifyA)
		outA := <-doneA
		if outA.err != nil {
			t.Fatalf("subscribe A failed: %v", outA.err)
		}
		if err := mgr.DispatchWebhooksOnce(caller); err == nil {
			t.Fatal("dispatch after A succeeded, want HTTP 503 error")
		}

		wantCursor, err := mgr.durableCursor(firingCursor, EventAlertStateChanged)
		if err != nil {
			t.Fatal(err)
		}
		close(releaseVerifyB)
		outB := <-doneB
		if outB.err != nil {
			t.Fatalf("subscribe B failed: %v", outB.err)
		}
		if outB.res.Cursor == nil || *outB.res.Cursor != wantCursor || *outB.res.Cursor == *outA.res.Cursor {
			t.Fatalf("subscribe B cursor = %v, want explicit %q (distinct from %q)", outB.res.Cursor, wantCursor, *outA.res.Cursor)
		}

		mu.Lock()
		rejectDelivery = false
		mu.Unlock()
		if err := mgr.DispatchWebhooksOnce(caller); err != nil {
			t.Fatalf("dispatch after overlapping cursor override failed: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(delivered) != 0 {
			t.Fatalf("delivered = %v, want 0 after overlapping explicit cursor override", delivered)
		}
	})
}

func TestWebhookRefreshEventChangeRebuildsCursorAndDelivers(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var (
		mu        sync.Mutex
		ruleState = "normal"
		delivered []string
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		state := ruleState
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{
				{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
			},
		})
	}))
	t.Cleanup(upstream.Close)

	mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, func(_ *http.Request, msg map[string]any, w http.ResponseWriter) {
		mu.Lock()
		eventName, _ := msg["name"].(string)
		delivered = append(delivered, eventName)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	mgr.httpClient = upstream.Client()
	mgr.cfg = testConfig(upstream.URL)
	caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	hookURL := receiver.URL + "/hook"

	initial, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventInvestigationCompleted,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if initial.Cursor == nil || *initial.Cursor == "" {
		t.Fatal("initial investigation subscription returned empty cursor")
	}

	refreshed, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		ID:       initial.ID,
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.Cursor == nil || *refreshed.Cursor == *initial.Cursor {
		t.Fatalf("refreshed cursor = %v, want new cursor for %s (distinct from %q)", refreshed.Cursor, EventAlertStateChanged, *initial.Cursor)
	}

	mu.Lock()
	ruleState = "firing"
	mu.Unlock()
	if err := mgr.DispatchWebhooksOnce(caller); err != nil {
		t.Fatalf("DispatchWebhooksOnce after event change failed: %v", err)
	}
	mu.Lock()
	gotDelivered := append([]string(nil), delivered...)
	mu.Unlock()
	if len(gotDelivered) != 1 || gotDelivered[0] != EventAlertStateChanged {
		t.Fatalf("delivered = %v, want [%s]", gotDelivered, EventAlertStateChanged)
	}

	store.mu.Lock()
	store.messageIDs[initial.ID] = map[string]string{"old-event": "msg_old"}
	store.mu.Unlock()
	updated, err := store.CreateOrRefresh(caller, SubscriptionRecord{
		ID:             initial.ID,
		EventName:      EventInvestigationCompleted,
		CallbackURL:    hookURL,
		Secret:         secret,
		Cursor:         *initial.Cursor,
		preserveCursor: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Cursor != *initial.Cursor {
		t.Fatalf("CreateOrRefresh cursor = %q, want new event cursor %q", updated.Cursor, *initial.Cursor)
	}
	store.mu.Lock()
	_, keptPending := store.messageIDs[initial.ID]
	store.mu.Unlock()
	if keptPending {
		t.Fatal("messageIDs not cleared when CreateOrRefresh changed EventName")
	}
}

func TestWebhookKeyLookupStaysSyncedAfterIDEdits(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

	t.Run("event_edit", func(t *testing.T) {
		mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, nil))
		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		hookURL := receiver.URL + "/hook"

		first, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventInvestigationCompleted,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		edited, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			ID:       first.ID,
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if edited.ID != first.ID {
			t.Fatalf("edited ID = %q, want %q", edited.ID, first.ID)
		}
		second, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventInvestigationCompleted,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if second.ID == edited.ID {
			t.Fatalf("new investigation subscription reused edited alert ID %q", edited.ID)
		}

		active, err := store.ListActive(caller)
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 2 {
			t.Fatalf("active count = %d, want 2", len(active))
		}
		byID := map[string]SubscriptionRecord{}
		for _, rec := range active {
			byID[rec.ID] = rec
		}
		if byID[edited.ID].EventName != EventAlertStateChanged {
			t.Fatalf("edited sub event = %q, want %s", byID[edited.ID].EventName, EventAlertStateChanged)
		}
		if byID[second.ID].EventName != EventInvestigationCompleted {
			t.Fatalf("second sub event = %q, want %s", byID[second.ID].EventName, EventInvestigationCompleted)
		}

		refreshedAlert, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if refreshedAlert.ID != edited.ID {
			t.Fatalf("keyed refresh of edited alert ID = %q, want %q", refreshedAlert.ID, edited.ID)
		}
		if _, err := mgr.Unsubscribe(caller, &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: hookURL},
		}); err != nil {
			t.Fatal(err)
		}
		active, err = store.ListActive(caller)
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 1 || active[0].ID != second.ID {
			t.Fatalf("remaining after key unsubscribe = %+v, want only %q", active, second.ID)
		}
	})

	t.Run("url_edit", func(t *testing.T) {
		mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, nil))
		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		urlA := receiver.URL + "/hook-a"
		urlB := receiver.URL + "/hook-b"

		first, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: urlA, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			ID:       first.ID,
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: urlB, Secret: secret},
		}); err != nil {
			t.Fatal(err)
		}
		second, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: urlA, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if second.ID == first.ID {
			t.Fatalf("new urlA subscription reused edited urlB ID %q", first.ID)
		}
		refreshedB, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: urlB, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if refreshedB.ID != first.ID {
			t.Fatalf("keyed refresh of urlB = %q, want %q", refreshedB.ID, first.ID)
		}
		if _, err := mgr.Unsubscribe(caller, &UnsubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: &UnsubscribeDeliveryConfig{URL: urlB},
		}); err != nil {
			t.Fatal(err)
		}
		active, err := store.ListActive(caller)
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 1 || active[0].ID != second.ID || active[0].CallbackURL != urlA {
			t.Fatalf("remaining after urlB unsubscribe = %+v, want %q (%s)", active, second.ID, urlA)
		}
	})

	t.Run("arguments_edit", func(t *testing.T) {
		mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, nil))
		caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
		hookURL := receiver.URL + "/hook"
		editedArgs := json.RawMessage(`{"severity":"critical"}`)

		first, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			ID:        first.ID,
			Name:      EventAlertStateChanged,
			Arguments: editedArgs,
			Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		}); err != nil {
			t.Fatal(err)
		}
		second, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:     EventAlertStateChanged,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if second.ID == first.ID {
			t.Fatalf("new empty-args subscription reused edited-args ID %q", first.ID)
		}
		refreshedEdited, err := mgr.Subscribe(caller, &SubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: editedArgs,
			Delivery:  DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
		})
		if err != nil {
			t.Fatal(err)
		}
		if refreshedEdited.ID != first.ID {
			t.Fatalf("keyed refresh of edited args = %q, want %q", refreshedEdited.ID, first.ID)
		}
		if _, err := mgr.Unsubscribe(caller, &UnsubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: editedArgs,
			Delivery:  &UnsubscribeDeliveryConfig{URL: hookURL},
		}); err != nil {
			t.Fatal(err)
		}
		active, err := store.ListActive(caller)
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 1 || active[0].ID != second.ID {
			t.Fatalf("remaining after edited-args unsubscribe = %+v, want %q", active, second.ID)
		}
	})
}

func TestWebhookVerificationSendsSubscriptionIDHeader(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var (
		mu              sync.Mutex
		challengeSubIDs []string
	)
	mgr, _, receiver := newWebhookTestManager(t, nil)
	receiver.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var msg map[string]any
		if err := json.Unmarshal(body, &msg); err != nil {
			t.Errorf("decode webhook body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg["type"] == "verification" {
			mu.Lock()
			challengeSubIDs = append(challengeSubIDs, r.Header.Get("X-MCP-Subscription-Id"))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})

	caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	hookURL := receiver.URL + "/hook"

	created, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventInvestigationCompleted,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	keyedRefresh, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventInvestigationCompleted,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	edited, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		ID:       created.ID,
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	collisionCreated, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventInvestigationCompleted,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if collisionCreated.ID == "" || collisionCreated.ID == created.ID {
		t.Fatalf("collisionCreated ID = %q, want distinct non-empty ID from %q", collisionCreated.ID, created.ID)
	}

	mu.Lock()
	gotIDs := append([]string(nil), challengeSubIDs...)
	mu.Unlock()
	wantIDs := []string{created.ID, keyedRefresh.ID, edited.ID, collisionCreated.ID}
	for i, want := range wantIDs {
		if i >= len(gotIDs) || gotIDs[i] == "" || gotIDs[i] != want {
			t.Fatalf("challenge[%d] X-MCP-Subscription-Id = %v, want %q (all=%v)", i, gotIDs, want, gotIDs)
		}
	}
}

func TestAPISubscriptionRefreshByKeyPreservesCursor(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	const hookURL = "https://receiver.example/hook"
	var (
		mu             sync.Mutex
		pollCalls      int
		postedBody     map[string]any
		sealed         string
		existingCursor string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp_event_subscriptions":
			if r.Method == http.MethodGet {
				mu.Lock()
				cur := existingCursor
				ctxToken := sealed
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{
					"subscriptions": []map[string]any{{
						"id":                    "sub-existing",
						"event_name":            EventAlertStateChanged,
						"arguments":             map[string]any{},
						"callback_url":          hookURL,
						"cursor":                cur,
						"status":                "active",
						"delivery_status":       "failing",
						"last_error":            "http_5xx",
						"failure_count":         1,
						"authorization_context": ctxToken,
					}},
				})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			postedBody = body
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":              "sub-existing",
				"event_name":      EventAlertStateChanged,
				"callback_url":    hookURL,
				"cursor":          body["cursor"],
				"status":          "active",
				"delivery_status": "failing",
				"last_error":      "http_5xx",
				"failure_count":   1,
			})
		default:
			mu.Lock()
			pollCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []any{}})
		}
	}))
	defer server.Close()

	mgr := NewManager(server.Client(), testConfig(server.URL), nil)
	mgr.SetSubscriptionStoreForTests(NewAPISubscriptionStore(server.Client(), testConfig(server.URL)))
	caller := verifiedCaller(t, callerClaims(map[string]any{"email": "a@example.test"}))
	sealedVal, err := mgr.authorizationContext(caller, hookURL)
	if err != nil {
		t.Fatal(err)
	}
	callerOwner, err := mgr.cursorOwner(caller)
	if err != nil {
		t.Fatal(err)
	}
	curVal, err := encodeCursor(cursorState{
		Version: cursorVersion,
		Event:   EventAlertStateChanged,
		Owner:   callerOwner,
		SinceMs: mgr.now().UTC().UnixMilli(),
		State:   map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	sealed = sealedVal
	existingCursor = curVal
	mu.Unlock()

	res, err := mgr.Subscribe(caller, &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: hookURL, Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if pollCalls != 0 {
		t.Fatalf("refresh polled upstream %d times, want 0", pollCalls)
	}
	if postedBody["id"] != "sub-existing" || postedBody["cursor"] != existingCursor {
		t.Fatalf("POST body = %+v, want id=sub-existing and cursor=%q", postedBody, existingCursor)
	}
	if res.Cursor == nil || *res.Cursor != existingCursor {
		t.Fatalf("returned cursor = %v, want %q", res.Cursor, existingCursor)
	}
}

func TestWebhookSubscribeRejectsInvalidSecrets(t *testing.T) {
	mgr, _, receiver := newWebhookTestManager(t, verificationEchoHandler(t, nil))
	cases := []struct {
		name   string
		secret string
	}{
		{"empty", ""},
		{"raw non-whsec", "plain-secret-0123456789abcdef0123456789"},
		{"invalid base64", "whsec_!!!not-base64!!!"},
		{"too short", "whsec_" + base64.StdEncoding.EncodeToString([]byte("short-key"))},
		{"too long", "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 65))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: receiver.URL + "/hook", Secret: tc.secret},
			})
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
				t.Fatalf("%s: got err %v, want CodeInvalidParams", tc.name, err)
			}
		})
	}
	if _, err := SignStandardWebhook("not-whsec", "msg_1", "1700000000", []byte("{}")); err == nil {
		t.Fatal("SignStandardWebhook accepted non-whsec_ secret")
	}
}

func TestWebhookDeliverRandomMessageIDAndDeliveryStatusObject(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var (
		mu         sync.Mutex
		webhookIDs []string
		failNext   atomic.Bool
	)
	mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, func(r *http.Request, _ map[string]any, w http.ResponseWriter) {
		mu.Lock()
		webhookIDs = append(webhookIDs, r.Header.Get("webhook-id"))
		mu.Unlock()
		if failNext.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))

	sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: receiver.URL + "/hook", Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawJSON, err := json.Marshal(sub.DeliveryStatus)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJSON), `"active":true`) || !strings.Contains(string(rawJSON), `"lastError":null`) {
		t.Fatalf("healthy deliveryStatus JSON = %s", rawJSON)
	}

	active, _ := store.ListActive(context.Background())
	if len(active) != 1 {
		t.Fatalf("active = %d, want 1", len(active))
	}
	occ := EventOccurrence{EventID: "evt-fixed-1", Name: EventAlertStateChanged, Timestamp: "2026-01-01T00:00:00Z", Data: map[string]any{}}
	if err := store.Deliver(context.Background(), active[0], occ, "cur-1"); err != nil {
		t.Fatal(err)
	}
	// Advancing the cursor ends the retry window, so a later send is a new message.
	if err := store.CommitCursor(context.Background(), active[0], "cur-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Deliver(context.Background(), active[0], occ, "cur-2"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	ids := append([]string(nil), webhookIDs...)
	mu.Unlock()
	if len(ids) != 2 {
		t.Fatalf("delivered webhook-ids = %v, want 2", ids)
	}
	if !strings.HasPrefix(ids[0], "msg_") || !strings.HasPrefix(ids[1], "msg_") {
		t.Fatalf("webhook-ids = %v, want msg_ prefix", ids)
	}
	if ids[0] == occ.EventID || ids[1] == occ.EventID || ids[0] == ids[1] {
		t.Fatalf("webhook-ids = %v, want distinct random IDs separate from %q", ids, occ.EventID)
	}

	failNext.Store(true)
	if err := store.Deliver(context.Background(), active[0], occ, "cur-3"); err == nil {
		t.Fatal("expected delivery error on 502")
	}
	refreshed, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: receiver.URL + "/hook", Secret: secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshed.DeliveryStatus == nil || !refreshed.DeliveryStatus.Active {
		t.Fatalf("deliveryStatus = %+v, want active", refreshed.DeliveryStatus)
	}
	if refreshed.DeliveryStatus.LastError == nil || *refreshed.DeliveryStatus.LastError != "http_5xx" {
		t.Fatalf("deliveryStatus.LastError = %v, want http_5xx", refreshed.DeliveryStatus.LastError)
	}
	if refreshed.DeliveryStatus.FailedSince == "" {
		t.Fatalf("deliveryStatus.FailedSince is empty, want timestamp")
	}
}

func TestWebhookSubscribeReportsAPIDeliveryHistory(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	const lastDeliveredAt = "2026-12-28T10:30:00Z"
	for _, tc := range []struct {
		apiLastError string
		want         string
	}{
		{"request timeout", "timeout"},
		{"dial tcp 10.0.0.1:443: connect: connection refused", "connection_refused"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/mcp_event_subscriptions") && r.Method == http.MethodPost {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "existing-subscription", "event_name": EventAlertStateChanged,
						"delivery_status": "failing", "last_error": tc.apiLastError,
						"last_delivered_at": lastDeliveredAt,
					})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []any{}})
			}))
			defer server.Close()
			mgr := NewManager(server.Client(), testConfig(server.URL), nil)
			mgr.SetSubscriptionStoreForTests(NewAPISubscriptionStore(server.Client(), testConfig(server.URL)))

			sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
				ID:       "existing-subscription",
				Name:     EventAlertStateChanged,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://subscriber.example/hook", Secret: secret},
			})
			if err != nil {
				t.Fatal(err)
			}
			status := sub.DeliveryStatus
			if status == nil || status.LastError == nil || *status.LastError != tc.want {
				t.Fatalf("deliveryStatus = %+v, want lastError %q", status, tc.want)
			}
			if status.LastDeliveryAt == nil || *status.LastDeliveryAt != lastDeliveredAt {
				t.Fatalf("deliveryStatus.LastDeliveryAt = %v, want %q", status.LastDeliveryAt, lastDeliveredAt)
			}
		})
	}
}

func TestCanonicalizeArgumentsKeepsLargeIntegersDistinct(t *testing.T) {
	a, err := canonicalizeArguments(json.RawMessage(`{"limit":9007199254740993,"state":"firing"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := canonicalizeArguments(json.RawMessage(`{"limit":9007199254740992,"state":"firing"}`))
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatalf("arguments differing beyond 2^53 canonicalized to the same key %s", a)
	}
	reordered, err := canonicalizeArguments(json.RawMessage(`{"state":"firing","limit":9007199254740993}`))
	if err != nil {
		t.Fatal(err)
	}
	if reordered != a {
		t.Fatalf("reordered keys = %s, want %s", reordered, a)
	}
	for _, trailing := range []string{`{} {}`, `{} }`, `{"a":1} x`} {
		if _, err := canonicalizeArguments(json.RawMessage(trailing)); err == nil {
			t.Fatalf("canonicalizeArguments(%s) accepted trailing data", trailing)
		}
	}
}

func TestWebhookRetryReusesMessageID(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var (
		mu         sync.Mutex
		webhookIDs []string
		fail       atomic.Bool
	)
	mgr, store, receiver := newWebhookTestManager(t, verificationEchoHandler(t, func(r *http.Request, _ map[string]any, w http.ResponseWriter) {
		mu.Lock()
		webhookIDs = append(webhookIDs, r.Header.Get("webhook-id"))
		mu.Unlock()
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	if _, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: receiver.URL + "/hook", Secret: secret},
	}); err != nil {
		t.Fatal(err)
	}
	active, _ := store.ListActive(context.Background())
	if len(active) != 1 {
		t.Fatalf("active = %d, want 1", len(active))
	}
	first := EventOccurrence{EventID: "evt-1", Name: EventAlertStateChanged, Timestamp: "2026-01-01T00:00:00Z", Data: map[string]any{}}
	second := EventOccurrence{EventID: "evt-2", Name: EventAlertStateChanged, Timestamp: "2026-01-01T00:00:01Z", Data: map[string]any{}}

	fail.Store(true)
	if err := store.Deliver(context.Background(), active[0], first, "cur-1"); err == nil {
		t.Fatal("expected delivery error on 503")
	}
	fail.Store(false)
	if err := store.Deliver(context.Background(), active[0], first, "cur-1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Deliver(context.Background(), active[0], second, "cur-2"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	ids := append([]string(nil), webhookIDs...)
	mu.Unlock()
	if len(ids) != 3 {
		t.Fatalf("webhook-ids = %v, want 3 deliveries", ids)
	}
	if ids[0] != ids[1] {
		t.Fatalf("retry webhook-id = %q, want the failed attempt's %q", ids[1], ids[0])
	}
	if ids[2] == ids[1] {
		t.Fatalf("next event reused webhook-id %q", ids[2])
	}
}

// A failure mid-batch leaves the cursor where it was, so the next pass resends
// the events that were delivered before it too; all of them must keep their IDs.
func TestWebhookDispatcherPartialBatchRetryReusesMessageIDs(t *testing.T) {
	const secret = "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	var (
		mu           sync.Mutex
		ruleState    = "normal"
		idsByEvent   = map[string][]string{}
		deliveries   int
		failDelivery = 2
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		state := ruleState
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
			{"rule_id": "rule-a", "rule_name": "rule-a", "state": state, "alerts": []any{}},
			{"rule_id": "rule-b", "rule_name": "rule-b", "state": state, "alerts": []any{}},
		}})
	}))
	t.Cleanup(upstream.Close)
	receiver := httptest.NewTLSServer(verificationEchoHandler(t, func(r *http.Request, msg map[string]any, w http.ResponseWriter) {
		mu.Lock()
		defer mu.Unlock()
		deliveries++
		eventID, _ := msg["eventId"].(string)
		idsByEvent[eventID] = append(idsByEvent[eventID], r.Header.Get("webhook-id"))
		if deliveries == failDelivery {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(receiver.Close)
	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	store := NewMemorySubscriptionStore()
	store.SetHTTPClientForTests(receiver.Client())
	mgr.SetSubscriptionStoreForTests(store)

	if _, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: receiver.URL + "/hook", Secret: secret},
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	ruleState = "firing"
	mu.Unlock()

	if _, err := mgr.dispatchWebhooksPass(context.Background()); err == nil {
		t.Fatal("first pass: want the second delivery's 503")
	}
	if _, err := mgr.dispatchWebhooksPass(context.Background()); err != nil {
		t.Fatalf("second pass: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(idsByEvent) != 2 {
		t.Fatalf("webhook-ids by eventId = %v, want two events", idsByEvent)
	}
	for eventID, ids := range idsByEvent {
		if len(ids) != 2 || ids[0] != ids[1] {
			t.Fatalf("event %s webhook-ids = %v, want one ID sent twice", eventID, ids)
		}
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
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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

func TestAPISubscriptionStoreTestHandlesAPI502DeliveryFailure(t *testing.T) {
	t.Run("structured delivery failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"status":502,"error":"webhook test delivery failed: callback https://client.example/hook?token=abc returned 503"}`))
		}))
		defer server.Close()

		store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
		res, err := store.Test(context.Background(), "sub-1")
		if err != nil {
			t.Fatalf("Test err = %v, want structured failing result", err)
		}
		if res.ResultType != "complete" || res.Delivered || res.SubscriptionID != "sub-1" || res.DeliveryStatus != "failing" {
			t.Fatalf("result = %+v, want failing TestEventResult", res)
		}
		want := "webhook test delivery failed: callback [redacted-url] returned 503"
		if res.Error != want {
			t.Fatalf("Error = %q, want %q", res.Error, want)
		}
	})

	t.Run("gateway html 502 remains uncertain outcome", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("<html>502 Bad Gateway</html>"))
		}))
		defer server.Close()

		store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))
		_, err := store.Test(context.Background(), "sub-1")
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) {
			t.Fatalf("err = %v, want JSON-RPC uncertain write error", err)
		}
		if !strings.Contains(rpcErr.Message, "events/test may or may not have been applied") || !strings.Contains(rpcErr.Message, "HTTP 502") {
			t.Fatalf("message = %q, want uncertain write 502 guidance", rpcErr.Message)
		}
	})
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
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
					Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
			Secret: "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
			Secret: "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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
			Secret: "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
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

	t.Run("large_integer_arguments_stay_distinct", func(t *testing.T) {
		store, mgr := newStore()
		// 2^53 and 2^53+1 are equal as float64, so only an exact comparison keeps them apart.
		store.items["sub-2p53"] = SubscriptionRecord{
			ID: "sub-2p53", EventName: EventAlertStateChanged,
			Arguments:   json.RawMessage(`{"service_name":"checkout","change_factor":9007199254740992}`),
			CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}
		store.items["sub-2p53-plus-1"] = SubscriptionRecord{
			ID: "sub-2p53-plus-1", EventName: EventAlertStateChanged,
			Arguments:   json.RawMessage(`{"service_name":"checkout","change_factor":9007199254740993}`),
			CallbackURL: "https://client.example.com/hook", ExpiresAt: now.Add(time.Hour),
		}

		if _, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
			Name:      EventAlertStateChanged,
			Arguments: json.RawMessage(`{"change_factor":9007199254740993,"service_name":"checkout"}`),
			Delivery:  &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
		}); err != nil {
			t.Fatalf("Unsubscribe failed: %v", err)
		}
		if _, ok := store.items["sub-2p53-plus-1"]; ok {
			t.Fatal("matched subscription still present after unsubscribe")
		}
		if _, ok := store.items["sub-2p53"]; !ok {
			t.Fatal("subscription with a different large integer argument was removed")
		}
	})

	t.Run("non_object_arguments_rejected", func(t *testing.T) {
		for _, raw := range []string{`"checkout"`, `[]`, `42`, `{"a":1} {}`, `{"a":`} {
			_, mgr := newStore()
			_, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{
				Name:      EventAlertStateChanged,
				Arguments: json.RawMessage(raw),
				Delivery:  &UnsubscribeDeliveryConfig{URL: "https://client.example.com/hook"},
			})
			var rpcErr *jsonrpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeInvalidParams || rpcErr.Message != "arguments must be a JSON object" {
				t.Fatalf("arguments %s: err = %v, want -32602 arguments must be a JSON object", raw, err)
			}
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
