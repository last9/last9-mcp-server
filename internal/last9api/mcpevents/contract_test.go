package mcpevents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"last9-mcp/internal/last9api"
)

// Moving to a new contract version updates all three constants together.
const (
	subscriptionContractPath    = "../../../contracts/mcp-event-subscriptions-v1.json"
	subscriptionContractVersion = "mcp-event-subscriptions/v1"
	// The API vendors the same file and pins the same hash, so neither side can
	// change the shape alone. Update both together.
	subscriptionContractSHA256 = "593e657c1852f62d275de9ce0427316e27b4d68d986c874441d05c649c4dd227"
)

type contractCall struct {
	Method         string          `json:"method"`
	Path           string          `json:"path"`
	Request        json.RawMessage `json:"request"`
	Response       json.RawMessage `json:"response"`
	ConflictStatus int             `json:"conflict_status"`
	FailedResponse json.RawMessage `json:"failed_response"`
}

type subscriptionContract struct {
	ContractVersion    string       `json:"contract_version"`
	CreateSubscription contractCall `json:"create_subscription"`
	ListSubscriptions  contractCall `json:"list_subscriptions"`
	DeliverEvent       contractCall `json:"deliver_event"`
	TestSubscription   contractCall `json:"test_subscription"`
}

func loadSubscriptionContract(t *testing.T) subscriptionContract {
	t.Helper()
	b, err := os.ReadFile(subscriptionContractPath)
	if err != nil {
		t.Fatal(err)
	}
	var c subscriptionContract
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.ContractVersion != subscriptionContractVersion {
		t.Fatalf("contract_version = %q, want %q", c.ContractVersion, subscriptionContractVersion)
	}
	return c
}

// assertSameJSON fails when got drops, adds or changes any field of want.
func assertSameJSON(t *testing.T, what string, got, want []byte) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("%s: %v in %s", what, err, got)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatalf("%s contract: %v", what, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("%s does not match the contract\n got: %s\nwant: %s", what, got, want)
	}
}

// contractServer answers one contract call with its response verbatim and
// records the request body the client sent.
func contractServer(t *testing.T, call contractCall, status int) (*last9api.Client, *[]byte) {
	t.Helper()
	var sent []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != call.Method || r.URL.Path != call.Path {
			t.Errorf("request = %s %s, contract = %s %s", r.Method, r.URL.Path, call.Method, call.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		sent, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = w.Write(call.Response)
	}))
	t.Cleanup(srv.Close)
	return last9api.NewClient(srv.Client(), testAPIConfig(srv.URL)), &sent
}

func TestSubscriptionContractIsPinned(t *testing.T) {
	b, err := os.ReadFile(subscriptionContractPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	if got := hex.EncodeToString(sum[:]); got != subscriptionContractSHA256 {
		t.Fatalf("%s sha256 = %s; changing it is a breaking change for the API, which pins %s", filepath.Base(subscriptionContractPath), got, subscriptionContractSHA256)
	}
}

// The dispatcher refuses every persisted webhook whose authorization_context
// is missing, so create must send it and list must hand it back unchanged.
func TestCreateSubscriptionMatchesContract(t *testing.T) {
	call := loadSubscriptionContract(t).CreateSubscription
	client, sent := contractServer(t, call, http.StatusCreated)

	var in CreateSubscriptionInput
	if err := json.Unmarshal(call.Request, &in); err != nil {
		t.Fatal(err)
	}
	created, err := CreateSubscription(context.Background(), client, in)
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, "create request", *sent, call.Request)

	got, err := json.Marshal(created)
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, "create response", got, call.Response)
}

func TestListSubscriptionsMatchesContract(t *testing.T) {
	call := loadSubscriptionContract(t).ListSubscriptions
	client, _ := contractServer(t, call, http.StatusOK)

	listed, err := ListSubscriptions(context.Background(), client)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(ListSubscriptionsResponse{Subscriptions: listed})
	if err != nil {
		t.Fatal(err)
	}
	assertSameJSON(t, "list response", got, call.Response)
}

// Deliver names the callback its events were read for; the API refuses a
// replaced callback with the contract's conflict status.
func TestDeliverEventMatchesContract(t *testing.T) {
	call := loadSubscriptionContract(t).DeliverEvent
	call.Response = []byte(`{"error":"conflict"}`)
	client, sent := contractServer(t, call, call.ConflictStatus)

	var in DeliverEventInput
	if err := json.Unmarshal(call.Request, &in); err != nil {
		t.Fatal(err)
	}
	in.SubscriptionID = "11111111-1111-4111-8111-111111111111"
	_, err := DeliverEvent(context.Background(), client, in)
	if !errors.Is(err, ErrCallbackReplaced) {
		t.Fatalf("DeliverEvent error = %v, want ErrCallbackReplaced", err)
	}
	assertSameJSON(t, "deliver request", *sent, call.Request)
}

// Each test sends a fresh event ID, so receivers with replay protection
// accept a second test; a failed delivery says why.
func TestTestSubscriptionMatchesContract(t *testing.T) {
	call := loadSubscriptionContract(t).TestSubscription
	var eventIDs []string
	for name, response := range map[string]json.RawMessage{"test response": call.Response, "failed test response": call.FailedResponse} {
		call.Response = response
		client, _ := contractServer(t, call, http.StatusOK)

		res, err := TestSubscription(context.Background(), client, "11111111-1111-4111-8111-111111111111")
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		assertSameJSON(t, name, got, response)
		if strings.Contains(res.EventID, res.SubscriptionID) {
			t.Errorf("%s event_id %q is derived from the subscription id", name, res.EventID)
		}
		eventIDs = append(eventIDs, res.EventID)
	}
	if eventIDs[0] == eventIDs[1] {
		t.Errorf("both test responses use event_id %q", eventIDs[0])
	}
}
