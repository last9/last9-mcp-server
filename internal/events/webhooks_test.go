package events

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
