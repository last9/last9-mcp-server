package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReplayDiscovery(t *testing.T) {
	args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: "older"}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"recorded", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0,"text":"PRIVATE"}],"next_cursor":"earlier","truncated":false}`, true},
		{"last included millisecond", 200, `{"sessions":[{"session_id":"short","last_activity_ms":110999,"duration_ms":0}],"next_cursor":"","truncated":false}`, true},
		{"exclusive end", 200, `{"sessions":[{"session_id":"short","last_activity_ms":111000,"duration_ms":0}],"next_cursor":"","truncated":false}`, false},
		{"denied", 403, `PRIVATE`, false},
		{"missing duration", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000}],"next_cursor":"","truncated":false}`, false},
		{"missing page state", 200, `{"sessions":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["cursor"] != "older" || body["region"] == nil || body["platform"] != "web" || !strings.HasSuffix(r.URL.Path, "/replay/search") {
					t.Error("missing discovery scope")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if !tc.ok {
				if err == nil || result != nil || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal("expected safe failure")
				}
				return
			}
			if err != nil || result.Meta != nil || result.Content[0].(*mcp.TextContent).Text != strings.Replace(tc.body, `,"text":"PRIVATE"`, "", 1) {
				t.Fatal("expected only scoped recording metadata and continuation")
			}
		})
	}
}

// Rows tied on last_activity_ms have no stable order across requests, so only a
// page within the limit is safe to return: slicing a larger one can skip or
// repeat sessions. A larger page fails instead of dropping evidence.
func TestReplayDiscoveryRequiresBoundedPage(t *testing.T) {
	page := func(earlier, tied int) string {
		sessions := make([]string, 0, earlier+tied)
		for i := range earlier + tied {
			last := 101000
			if i < earlier {
				last = 102000
			}
			sessions = append(sessions, fmt.Sprintf(`{"session_id":"s%05d","last_activity_ms":%d,"duration_ms":0}`, i, last))
		}
		return `{"sessions":[` + strings.Join(sessions, ",") + `],"next_cursor":"earlier","truncated":false}`
	}
	for _, tc := range []struct {
		name          string
		earlier, tied int
		ok            bool
	}{
		{"full page", 0, 50, true},
		{"one over", 0, 51, false},
		{"tie group after earlier rows", 49, 10000, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := page(tc.earlier, tc.tied)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				if json.NewDecoder(r.Body).Decode(&req) != nil || req["cursor"] != "older" || req["limit"] != float64(50) {
					t.Error("expected the upstream cursor and page size")
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: "older"}
			result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if !tc.ok {
				if err == nil || result != nil {
					t.Fatal("expected an oversized page to fail")
				}
				return
			}
			if err != nil || result.Content[0].(*mcp.TextContent).Text != body {
				t.Fatalf("expected the page unchanged, got %v", err)
			}
		})
	}
}

func TestReplayDiscoveryRejectsBadContinuation(t *testing.T) {
	for _, cursor := range []string{"older.0", "older.50x", "older.3000", "older.10000", ".", "a.b.50"} {
		t.Run(cursor, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":"","truncated":false}`))
			}))
			defer srv.Close()
			args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: cursor}
			if result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args); err == nil || result != nil {
				t.Fatal("expected an invalid continuation error")
			}
		})
	}
}

func TestReplayEvidence(t *testing.T) {
	const id = "12345678-1234-1234-1234-123456789012"
	const payload = `{"streams":[{"stream_id":"12345678-1234-1234-1234-123456789011","first_timestamp_ms":100000,"last_timestamp_ms":100100,"event_count":2},{"stream_id":"` + id + `","first_timestamp_ms":101000,"last_timestamp_ms":110920,"event_count":17}],"events":[{"text":"PRIVATE"}],"incomplete_reason":null}`
	args := GetSessionReplayArgs{SessionID: "checkout", Application: "cart & pay", Environment: "test", From: 100, To: 111, StreamID: id, OffsetMS: 8920}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"second stream", 200, payload, "available"},
		{"no recording", 200, `{"streams":[],"incomplete_reason":null}`, "not_found"},
		{"missing metadata", 200, `{}`, "error"},
		{"incomplete", 200, strings.Replace(payload, "null", `"PRIVATE"`, 1), "partial"},
		{"denied", 403, `PRIVATE`, "error"},
		{"expired", 410, `PRIVATE`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || r.Method != "POST" || body["stream_id"] != nil || body["region"] == nil || body["from"] != float64(100) || body["to"] != float64(111) || body["dimensions"].(map[string]any)["application"] != args.Application {
					t.Error("expected scoped metadata only")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if tc.want == "error" {
				if err == nil || strings.Contains(err.Error(), "PRIVATE") || result != nil {
					t.Fatal("expected safe failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if strings.Contains(text, "PRIVATE") || !strings.Contains(text, `"availability":"`+tc.want+`"`) {
				t.Fatal("unsafe or unexpected replay evidence")
			}
			if tc.want != "available" {
				if result.Meta != nil {
					t.Fatal("unverified link")
				}
				return
			}
			link, err := url.Parse(result.Meta["reference_url"].(string))
			if err != nil {
				t.Fatal(err)
			}
			q := link.Query()
			if link.Scheme != "https" || link.Host != "app.last9.io" || q.Get("cluster") != "test-cluster" {
				t.Fatalf("link %q is not an absolute Last9 UI URL", link)
			}
			if link.Path != "/v2/organizations/test-org/rum" || q.Get("rumTab") != "sessions" || q.Get("sessionId") != "checkout" || q.Get("replayOffset") != "8920" || q.Get("replayStream") != id || q.Get("application") != args.Application || q.Get("from") != "100" || q.Get("to") != "111" {
				t.Fatal("incorrect link scope")
			}
		})
	}
}
