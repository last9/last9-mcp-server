package events

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPollResumesWithoutDuplicatesAndAppliesFilters(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	source := func(context.Context, string, map[string]any, time.Time, time.Time) ([]Occurrence, error) {
		return []Occurrence{
			{EventID: "old", Name: AlertStateChanged, Timestamp: t0, Data: map[string]any{"state": "firing"}},
			{EventID: "wanted", Name: AlertStateChanged, Timestamp: t0.Add(time.Second), Data: map[string]any{"state": "firing"}},
			{EventID: "normal", Name: AlertStateChanged, Timestamp: t0.Add(2 * time.Second), Data: map[string]any{"state": "normal"}},
		}, nil
	}
	s := New(source, func() time.Time { return t0 })

	first, err := s.Poll(t.Context(), PollParams{Name: AlertStateChanged, Arguments: map[string]any{"state": "firing"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 || first.Cursor == "" {
		t.Fatalf("first events = %#v", first.Events)
	}

	second, err := s.Poll(t.Context(), PollParams{Name: AlertStateChanged, Arguments: map[string]any{"state": "firing"}, Cursor: &first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 1 || second.Events[0].EventID != "wanted" {
		t.Fatalf("resumed events = %#v", second.Events)
	}
	third, err := s.Poll(t.Context(), PollParams{Name: AlertStateChanged, Arguments: map[string]any{"state": "firing"}, Cursor: &second.Cursor})
	if err != nil || len(third.Events) != 0 {
		t.Fatalf("overlap poll = %#v, %v", third.Events, err)
	}
}

func TestPollEmptyPageCursorUsesSourceCutoff(t *testing.T) {
	t0 := time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC)
	now := t0
	source := func(context.Context, string, map[string]any, time.Time, time.Time) ([]Occurrence, error) {
		now = t0.Add(2 * time.Second)
		return nil, nil
	}
	s := New(source, func() time.Time { return now })

	initial, err := s.Poll(t.Context(), PollParams{Name: AlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}
	now = t0.Add(time.Second)
	result, err := s.Poll(t.Context(), PollParams{Name: AlertStateChanged, Cursor: &initial.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	position, err := decodeCursor(&result.Cursor)
	if err != nil {
		t.Fatal(err)
	}
	if want := t0.Add(time.Second); !position.Timestamp.Equal(want) {
		t.Fatalf("cursor timestamp = %s, want source cutoff %s", position.Timestamp, want)
	}
}

func TestRegisterAdvertisesAndServesEventsOnlyWhenEnabled(t *testing.T) {
	t.Run("enabled", func(t *testing.T) {
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		service := New(func(context.Context, string, map[string]any, time.Time, time.Time) ([]Occurrence, error) {
			return nil, nil
		}, time.Now)
		if err := Register(server, service, Availability{Alerts: true}); err != nil {
			t.Fatal(err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		if err := mcp.AddSendingCustomMethod[*listParams, *listResult](client, "events/list"); err != nil {
			t.Fatal(err)
		}
		cs := connect(t, server, client)
		if _, ok := cs.InitializeResult().Capabilities.Extensions[Extension]; !ok {
			t.Fatalf("initialize extensions = %#v", cs.InitializeResult().Capabilities.Extensions)
		}
		result, err := mcp.CallCustomMethod[*listParams, *listResult](t.Context(), cs, "events/list", &listParams{})
		if err != nil || len(result.Events) != 1 {
			t.Fatalf("events/list = %#v, %v", result, err)
		}
	})

	t.Run("disabled", func(t *testing.T) {
		server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		if err := mcp.AddSendingCustomMethod[*listParams, *listResult](client, "events/list"); err != nil {
			t.Fatal(err)
		}
		cs := connect(t, server, client)
		_, err := mcp.CallCustomMethod[*listParams, *listResult](t.Context(), cs, "events/list", &listParams{})
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeMethodNotFound {
			t.Fatalf("events/list error = %v, want -32601", err)
		}
	})
}

func connect(t *testing.T, server *mcp.Server, client *mcp.Client) *mcp.ClientSession {
	t.Helper()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	clientSession, err := client.Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

func TestListHonorsToolsets(t *testing.T) {
	s := New(nil, time.Now)
	got := s.List(Availability{Alerts: true, Metrics: true})
	if len(got.Events) != 2 || got.Events[0].Name != AlertStateChanged || got.Events[1].Name != ChangeEventCreated {
		t.Fatalf("events = %#v", got.Events)
	}
}
