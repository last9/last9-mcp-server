package mcpevents

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func testAPIConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestSubscriptionLifecycleClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/mcp_event_subscriptions":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(Subscription{
				ID:             "sub-1",
				EventName:      "last9.alert.state_changed",
				CallbackURL:    "https://client.example.com/hook",
				Status:         "active",
				DeliveryStatus: "healthy",
				RefreshBefore:  "2026-12-17T10:58:00Z",
				ExpiresAt:      "2026-12-17T11:00:00Z",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions":
			_ = json.NewEncoder(w).Encode(ListSubscriptionsResponse{
				Subscriptions: []Subscription{{ID: "sub-1", EventName: "last9.alert.state_changed"}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions/sub-1":
			_ = json.NewEncoder(w).Encode(Subscription{ID: "sub-1", EventName: "last9.alert.state_changed"})
		case r.Method == http.MethodPost && r.URL.Path == "/mcp_event_subscriptions/sub-1/deliver":
			_ = json.NewEncoder(w).Encode(DeliverEventResponse{
				Delivered:      true,
				SubscriptionID: "sub-1",
				EventID:        "evt-1",
				Cursor:         "cur-1",
				DeliveryStatus: "healthy",
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/mcp_event_subscriptions/sub-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := last9api.NewClient(srv.Client(), testAPIConfig(srv.URL))
	ctx := context.Background()

	created, err := CreateSubscription(ctx, client, CreateSubscriptionInput{
		EventName:   "last9.alert.state_changed",
		CallbackURL: "https://client.example.com/hook",
		Secret:      "whsec_c2VjcmV0",
	})
	if err != nil || created.ID != "sub-1" {
		t.Fatalf("CreateSubscription = %+v, %v", created, err)
	}

	listed, err := ListSubscriptions(ctx, client)
	if err != nil || len(listed) != 1 || listed[0].ID != "sub-1" {
		t.Fatalf("ListSubscriptions = %+v, %v", listed, err)
	}

	got, err := GetSubscription(ctx, client, "sub-1")
	if err != nil || got.ID != "sub-1" {
		t.Fatalf("GetSubscription = %+v, %v", got, err)
	}

	delivered, err := DeliverEvent(ctx, client, DeliverEventInput{
		SubscriptionID: "sub-1",
		EventID:        "evt-1",
		Payload:        json.RawMessage(`{"eventId":"evt-1"}`),
		Cursor:         "cur-1",
	})
	if err != nil || !delivered.Delivered {
		t.Fatalf("DeliverEvent = %+v, %v", delivered, err)
	}

	if err := DeleteSubscription(ctx, client, "sub-1"); err != nil {
		t.Fatalf("DeleteSubscription = %v", err)
	}
}

func TestDeliverEventReportsReplacedCallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"conflict"}`))
	}))
	defer srv.Close()

	client := last9api.NewClient(srv.Client(), testAPIConfig(srv.URL))
	_, err := DeliverEvent(context.Background(), client, DeliverEventInput{
		SubscriptionID: "sub-1", CallbackURL: "https://old.example/hook", EventID: "event", Payload: json.RawMessage(`{}`),
	})
	if !errors.Is(err, ErrCallbackReplaced) {
		t.Fatalf("DeliverEvent error = %v, want ErrCallbackReplaced", err)
	}
}

func TestDeleteSubscriptionEscapesIDPathSegment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.EscapedPath() != "/mcp_event_subscriptions/sub%2F..%2Fetc" {
			t.Errorf("request = %s %s", r.Method, r.URL.EscapedPath())
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := last9api.NewClient(srv.Client(), testAPIConfig(srv.URL))
	if err := DeleteSubscription(context.Background(), client, "sub/../etc"); err != nil {
		t.Fatalf("DeleteSubscription = %v", err)
	}
}

func TestTestSubscriptionDistinguishesDeliveryFailureFromGateway502(t *testing.T) {
	t.Run("structured webhook delivery failure", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"status":502,"error":"webhook test delivery failed: callback https://client.example/hook?token=abc returned 503"}`))
		}))
		defer srv.Close()

		client := last9api.NewClient(srv.Client(), testAPIConfig(srv.URL))
		_, err := TestSubscription(context.Background(), client, "sub-1")
		var deliveryFailed *TestDeliveryFailedError
		if !errors.As(err, &deliveryFailed) {
			t.Fatalf("err = %v, want TestDeliveryFailedError", err)
		}
		want := "webhook test delivery failed: callback [redacted-url] returned 503"
		if deliveryFailed.Reason != want {
			t.Fatalf("Reason = %q, want %q", deliveryFailed.Reason, want)
		}
	})

	for name, body := range map[string]string{
		"empty":          "",
		"html":           "<html>502 Bad Gateway</html>",
		"unrelated json": `{"error":"Bad Gateway"}`,
	} {
		t.Run("gateway 502 "+name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			client := last9api.NewClient(srv.Client(), testAPIConfig(srv.URL))
			_, err := TestSubscription(context.Background(), client, "sub-1")
			var deliveryFailed *TestDeliveryFailedError
			if errors.As(err, &deliveryFailed) {
				t.Fatalf("err unexpectedly matched TestDeliveryFailedError: %v", deliveryFailed)
			}
			var unknown *utils.WriteOutcomeUnknownError
			if !errors.As(err, &unknown) {
				t.Fatalf("err = %v, want WriteOutcomeUnknownError", err)
			}
		})
	}
}
