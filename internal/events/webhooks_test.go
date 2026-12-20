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
