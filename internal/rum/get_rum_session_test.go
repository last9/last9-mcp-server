package rum

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetRUMSessionTimelineAndZeroTimestamps(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, selectResultJSON(t, []map[string]any{
			{"ts": "bad-ts", "name": "interaction:click", "view": "v1"},
			{"ts": "1700000000.0", "name": "View", "route": "/orgs/acme/home", "view": "v1", "user_id": "u1"},
			{"ts": 1700000010.0, "name": "POST /api/pay", "kind": "SPAN_KIND_CLIENT", "status": "STATUS_CODE_ERROR", "duration": 250000000.0, "fingerprint": "fp1", "exc_type": "FetchError", "exc_message": "500", "trace": "tr1", "view": "v1"},
		}))
	})

	res, _, err := NewGetRUMSessionHandler(client, cfg)(context.Background(), nil, GetRUMSessionArgs{App: "web-app", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		FirstSeen       string          `json:"first_seen"`
		LastSeen        string          `json:"last_seen"`
		DurationSeconds float64         `json:"duration_seconds"`
		Counts          sessionCounts   `json:"counts"`
		Timeline        []timelineEvent `json:"timeline"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.FirstSeen != "2023-11-14T22:13:20Z" || out.DurationSeconds != 10 {
		t.Fatalf("unexpected bounds: first=%s last=%s dur=%v", out.FirstSeen, out.LastSeen, out.DurationSeconds)
	}
	if out.Counts.Requests != 1 || out.Counts.FailedOrSlow != 1 || out.Counts.Errors != 1 || out.Counts.Interactions != 1 || out.Counts.Views != 1 {
		t.Fatalf("counts = %+v", out.Counts)
	}
	if len(out.Timeline) != 2 || out.Timeline[0].Route != "/orgs/:id/home" {
		t.Fatalf("timeline = %+v", out.Timeline)
	}
}

func TestGetRUMSessionDataframeSelectRows(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
			{"ts": "2026-12-17T09:22:32.0Z", "name": "View", "route": "/orgs/acme/home", "view": "v1", "user_id": "u1"},
			{"ts": "2026-12-17T09:22:48.0Z", "name": "POST /api/pay", "kind": "SPAN_KIND_CLIENT", "status": "STATUS_CODE_ERROR", "duration": 250000000.0, "fingerprint": "fp1", "exc_type": "FetchError", "exc_message": "500", "trace": "tr1", "view": "v1"},
		}))
	})

	res, _, err := NewGetRUMSessionHandler(client, cfg)(context.Background(), nil, GetRUMSessionArgs{App: "web-app", SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		FirstSeen       string          `json:"first_seen"`
		LastSeen        string          `json:"last_seen"`
		DurationSeconds float64         `json:"duration_seconds"`
		Counts          sessionCounts   `json:"counts"`
		Timeline        []timelineEvent `json:"timeline"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.FirstSeen != "2026-12-17T09:22:32Z" || out.LastSeen != "2026-12-17T09:22:48Z" || out.DurationSeconds != 16 {
		t.Fatalf("unexpected bounds: first=%s last=%s dur=%v", out.FirstSeen, out.LastSeen, out.DurationSeconds)
	}
	if out.Counts.Views != 1 || out.Counts.Requests != 1 || out.Counts.Errors != 1 {
		t.Fatalf("counts = %+v", out.Counts)
	}
	if len(out.Timeline) != 2 || out.Timeline[1].TraceID != "tr1" {
		t.Fatalf("timeline = %+v", out.Timeline)
	}
}
