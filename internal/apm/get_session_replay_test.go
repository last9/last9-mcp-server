package apm

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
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
		{"recorded", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0,"text":"PRIVATE"}],"next_cursor":"earlier","truncated":true}`, true},
		{"empty final page", 200, `{"sessions":[],"next_cursor":"","truncated":false}`, true},
		{"last included millisecond", 200, `{"sessions":[{"session_id":"short","last_activity_ms":110999,"duration_ms":0}],"next_cursor":"","truncated":false}`, true},
		{"duration equals window", 200, `{"sessions":[{"session_id":"short","last_activity_ms":110000,"duration_ms":11000}],"next_cursor":"","truncated":false}`, true},
		{"session begins before window", 200, `{"sessions":[{"session_id":"short","last_activity_ms":110000,"duration_ms":12000}],"next_cursor":"","truncated":false}`, true},
		{"exclusive end", 200, `{"sessions":[{"session_id":"short","last_activity_ms":111000,"duration_ms":0}],"next_cursor":"","truncated":false}`, false},
		{"denied", 403, `PRIVATE`, false},
		{"missing duration", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000}],"next_cursor":"","truncated":false}`, false},
		{"missing page state", 200, `{"sessions":[]}`, false},
		{"truncated without continuation", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":"","truncated":true}`, false},
		{"continuation without truncation", 200, `{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":"earlier","truncated":false}`, false},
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
		return `{"sessions":[` + strings.Join(sessions, ",") + `],"next_cursor":"earlier","truncated":true}`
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
	for _, cursor := range []string{
		"older.0",
		"older.50x",
		"older.3000",
		"older.10000",
		".",
		"a.b.50",
		"older 1",
		"older\n",
		"older\x00",
		"=",
		"a=b",
		"a===",
		"a+b",
		"a/b",
		strings.Repeat("a", 4097),
	} {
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

	t.Run("accepts bounded base64url token up to 4096 bytes", func(t *testing.T) {
		longCursor := strings.Repeat("a", 4096)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":"","truncated":false}`))
		}))
		defer srv.Close()
		args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: longCursor}
		result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
		if err != nil || result == nil {
			t.Fatalf("expected 4096-byte base64url cursor to succeed, got %v", err)
		}
	})

	t.Run("rejects next_cursor loop", func(t *testing.T) {
		token := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"scope_digest":"abc","last_activity_ms":101000,"session_id":"short"}`))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, `{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":%q,"truncated":true}`, token)
		}))
		defer srv.Close()
		args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: token}
		if result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args); err == nil || result != nil {
			t.Fatal("expected next_cursor == cursor loop to fail")
		}
	})

	t.Run("rejects invalid next_cursor from upstream", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"short","last_activity_ms":101000,"duration_ms":0}],"next_cursor":"older.50","truncated":true}`))
		}))
		defer srv.Close()
		args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111}
		if result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args); err == nil || result != nil {
			t.Fatal("expected invalid upstream next_cursor to fail")
		}
	})
}

func TestReplayDiscoveryDeterministicPaging(t *testing.T) {
	type stubSession struct {
		SessionID      string `json:"session_id"`
		LastActivityMS int64  `json:"last_activity_ms"`
		DurationMS     int64  `json:"duration_ms"`
	}
	type stubCursor struct {
		V              int    `json:"v"`
		ScopeDigest    string `json:"scope_digest"`
		LastActivityMS int64  `json:"last_activity_ms"`
		SessionID      string `json:"session_id"`
	}
	encodeCursor := func(lastMS int64, sessionID string) string {
		raw, _ := json.Marshal(stubCursor{
			V:              1,
			ScopeDigest:    strings.Repeat("ab", 32),
			LastActivityMS: lastMS,
			SessionID:      sessionID,
		})
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	decodeCursor := func(token string) (stubCursor, error) {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
		if err != nil {
			return stubCursor{}, err
		}
		var c stubCursor
		err = json.Unmarshal(raw, &c)
		return c, err
	}

	buildDataset := func(seed int64, earlier, tied int) []stubSession {
		rows := make([]stubSession, 0, earlier+tied)
		for i := range earlier {
			rows = append(rows, stubSession{
				SessionID:      "early_" + strconv.Itoa(i),
				LastActivityMS: 105000 + int64(i/5),
				DurationMS:     1000,
			})
		}
		for i := range tied {
			rows = append(rows, stubSession{
				SessionID:      fmt.Sprintf("tie_%05d", i),
				LastActivityMS: 101000,
				DurationMS:     500,
			})
		}
		rng := rand.New(rand.NewSource(seed))
		rng.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
		return rows
	}

	for _, tc := range []struct {
		name          string
		earlier, tied int
	}{
		{"shuffled ties of 50 rows", 0, 50},
		{"shuffled ties of 3000 rows", 0, 3000},
		{"10000-row tie group after earlier rows", 49, 10000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataset := buildDataset(42, tc.earlier, tc.tied)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Cursor string `json:"cursor"`
					Limit  int    `json:"limit"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				limit := req.Limit
				if limit <= 0 || limit > 50 {
					limit = 50
				}
				var cur stubCursor
				hasCursor := false
				if req.Cursor != "" {
					var err error
					cur, err = decodeCursor(req.Cursor)
					if err != nil {
						http.Error(w, "bad cursor", http.StatusBadRequest)
						return
					}
					hasCursor = true
				}
				// Re-shuffle on every request to ensure deterministic total order comes from keyset sort, not slice order.
				shuffled := append([]stubSession(nil), dataset...)
				rand.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

				var filtered []stubSession
				for _, row := range shuffled {
					if !hasCursor || row.LastActivityMS < cur.LastActivityMS || (row.LastActivityMS == cur.LastActivityMS && row.SessionID < cur.SessionID) {
						filtered = append(filtered, row)
					}
				}
				sort.Slice(filtered, func(i, j int) bool {
					if filtered[i].LastActivityMS != filtered[j].LastActivityMS {
						return filtered[i].LastActivityMS > filtered[j].LastActivityMS
					}
					return filtered[i].SessionID > filtered[j].SessionID
				})
				nextCursor := ""
				truncated := false
				if len(filtered) > limit {
					filtered = filtered[:limit]
					last := filtered[len(filtered)-1]
					nextCursor = encodeCursor(last.LastActivityMS, last.SessionID)
					truncated = true
				}
				if filtered == nil {
					filtered = []stubSession{}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sessions":    filtered,
					"next_cursor": nextCursor,
					"truncated":   truncated,
				})
			}))
			defer srv.Close()

			handler := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))
			seen := make(map[string]int, len(dataset))
			var prevLast int64
			var prevID string
			hasPrev := false
			cursor := ""
			for pages := 0; ; pages++ {
				if pages > len(dataset)/50+2 {
					t.Fatalf("exceeded expected page count at page %d", pages)
				}
				args := GetSessionReplayArgs{Application: "cart", Environment: "test", From: 100, To: 111, Cursor: cursor}
				result, _, err := handler(context.Background(), nil, args)
				if err != nil {
					t.Fatalf("page %d failed: %v", pages, err)
				}
				var page struct {
					Sessions   []stubSession `json:"sessions"`
					NextCursor string        `json:"next_cursor"`
					Truncated  bool          `json:"truncated"`
				}
				if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &page); err != nil {
					t.Fatalf("decode page %d: %v", pages, err)
				}
				if len(page.Sessions) > 50 {
					t.Fatalf("page %d exceeded 50 rows: %d", pages, len(page.Sessions))
				}
				for _, s := range page.Sessions {
					seen[s.SessionID]++
					if seen[s.SessionID] != 1 {
						t.Fatalf("duplicate session_id %q", s.SessionID)
					}
					if hasPrev {
						if s.LastActivityMS > prevLast || (s.LastActivityMS == prevLast && s.SessionID >= prevID) {
							t.Fatalf("non-descending order: prev=(%d,%s) cur=(%d,%s)", prevLast, prevID, s.LastActivityMS, s.SessionID)
						}
					}
					prevLast, prevID, hasPrev = s.LastActivityMS, s.SessionID, true
				}
				if page.NextCursor == "" {
					if page.Truncated {
						t.Fatal("final page reported truncated=true with empty next_cursor")
					}
					break
				}
				if !page.Truncated {
					t.Fatal("non-final page reported truncated=false with non-empty next_cursor")
				}
				cursor = page.NextCursor
			}
			if len(seen) != len(dataset) {
				t.Fatalf("expected %d unique sessions, got %d", len(dataset), len(seen))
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
		{"no completeness marker", 200, strings.Replace(payload, `,"incomplete_reason":null`, "", 1), "partial"},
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

func TestReplayOffsetErrorsNameTheCause(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("expected rejection before any request")
	}))
	defer srv.Close()
	base := GetSessionReplayArgs{SessionID: "checkout", Application: "cart", Environment: "test", From: 100, To: 111}
	for _, tc := range []struct {
		name     string
		streamID string
		offset   int64
		want     string
	}{
		{"negative with stream", "12345678-1234-1234-1234-123456789012", -1, "offset_ms must be at least 0"},
		{"negative without stream", "", -1, "offset_ms must be at least 0"},
		{"positive without stream", "", 5, "offset_ms requires stream_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := base
			args.StreamID, args.OffsetMS = tc.streamID, tc.offset
			_, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
