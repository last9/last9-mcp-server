package events

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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
			server := httptest.NewServer(fault)
			defer server.Close()
			store := NewAPISubscriptionStore(server.Client(), testConfig(server.URL))

			_, createWithID := store.CreateOrRefresh(context.Background(), SubscriptionRecord{ID: "sub-1", EventName: EventChangeEventRecorded})
			_, createWithoutID := store.CreateOrRefresh(context.Background(), SubscriptionRecord{EventName: EventChangeEventRecorded})
			deleteErr := store.Delete(context.Background(), "sub-1")
			cases := []struct {
				name string
				err  error
				want []string
			}{
				{"subscribe with id", createWithID, []string{"events/subscribe may or may not have been applied", `Retry events/subscribe with id "sub-1"`}},
				{"subscribe without id", createWithoutID, []string{"events/subscribe may or may not have been applied", "server-assigned id", "Retry with an explicit id"}},
				{"unsubscribe", deleteErr, []string{"events/unsubscribe may or may not have been applied", `Retry events/unsubscribe with id "sub-1"`, "subscription not found"}},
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
	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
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
