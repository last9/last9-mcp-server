package events

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
)

type staticRoundTripper struct {
	body []byte
}

func (rt staticRoundTripper) RoundTrip(_ *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(rt.body)),
	}, nil
}

func benchmarkCursorState(eventName string, stateEntries, seenEntries int) cursorState {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	state := make(map[string]string, stateEntries)
	for i := range stateEntries {
		state[fmt.Sprintf("rule-%04d", i)] = "normal"
	}
	seen := make([]string, seenEntries)
	for i := range seenEntries {
		seen[i] = fmt.Sprintf("prev-%04d", i)
	}
	return cursorState{
		Version:      cursorVersion,
		Event:        eventName,
		SinceMs:      base.UnixMilli(),
		Seen:         seen,
		BoundarySeen: append([]string(nil), seen...),
		State:        state,
	}
}

func buildAlertCandidates(prev cursorState, count int) []EventOccurrence {
	base := time.Date(2026, 12, 20, 10, 1, 0, 0, time.UTC)
	next := cloneCursorState(prev, base)
	events := make([]EventOccurrence, 0, count)
	for i := range count {
		key := fmt.Sprintf("rule-%04d", i)
		next.State[key] = "firing"
		ts := base.Add(time.Duration((count-1-i)%60) * time.Second).Format(time.RFC3339)
		events = appendOccurrence(events, next, EventOccurrence{
			EventID:   fmt.Sprintf("alr-%04d", i),
			Name:      EventAlertStateChanged,
			Timestamp: ts,
			Data: map[string]any{
				"alert_group_id": "ag-1",
				"rule_id":        key,
				"rule_name":      "High Latency",
				"state":          "firing",
				"previous_state": "normal",
				"severity":       "critical",
			},
		})
	}
	return events
}

func buildChangeCandidates(prev cursorState, count int) []EventOccurrence {
	base := time.Date(2026, 12, 20, 10, 1, 0, 0, time.UTC)
	next := cloneCursorState(prev, base)
	events := make([]EventOccurrence, 0, count)
	for i := range count {
		ts := base.Add(time.Duration((count-1-i)%120) * time.Second).Format(time.RFC3339Nano)
		events = appendOccurrence(events, next, EventOccurrence{
			EventID:   fmt.Sprintf("chg-%04d", i),
			Name:      EventChangeEventRecorded,
			Timestamp: ts,
			Data: map[string]any{
				"event_name":   "deploy",
				"event_state":  "start",
				"service_name": "checkout",
				"env":          "prod",
			},
		})
	}
	return events
}

func BenchmarkFinalizePollBatch(b *testing.B) {
	cfg := models.Config{SigningKeys: testKeys(), OrgSlug: "bench-org", APIHost: "app.example.test"}
	mgr := NewManager(http.DefaultClient, cfg, nil)

	for _, count := range []int{100, 1000} {
		b.Run("alerts_"+strconv.Itoa(count), func(b *testing.B) {
			prev := benchmarkCursorState(EventAlertStateChanged, maxStateEntries, maxSeenIDs)
			terminal := cloneCursorState(prev, time.UnixMilli(prev.SinceMs))
			for i := range count {
				terminal.State[fmt.Sprintf("rule-%04d", i)] = "firing"
			}
			template := buildAlertCandidates(prev, count)
			buf := make([]EventOccurrence, len(template))

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				copy(buf, template)
				_, _, _, err := mgr.finalizePollBatch(buf, prev, terminal, maxPollOccurrences, time.Time{})
				if err != nil {
					b.Fatal(err)
				}
			}
		})

		b.Run("change_events_"+strconv.Itoa(count), func(b *testing.B) {
			prev := benchmarkCursorState(EventChangeEventRecorded, maxStateEntries, maxSeenIDs)
			prev.LastTimestamp = time.Date(2026, 12, 20, 10, 1, 0, 0, time.UTC).Format(time.RFC3339Nano)
			terminal := cloneCursorState(prev, time.UnixMilli(prev.SinceMs))
			template := buildChangeCandidates(prev, count)
			buf := make([]EventOccurrence, len(template))

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				copy(buf, template)
				_, _, _, err := mgr.finalizePollBatch(buf, prev, terminal, maxPollOccurrences, time.Time{})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkPollAlertsEndToEnd(b *testing.B) {
	now := time.Date(2026, 12, 20, 10, 5, 0, 0, time.UTC)
	for _, count := range []int{100, 1000} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			rules := make([]map[string]any, count)
			for i := range count {
				id := fmt.Sprintf("rule-%04d", i)
				rules[i] = map[string]any{
					"alert_group_id":   "ag-1",
					"alert_group_name": "Checkout",
					"rule_id":          id,
					"rule_name":        "High error rate on " + id,
					"state":            "firing",
					"severity":         "critical",
					"last_fired_at":    now.Add(-time.Duration((count-1-i)%60) * time.Second).Unix(),
					"alerts":           []any{},
				}
			}
			body, err := json.Marshal(map[string]any{
				"timestamp":   now.Unix(),
				"window":      900,
				"alert_rules": rules,
			})
			if err != nil {
				b.Fatal(err)
			}
			cfg := testConfig("https://bench.example.test")
			client := &http.Client{Transport: staticRoundTripper{body: body}}
			mgr := NewManager(client, cfg, nil)
			mgr.SetClockForTests(func() time.Time { return now })

			prev := benchmarkCursorState(EventAlertStateChanged, maxStateEntries, maxSeenIDs)
			prev.SinceMs = now.Add(-time.Minute).UnixMilli()
			prev.Owner = hashCursorOwner(auth.ServerOwner, mgr.cursorKey)
			cursor, err := mgr.encodeOccurrenceCursor(prev)
			if err != nil {
				b.Fatal(err)
			}
			params := &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor}

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				res, err := mgr.Poll(context.Background(), params)
				if err != nil {
					b.Fatal(err)
				}
				if len(res.Events) != maxPollOccurrences {
					b.Fatalf("got %d events, want %d", len(res.Events), maxPollOccurrences)
				}
			}
		})
	}
}

func BenchmarkEncodeDecodeCursorContinuation(b *testing.B) {
	state := benchmarkCursorState(EventAlertStateChanged, maxStateEntries, maxSeenIDs)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		encoded, err := encodeCursorContinuation(state)
		if err != nil {
			b.Fatal(err)
		}
		decoded, err := decodeCursorContinuation(encoded)
		if err != nil {
			b.Fatal(err)
		}
		if len(decoded.State) != maxStateEntries {
			b.Fatalf("decoded state len = %d, want %d", len(decoded.State), maxStateEntries)
		}
	}
}

func BenchmarkValidateEventArguments(b *testing.B) {
	desc, ok := LookupDescriptor(nil, false, EventLogEmergingPattern)
	if !ok {
		b.Fatal("missing descriptor")
	}
	raw := json.RawMessage(`{"service_name":"checkout","env":"prod","min_count":5,"change_factor":2.5}`)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := ValidateEventArguments(desc, raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLookupDescriptor(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := LookupDescriptor(nil, false, EventLoopRunCompleted); !ok {
			b.Fatal("missing descriptor")
		}
	}
}

func BenchmarkCatalogFor(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if got := CatalogFor(nil, false); len(got) != 6 {
			b.Fatalf("got %d descriptors, want 6", len(got))
		}
	}
}

func BenchmarkSanitizeText(b *testing.B) {
	html100K := "<script>" + strings.Repeat("var x = 'alert'; ", 2500) + "</script>" +
		strings.Repeat("<div><b>Error</b>   connecting   to   service</div>", 1200)
	plain100K := strings.Repeat("timeout connecting to backend service on port 8080   ", 2000)
	cases := []struct {
		name string
		raw  string
	}{
		{"100KiB_html_script", html100K},
		{"100KiB_plain", plain100K},
		{"short_plain", "checkout-api high error rate"},
		{"short_html", "<b>High 5xx</b> <script>alert(1)</script> checkout"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out := sanitizeText(tc.raw, maxSanitizedTextLen)
				if len(out) == 0 {
					b.Fatal("unexpected empty sanitized output")
				}
			}
		})
	}
}

func legacyEncodeContinuation(t *testing.T, state cursorState) string {
	t.Helper()
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	w, err := flate.NewWriter(&compressed, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(compressed.Bytes())
}

func legacyDecodeContinuation(t *testing.T, raw string) cursorState {
	t.Helper()
	compressed, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		t.Fatal(err)
	}
	r := flate.NewReader(bytes.NewReader(compressed))
	defer r.Close()
	decoded, err := io.ReadAll(io.LimitReader(r, maxContinuation+1))
	if err != nil {
		t.Fatal(err)
	}
	var state cursorState
	if err := json.Unmarshal(decoded, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestCursorContinuationWireCompatAndPoolSafety(t *testing.T) {
	state := benchmarkCursorState(EventAlertStateChanged, maxStateEntries, maxSeenIDs)
	legacyEncoded := legacyEncodeContinuation(t, state)
	pooledEncoded, err := encodeCursorContinuation(state)
	if err != nil {
		t.Fatal(err)
	}
	if pooledEncoded != legacyEncoded {
		t.Fatalf("pooled continuation differs from legacy encoder (%d vs %d bytes)", len(pooledEncoded), len(legacyEncoded))
	}
	fromLegacy, err := decodeCursorContinuation(legacyEncoded)
	if err != nil {
		t.Fatal(err)
	}
	fromPooled := legacyDecodeContinuation(t, pooledEncoded)
	if !reflect.DeepEqual(fromLegacy, state) || !reflect.DeepEqual(fromPooled, state) {
		t.Fatalf("cross-decode mismatch")
	}

	special := cursorState{
		Version:        cursorVersion,
		Event:          EventLogEmergingPattern,
		Owner:          "owner-1",
		SinceMs:        123456,
		LastTimestamp:  "2026-12-20T10:00:00Z",
		LastID:         `id-"quote"\<>&`,
		Seen:           []string{"a\nb", "c\u2028d"},
		BoundarySeen:   []string{"<b>x</b>"},
		BoundaryHash:   "hash",
		BoundaryTarget: "target",
		State:          map[string]string{"b<2": "v&1", "a\"1": "ok\t!"},
		Overflow:       true,
		LowerBoundMs:   654321,
		Continuation:   "cont",
		Deferred: &deferredBatch{
			Events: []deferredOccurrence{{
				Occurrence: EventOccurrence{EventID: "evt<1>", Name: EventLogEmergingPattern, Timestamp: "2026-12-20T10:00:00Z", Data: map[string]any{"k": "v&"}},
				State:      map[string]string{"k": "v"},
			}},
			Terminal: cursorState{Version: cursorVersion, Event: EventLogEmergingPattern, SinceMs: 1},
			Capped:   true,
		},
	}
	// Every field must be set, so a field the hand-written encoder skips fails here.
	for i, field := range reflect.VisibleFields(reflect.TypeOf(special)) {
		if reflect.ValueOf(special).Field(i).IsZero() {
			t.Fatalf("special cursorState leaves %s unset; set it so the encoder parity check covers it", field.Name)
		}
	}
	wantJSON, err := json.Marshal(special)
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, bufPtr, err := marshalCursorState(special)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseRawJSONBuf(gotJSON, bufPtr)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("marshalCursorState mismatch:\n got: %s\nwant: %s", gotJSON, wantJSON)
	}

	// Oversized payload must still fail and must not poison the pooled reader.
	oversizedJSON := `{"v":1,"e":"last9.alert.state_changed","s":1,"o":"` + strings.Repeat("a", maxContinuation+16) + `"}`
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(oversizedJSON))
	_ = w.Close()
	oversized := base64.RawURLEncoding.EncodeToString(buf.Bytes())

	for _, bad := range []string{"!!!", base64.RawURLEncoding.EncodeToString([]byte("corrupt")), oversized} {
		if _, err := decodeCursorContinuation(bad); err == nil {
			t.Fatalf("expected error for bad continuation len=%d", len(bad))
		}
	}
	if _, err := decodeCursorContinuation(legacyEncoded); err != nil {
		t.Fatalf("valid continuation failed after rejected inputs: %v", err)
	}
}

func TestCatalogCacheReturnsSafeCopies(t *testing.T) {
	catalog := CatalogFor(nil, false)
	catalog[0].Delivery[0] = "mutated"
	catalog[0].DiscoveryTools[0] = "mutated"
	catalog[0].Meta["deliveryGuarantee"] = "mutated"
	catalog[0].InputSchema["type"] = "mutated"
	props := catalog[0].InputSchema["properties"].(map[string]any)
	props["injected"] = map[string]any{"type": "string"}

	fresh, ok := LookupDescriptor(nil, false, catalog[0].Name)
	if !ok {
		t.Fatal("missing descriptor after caller mutation")
	}
	if fresh.Delivery[0] == "mutated" || fresh.DiscoveryTools[0] == "mutated" ||
		fresh.Meta["deliveryGuarantee"] == "mutated" || fresh.InputSchema["type"] == "mutated" {
		t.Fatalf("cached descriptor mutated by caller: %+v", fresh)
	}
	if _, leaked := fresh.InputSchema["properties"].(map[string]any)["injected"]; leaked {
		t.Fatal("nested InputSchema mutated by caller")
	}
	// A caller passing a modified InputSchema must not hit the cached compiled schema.
	mutated := fresh
	mutated.InputSchema = cloneMap(fresh.InputSchema)
	mutated.InputSchema["required"] = []any{"state"}
	if _, err := ValidateEventArguments(mutated, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected modified InputSchema to be recompiled and reject missing required field")
	}
}

func TestSanitizeTextMatchesLegacyRegex(t *testing.T) {
	scriptRe := regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	tagRe := regexp.MustCompile(`<[^>]+>`)
	wsRe := regexp.MustCompile(`\s+`)
	legacy := func(raw string, limit int) string {
		cleaned := scriptRe.ReplaceAllString(raw, " ")
		cleaned = tagRe.ReplaceAllString(cleaned, " ")
		cleaned = wsRe.ReplaceAllString(strings.TrimSpace(cleaned), " ")
		if limit > 0 && len(cleaned) > limit {
			return cleaned[:limit] + "…"
		}
		return cleaned
	}

	cases := []string{
		"",
		"   \t\n\r  ",
		"checkout-api high latency",
		"  multiple   spaces\tand\nnewlines  ",
		"<b>High 5xx</b>",
		"a<script>alert(1)</script>b",
		"<STYLE type='text/css'>body{color:red}</style> ok",
		"<script>mismatched</style>tail",
		"<script>unclosed script body",
		"<scriptfoo>dropped</script>after",
		"a <> b",
		"a < b",
		"a < b > c",
		"a <script> <script> nested </script> rest",
		"</script>stray close",
		"<a <script>x</script> b>",
		"<b <script>x</script>",
		"a <script>x</style> b> c",
		"<ſcript>x</ſcript>after",
		"<script>x</ſtyle>after",
		"\u00a0hello\u00a0world\u00a0",
		strings.Repeat("x", 512) + "   ",
		strings.Repeat("x", 512) + "   y",
		strings.Repeat("<", 5000),
		strings.Repeat("<script>", 2000) + "tail",
		"<script>" + strings.Repeat("var x = 1; ", 5000) + "</script>" + strings.Repeat("<b>ok</b> ", 200),
		strings.Repeat("plain text word ", 5000),
	}
	for i, raw := range cases {
		for _, limit := range []int{0, 10, maxSanitizedTextLen} {
			got := sanitizeText(raw, limit)
			want := legacy(raw, limit)
			if got != want {
				t.Fatalf("case %d limit=%d: got %q, want %q", i, limit, got, want)
			}
		}
	}

	// Random markup built from the tokens the scanner branches on, so tag, block
	// and whitespace interactions the fixed cases miss are still compared.
	tokens := []string{
		"<", ">", "<>", "<b>", "</b>", "<script>", "<SCRIPT x>", "<style>", "<ſcript>",
		"</script>", "</STYLE>", "</ſtyle>", "x", "ok", " ", "  ", "\t", "\n", "\v", " ", "é",
	}
	rng := rand.New(rand.NewPCG(990, 1))
	for i := range 20000 {
		var sb strings.Builder
		for range rng.IntN(12) {
			sb.WriteString(tokens[rng.IntN(len(tokens))])
		}
		raw := sb.String()
		for _, limit := range []int{0, 3} {
			got := sanitizeText(raw, limit)
			want := legacy(raw, limit)
			if got != want {
				t.Fatalf("random case %d limit=%d %q: got %q, want %q", i, limit, raw, got, want)
			}
		}
	}
}

func TestSeenTrackerWindowAndCompaction(t *testing.T) {
	tr := newSeenTracker(nil, maxSeenIDs)
	for i := range 1000 {
		id := fmt.Sprintf("id-%04d", i)
		if !tr.add(id) {
			t.Fatalf("new id %q reported duplicate", id)
		}
		if tr.add(id) {
			t.Fatalf("duplicate id %q accepted", id)
		}
	}
	if tr.len() != maxSeenIDs {
		t.Fatalf("len = %d, want %d", tr.len(), maxSeenIDs)
	}
	got := tr.slice()
	if got[0] != "id-0600" || got[len(got)-1] != "id-0999" {
		t.Fatalf("window bounds = [%q .. %q], want [id-0600 .. id-0999]", got[0], got[len(got)-1])
	}
	if !tr.add("id-0000") {
		t.Fatal("evicted id should be accepted again")
	}
	tr.reset()
	if tr.len() != 0 {
		t.Fatalf("len after reset = %d, want 0", tr.len())
	}
}

func TestBenchmarkAdversarialInputs(t *testing.T) {
	// Ensure oversized continuation stays rejected and adversarial HTML inputs terminate fast.
	if out := sanitizeText(strings.Repeat("<script>", 10000)+"end", maxSanitizedTextLen); out != "end" {
		t.Fatalf("adversarial script output = %q, want end", out)
	}
	if out := sanitizeText(strings.Repeat("<", 20000), maxSanitizedTextLen); len(out) != maxSanitizedTextLen+len("…") {
		t.Fatalf("adversarial angle output len = %d", len(out))
	}
}
