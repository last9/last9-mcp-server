package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchReplaysValidationBeforeRequest(t *testing.T) {
	validStep := SearchReplayStepArgs{Kind: "click", Target: "pay-button"}
	base := SearchReplaysArgs{
		Application: "checkout-web",
		Environment: "prod",
		From:        1000,
		To:          2000,
		Steps:       []SearchReplayStepArgs{validStep},
	}

	cases := []struct {
		name   string
		mutate func(*SearchReplaysArgs)
	}{
		{"empty application", func(a *SearchReplaysArgs) { a.Application = "  " }},
		{"empty environment", func(a *SearchReplaysArgs) { a.Environment = "" }},
		{"zero from", func(a *SearchReplaysArgs) { a.From = 0 }},
		{"non-increasing window", func(a *SearchReplaysArgs) { a.To = a.From }},
		{"window over 30 days", func(a *SearchReplaysArgs) { a.To = a.From + 30*86400 + 1 }},
		{"zero steps", func(a *SearchReplaysArgs) { a.Steps = nil }},
		{"six steps", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{validStep, validStep, validStep, validStep, validStep, validStep}
		}},
		{"invalid step kind", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "scroll"}} }},
		{"negative within_ms", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "error", WithinMS: new(int64(-1))}}
		}},
		{"within_ms over 30 days", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "error", WithinMS: new(int64(30*86400*1000 + 1))}}
		}},
		{"target over 128 bytes", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "click", Target: strings.Repeat("a", 129)}}
		}},
		{"route over 128 bytes", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "/" + strings.Repeat("r", 128)}}
		}},
		{"error_class over 128 bytes", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "error", ErrorClass: strings.Repeat("E", 129)}}
		}},
		{"control char in target", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "click", Target: "pay\nnow"}} }},
		{"limit negative", func(a *SearchReplaysArgs) { a.Limit = -1 }},
		{"limit over 200", func(a *SearchReplaysArgs) { a.Limit = 201 }},
		{"bad cursor", func(a *SearchReplaysArgs) { a.Cursor = "bad.cursor" }},
		{"unanchored dot-star", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: ".*checkout.*"}}
		}},
		{"unanchored dot-plus", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "error", ErrorClass: ".+Error"}} }},
		{"start-only anchor", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "^/checkout"}}
		}},
		{"end-only anchor", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "/checkout$"}}
		}},
		{"catch-all anchored", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "^.*$"}} }},
		{"leading wildcard anchored", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "^.*checkout$"}}
		}},
		{"inline flag unanchored", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "click", Target: "(?i)pay"}} }},
		{"alternation unanchored", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "error", ErrorClass: "TypeError|RangeError"}}
		}},
		{"anchored top-level alternation", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "^/a|/b$"}} }},
		{"quantified class unanchored", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "[0-9]+"}} }},
		{"shorthand regex class", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: `\d+`}} }},
		{"fully anchored regex", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "^/api/orders$"}}
		}},
		{"within_ms on step 0", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{{Kind: "click", WithinMS: new(int64(10))}}
		}},
		{"within_ms over window", func(a *SearchReplaysArgs) {
			a.Steps = []SearchReplayStepArgs{validStep, {Kind: "error", WithinMS: new((a.To-a.From)*1000 + 1)}}
		}},
		{"fragment in route", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Route: "/a#b"}} }},
		{"leading wildcard", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "click", Target: "*btn"}} }},
		{"lone wildcard", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "click", Target: "*"}} }},
		{"click with route", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "click", Route: "/a"}} }},
		{"navigation with method", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "navigation", Method: "GET"}} }},
		{"request with error_class", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "request", ErrorClass: "E"}} }},
		{"invalid method", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "request", Method: "FETCH"}} }},
		{"invalid status class", func(a *SearchReplaysArgs) { a.Steps = []SearchReplayStepArgs{{Kind: "request", StatusClass: "9xx"}} }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			defer srv.Close()

			args := base
			tc.mutate(&args)
			result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if err == nil || result != nil {
				t.Fatalf("expected validation error, got result=%v err=%v", result, err)
			}
			if hits.Load() != 0 {
				t.Fatalf("expected zero upstream requests on invalid args, got %d", hits.Load())
			}
		})
	}
}

func TestSearchReplaysWireShapeAndResponseShaping(t *testing.T) {
	const (
		streamA = "12345678-1234-1234-1234-123456789011"
		streamB = "12345678-1234-1234-1234-123456789012"
	)

	args := SearchReplaysArgs{
		Application: "cart & pay",
		Environment: "prod",
		From:        100,
		To:          100 + 30*86400,
		Steps: []SearchReplayStepArgs{
			{Kind: "click", Target: "pay-button"},
			{Kind: "navigation", Route: "/api/checkout/*", WithinMS: new(int64(5000))},
			{Kind: "request", Method: "POST", StatusClass: "5xx", Route: "/api/orders"},
			{Kind: "error", ErrorClass: "TypeError"},
		},
		Cursor: "older_cursor",
	}

	var seenBody map[string]any
	var seenPath string
	var seenMethod string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenMethod = r.Method
		if err := json.NewDecoder(r.Body).Decode(&seenBody); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{
			"sessions": [{
				"session_id": "sess_1",
				"last_activity_ms": 105000,
				"duration_ms": 12000,
				"dom_text": "PRIVATE_DOM",
				"events": [{"text": "PRIVATE_RRWEB"}],
				"matched_steps": [
					{"kind": "click", "stream_id": "` + streamA + `", "timestamp_ms": 101000, "offset_ms": 1000, "text": "PRIVATE_STEP"},
					{"kind": "navigation", "stream_id": "` + streamA + `", "timestamp_ms": 102000, "offset_ms": 2000},
					{"kind": "request", "stream_id": "` + streamB + `", "timestamp_ms": 103000, "offset_ms": 500},
					{"kind": "error", "stream_id": "` + streamB + `", "timestamp_ms": 104000, "offset_ms": 1500}
				]
			}],
			"next_cursor": "even_older",
			"truncated": true
		}`))
	}))
	defer srv.Close()

	result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if seenMethod != http.MethodPost || !strings.HasSuffix(seenPath, "/rum/sessions/replay/journey/search") {
		t.Fatalf("unexpected request: %s %s", seenMethod, seenPath)
	}
	if seenBody["limit"] != float64(50) || seenBody["cursor"] != "older_cursor" || seenBody["from"] != float64(args.From) || seenBody["to"] != float64(args.To) || seenBody["region"] == nil {
		t.Fatalf("unexpected wire body: %#v", seenBody)
	}
	dims := seenBody["dimensions"].(map[string]any)
	if dims["application"] != args.Application || dims["environment"] != args.Environment {
		t.Fatalf("unexpected dimensions: %#v", dims)
	}
	reqSteps := seenBody["steps"].([]any)
	if len(reqSteps) != 4 {
		t.Fatalf("expected 4 request steps, got %d", len(reqSteps))
	}

	raw := result.Content[0].(*mcp.TextContent).Text
	for _, secret := range []string{"PRIVATE_DOM", "PRIVATE_RRWEB", "PRIVATE_STEP"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("response leaked %s: %s", secret, raw)
		}
	}

	var decoded searchReplaysOutput
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	if decoded.NextCursor != "even_older" || !decoded.Truncated || len(decoded.Sessions) != 1 {
		t.Fatalf("unexpected pagination/sessions: %#v", decoded)
	}
	s := decoded.Sessions[0]
	if s.SessionID != "sess_1" || s.LastActivityMS != 105000 || s.DurationMS != 12000 || len(s.MatchedSteps) != 4 {
		t.Fatalf("unexpected session: %#v", s)
	}
	if s.URL != s.MatchedSteps[0].URL {
		t.Fatalf("session URL %q does not match first step URL %q", s.URL, s.MatchedSteps[0].URL)
	}
	link, err := url.Parse(s.MatchedSteps[2].URL)
	if err != nil {
		t.Fatalf("parse deeplink: %v", err)
	}
	q := link.Query()
	if link.Scheme != "https" || link.Host != "app.last9.io" || link.Path != "/v2/organizations/test-org/rum" {
		t.Fatalf("unexpected deeplink base: %s", link)
	}
	if q.Get("sessionId") != "sess_1" || q.Get("replayStream") != streamB || q.Get("replayOffset") != "500" || q.Get("application") != args.Application || q.Get("environment") != args.Environment || q.Get("cluster") != "test-cluster" {
		t.Fatalf("unexpected deeplink query: %s", link.RawQuery)
	}
}

func TestSearchReplaysResponseValidationAndErrors(t *testing.T) {
	const streamA = "12345678-1234-1234-1234-123456789011"
	args := SearchReplaysArgs{
		Application: "cart",
		Environment: "test",
		From:        100,
		To:          111,
		Steps:       []SearchReplayStepArgs{{Kind: "click", Target: "buy"}},
		Limit:       200,
		Cursor:      "cur1",
	}

	cases := []struct {
		name   string
		status int
		body   string
		ok     bool
	}{
		{"empty final page", 200, `{"sessions":[],"next_cursor":"","truncated":false}`, true},
		{"literal route with query and bracket selector", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":110999,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"` + streamA + `","timestamp_ms":110999,"offset_ms":0}]}],"next_cursor":"","truncated":false}`, true},
		{"http 403 hides body", 403, `PRIVATE`, false},
		{"http 500 hides body", 500, `PRIVATE`, false},
		{"exclusive end on session", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":111000,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"` + streamA + `","timestamp_ms":101000,"offset_ms":0}]}],"next_cursor":"","truncated":false}`, false},
		{"exclusive end on step", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"` + streamA + `","timestamp_ms":111000,"offset_ms":0}]}],"next_cursor":"","truncated":false}`, false},
		{"truncated without cursor", 200, `{"sessions":[],"next_cursor":"","truncated":true}`, false},
		{"cursor without truncated", 200, `{"sessions":[],"next_cursor":"next_cur","truncated":false}`, false},
		{"cursor loop", 200, `{"sessions":[],"next_cursor":"cur1","truncated":true}`, false},
		{"invalid next cursor", 200, `{"sessions":[],"next_cursor":"bad.cur","truncated":true}`, false},
		{"invalid stream id", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"not-a-uuid","timestamp_ms":101000,"offset_ms":0}]}],"next_cursor":"","truncated":false}`, false},
		{"negative offset", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"` + streamA + `","timestamp_ms":101000,"offset_ms":-1}]}],"next_cursor":"","truncated":false}`, false},
		{"empty matched steps", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[]}],"next_cursor":"","truncated":false}`, false},
		{"invalid matched step kind", 200, `{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[{"kind":"scroll","stream_id":"` + streamA + `","timestamp_ms":101000,"offset_ms":0}]}],"next_cursor":"","truncated":false}`, false},
		{"missing pagination fields", 200, `{"sessions":[]}`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode: %v", err)
				}
				if req["limit"] != float64(200) {
					t.Errorf("limit = %v, want 200", req["limit"])
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if !tc.ok {
				if err == nil || result != nil || strings.Contains(err.Error(), "PRIVATE") {
					t.Fatalf("expected safe failure, got result=%v err=%v", result, err)
				}
				return
			}
			if err != nil || result == nil {
				t.Fatalf("expected success, got result=%v err=%v", result, err)
			}
		})
	}
}

func TestSearchReplaysAllowsLiteralSpecialCharsAndMaxTargetBytes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sessions":[],"next_cursor":"","truncated":false}`))
	}))
	defer srv.Close()

	args := SearchReplaysArgs{
		Application: "checkout",
		Environment: "prod",
		From:        100,
		To:          200,
		Steps: []SearchReplayStepArgs{
			{Kind: "click", Target: strings.Repeat("b", 128)},
			{Kind: "navigation", Route: "/search"},
			{Kind: "click", Target: "button-submit"},
			{Kind: "navigation", Route: "/api/orders"},
			{Kind: "navigation", Route: "/cart/*"},
		},
	}
	if _, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args); err != nil {
		t.Fatalf("expected valid literal/anchored args to pass, got %v", err)
	}
}

// Args are decoded from JSON so an explicit within_ms:0 is distinguishable
// from an omitted one, as it is for MCP callers.
func TestSearchReplaysPreservesExplicitZeroWithinMS(t *testing.T) {
	cases := []struct {
		name     string
		second   string
		wantStep string
	}{
		{"omitted", `{"kind":"error"}`, `{"kind":"error"}`},
		{"zero", `{"kind":"error","within_ms":0}`, `{"kind":"error","within_ms":0}`},
		{"positive", `{"kind":"error","within_ms":1000}`, `{"kind":"error","within_ms":1000}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var seenBody struct {
				Steps []json.RawMessage `json:"steps"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&seenBody); err != nil {
					t.Errorf("decode request: %v", err)
				}
				_, _ = w.Write([]byte(`{"sessions":[],"next_cursor":"","truncated":false}`))
			}))
			defer srv.Close()

			var args SearchReplaysArgs
			raw := `{"application":"cart","environment":"test","from":100,"to":111,"steps":[{"kind":"click"},` + tc.second + `]}`
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				t.Fatalf("decode args: %v", err)
			}
			if _, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(seenBody.Steps) != 2 || string(seenBody.Steps[1]) != tc.wantStep {
				t.Fatalf("second outgoing step = %s, want %s", seenBody.Steps, tc.wantStep)
			}
		})
	}
}

func TestSearchReplaysRejectsExplicitZeroWithinMSOnFirstStep(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var args SearchReplaysArgs
	raw := `{"application":"cart","environment":"test","from":100,"to":111,"steps":[{"kind":"click","within_ms":0}]}`
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatalf("decode args: %v", err)
	}
	result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
	if err == nil || result != nil || !strings.Contains(err.Error(), "step 0 cannot specify within_ms") {
		t.Fatalf("expected step 0 within_ms error, got result=%v err=%v", result, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected zero upstream requests, got %d", hits.Load())
	}
}

func TestSearchReplaysCapsRenderedResultAndResumesAfterLastSession(t *testing.T) {
	const stream = "12345678-1234-1234-1234-123456789011"
	var limits []float64
	var cursors []any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			return
		}
		limit := int(body["limit"].(float64))
		limits = append(limits, body["limit"].(float64))
		cursors = append(cursors, body["cursor"])
		steps := make([]map[string]any, 5)
		for i := range steps {
			steps[i] = map[string]any{"kind": "click", "stream_id": stream, "timestamp_ms": 101000, "offset_ms": 0}
		}
		sessions := make([]map[string]any, limit)
		for i := range sessions {
			sessions[i] = map[string]any{"session_id": fmt.Sprintf("%04d%s", i, strings.Repeat("s", 508)), "last_activity_ms": 105000, "duration_ms": 0, "matched_steps": steps}
		}
		// The cursor resumes after the last returned session, so it depends on the page size.
		if err := json.NewEncoder(w).Encode(map[string]any{"sessions": sessions, "next_cursor": fmt.Sprintf("after_%d", limit), "truncated": true}); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()

	click := SearchReplayStepArgs{Kind: "click"}
	args := SearchReplaysArgs{
		Application: strings.Repeat("a", 512),
		Environment: strings.Repeat("e", 512),
		From:        100,
		To:          111,
		Limit:       200,
		Cursor:      "start",
		Steps:       []SearchReplayStepArgs{click, click, click, click, click},
	}
	result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	raw := result.Content[0].(*mcp.TextContent).Text
	if len(raw) > searchReplaysResultBytes {
		t.Fatalf("rendered result = %d bytes; cap is %d", len(raw), searchReplaysResultBytes)
	}
	var decoded searchReplaysOutput
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("decode output: %v", err)
	}
	kept := len(decoded.Sessions)
	if kept == 0 || kept >= 200 || decoded.LimitReducedTo != kept {
		t.Fatalf("kept %d sessions, limit_reduced_to %d", kept, decoded.LimitReducedTo)
	}
	if len(limits) != 2 || limits[1] != float64(kept) || cursors[1] != "start" {
		t.Fatalf("expected one refetch of the same cursor with limit %d; limits %v cursors %v", kept, limits, cursors)
	}
	if decoded.NextCursor != fmt.Sprintf("after_%d", kept) || !decoded.Truncated {
		t.Fatalf("next_cursor %q does not resume after the returned sessions", decoded.NextCursor)
	}
}

func TestSearchReplaysSmallPageIsNotRefetched(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = w.Write([]byte(`{"sessions":[{"session_id":"s1","last_activity_ms":105000,"duration_ms":0,"matched_steps":[{"kind":"click","stream_id":"12345678-1234-1234-1234-123456789011","timestamp_ms":101000,"offset_ms":0}]}],"next_cursor":"","truncated":false}`))
	}))
	defer srv.Close()
	args := SearchReplaysArgs{Application: "cart", Environment: "test", From: 100, To: 111, Steps: []SearchReplayStepArgs{{Kind: "click"}}}
	result, _, err := NewSearchReplaysHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	raw := result.Content[0].(*mcp.TextContent).Text
	if calls.Load() != 1 || strings.Contains(raw, "limit_reduced_to") {
		t.Fatalf("small page: %d calls, result %s", calls.Load(), raw)
	}
}
