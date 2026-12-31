package events

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/signingkeys"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

func testConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL:        baseURL,
		PrometheusReadURL: baseURL + "/prom",
		OrgSlug:           "test-org",
		ClusterID:         "cluster-1",
		Region:            "us-east-1",
		SigningKeys:       testKeys(),
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func testKeys() signingkeys.Keys {
	key := func(b byte) signingkeys.Key {
		return signingkeys.Key{Bytes: bytes.Repeat([]byte{b}, 32), Source: "configured"}
	}
	return signingkeys.Keys{Cursor: key(1), Webhook: key(2), Confirmation: key(3)}
}

func TestCatalogToolsetGatingAndList(t *testing.T) {
	logsOnly, err := toolsets.NewFilter("logs", false, "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(http.DefaultClient, models.Config{}, logsOnly.Tools)
	listed, err := mgr.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Events) != 3 || listed.Events[0].Name != EventExceptionDetected || listed.Events[1].Name != EventLogEmergingPattern || listed.Events[2].Name != EventChangelogPublished {
		t.Fatalf("logs-only events = %+v, want [exception, log_pattern, changelog]", listed.Events)
	}

	allMgr := NewManager(http.DefaultClient, models.Config{}, nil)
	allListed, err := allMgr.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(allListed.Events) != 8 {
		t.Fatalf("all events = %d, want 8", len(allListed.Events))
	}
	if _, err := allMgr.List(context.Background(), "bad-cursor"); err == nil {
		t.Fatal("expected invalid cursor error")
	}
}

func TestPollAlertsAndChangeEventsTransitions(t *testing.T) {
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/alerts/monitor"):
			state := "normal"
			lastFired := int64(0)
			if phase.Load() > 0 {
				state = "firing"
				lastFired = 1765965600
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600,
				"window":    900,
				"alert_rules": []map[string]any{{
					"alert_group_id":   "ag-1",
					"alert_group_name": "Checkout",
					"rule_id":          "rule-1",
					"rule_name":        "<b>High 5xx</b>",
					"state":            state,
					"severity":         "critical",
					"last_fired_at":    lastFired,
					"alerts":           []any{},
				}},
			})
		case strings.Contains(r.URL.Path, "/prom_query_instant") || strings.Contains(r.URL.Path, "/api/v1/query"):
			if phase.Load() == 0 {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"metric":{"event_name":"deploy","event_state":"start","service_name":"checkout","deployment_environment":"prod"},"values":[[1765965660,"1"]]}]`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Unix(1765965600, 0).UTC()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })

	boot, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}
	if len(boot.Events) != 0 || boot.Cursor == nil {
		t.Fatalf("bootstrap alerts = %+v", boot)
	}

	phase.Store(1)
	now = now.Add(time.Minute)
	next, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name:   EventAlertStateChanged,
		Cursor: boot.Cursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Events) != 1 || next.Events[0].Data["state"] != "firing" || next.Events[0].Data["rule_name"] != "High 5xx" {
		t.Fatalf("alert transition = %+v", next.Events)
	}

	phase.Store(0)
	now = time.Unix(1765965600, 0).UTC()
	chgBoot, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded})
	if err != nil {
		t.Fatal(err)
	}
	phase.Store(1)
	now = now.Add(2 * time.Minute)
	chgNext, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name:      EventChangeEventRecorded,
		Arguments: json.RawMessage(`{"service_name":"checkout","env":"prod","event_state":"start"}`),
		Cursor:    chgBoot.Cursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(chgNext.Events) != 1 || chgNext.Events[0].Data["event_name"] != "deploy" {
		t.Fatalf("change event = %+v", chgNext.Events)
	}
}

func TestPollRemainingFourEventSources(t *testing.T) {
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		bodyBytes, _ := io.ReadAll(r.Body)
		queryText := r.URL.Query().Get("query") + string(bodyBytes)
		switch {
		case strings.Contains(r.URL.Path, "/loops/loops"):
			runID := "run-1"
			status := "completed"
			if phase.Load() > 0 {
				runID = "run-2"
				status = "failed"
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":          "loop-1",
				"name":        "Error Triage",
				"enabled":     true,
				"action_mode": "auto",
				"last_run": map[string]any{
					"id":         runID,
					"status":     status,
					"started_at": "2026-12-17T10:01:00Z",
				},
			}})
		case strings.Contains(r.URL.Path, "/logs/list_indexes"):
			_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "default_logs"}})
		case strings.Contains(r.URL.Path, "/logs/api/v2/query_range/json") || strings.Contains(r.URL.Path, "/logs/query"):
			startParam := r.URL.Query().Get("start")
			var startSec float64
			if startParam != "" {
				if parsed, parseErr := json.Number(startParam).Float64(); parseErr == nil {
					startSec = parsed
				}
			} else {
				var reqBody map[string]any
				_ = json.Unmarshal(bodyBytes, &reqBody)
				startSec, _ = reqBody["start"].(float64)
			}
			if phase.Load() == 0 || int64(startSec) < 1765964820 {
				_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
				return
			}
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"severity":"ERROR"},"values":[["1765965660000000000","panic: timeout connecting to db"],["1765965661000000000","panic: timeout connecting to db"],["1765965662000000000","panic: timeout connecting to db"]]}]}}`)
		case strings.Contains(queryText, "exception_type"):
			if phase.Load() == 0 {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"metric":{"exception_type":"TimeoutError","service_name":"checkout","span_name":"POST /pay","span_kind":"SERVER","env":"prod"},"value":[1765965660,"7"]}]`)
		case strings.Contains(r.URL.Path, "/apm/") || strings.Contains(r.URL.Path, "/prom"):
			// Return empty array cleanly so service deviations / seen queries complete without failing.
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer srv.Close()

	now := time.Unix(1765965600, 0).UTC()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })

	// Exceptions
	excBoot, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventExceptionDetected})
	if err != nil {
		t.Fatal(err)
	}
	// Loops
	loopBoot, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventLoopRunCompleted})
	if err != nil {
		t.Fatal(err)
	}
	// Emerging log patterns (requires service_name)
	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventLogEmergingPattern}); err == nil {
		t.Fatal("expected missing service_name to fail schema validation")
	}
	logBoot, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name:      EventLogEmergingPattern,
		Arguments: json.RawMessage(`{"service_name":"checkout","min_count":2}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	phase.Store(1)
	now = now.Add(2 * time.Minute)

	excNext, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventExceptionDetected, Cursor: excBoot.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(excNext.Events) != 1 || excNext.Events[0].Data["exception_type"] != "TimeoutError" {
		t.Fatalf("exceptions = %+v", excNext.Events)
	}

	loopNext, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventLoopRunCompleted, Cursor: loopBoot.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(loopNext.Events) != 1 || loopNext.Events[0].Data["run_id"] != "run-2" {
		t.Fatalf("loops = %+v", loopNext.Events)
	}

	logNext, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name:      EventLogEmergingPattern,
		Arguments: json.RawMessage(`{"service_name":"checkout","min_count":2}`),
		Cursor:    logBoot.Cursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(logNext.Events) != 1 || logNext.Events[0].Data["change"] != "new" {
		t.Fatalf("log patterns = %+v", logNext.Events)
	}
}

func TestPollCursorValidationAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"timestamp":1765965600,"window":900,"alert_rules":[]}`)
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: "last9.unknown"}); err == nil {
		t.Fatal("expected unknown event error")
	} else {
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeNotFound {
			t.Fatalf("code = %v, want %d", err, CodeNotFound)
		}
	}

	badCursor := "not-a-signed-cursor"
	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &badCursor}); err == nil {
		t.Fatal("expected invalid cursor error")
	} else {
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
			t.Fatalf("code = %v, want %d", err, CodeInvalidParams)
		}
	}

	oldCursor, err := encodeCursor(cursorState{
		Version: cursorVersion,
		Event:   EventAlertStateChanged,
		SinceMs: time.Now().Add(-48 * time.Hour).UnixMilli(),
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	res, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &oldCursor})
	if err != nil {
		t.Fatalf("expired signed cursor returned unexpected error: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("expected truncated=true for expired cursor, got %+v", res)
	}
}

func TestPollServiceDeviationsAlignsQueryWindowToMinute(t *testing.T) {
	now := time.Date(2026, 12, 20, 19, 8, 37, 456000000, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), now.Format(time.RFC3339Nano)) {
			t.Errorf("service deviation request contains unaligned time %s: %s", now.Format(time.RFC3339Nano), body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventServiceDeviation}); err != nil {
		t.Fatal(err)
	}
}

func TestPollServiceDeviationsAcceptsAdvertisedMaxServicesRange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()

	var schemaMax float64
	for _, descriptor := range fullCatalog() {
		if descriptor.Name == EventServiceDeviation {
			properties := descriptor.InputSchema["properties"].(map[string]any)
			schemaMax = float64(properties["max_services"].(map[string]any)["maximum"].(int))
		}
	}
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	poll := func(maxServices float64) error {
		_, err := mgr.Poll(context.Background(), &PollEventsParams{
			Name:      EventServiceDeviation,
			Arguments: json.RawMessage(fmt.Sprintf(`{"max_services":%v}`, maxServices)),
		})
		return err
	}

	for _, maxServices := range []float64{1, schemaMax} {
		if err := poll(maxServices); err != nil {
			t.Errorf("max_services=%v within advertised maximum %v: %v", maxServices, schemaMax, err)
		}
	}
	var rpcErr *jsonrpc.Error
	if err := poll(schemaMax + 1); !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
		t.Errorf("max_services=%v above advertised maximum: err = %v, want code %d", schemaMax+1, err, CodeInvalidParams)
	}
}

func TestServiceDeviationOccurrencesEmitStateTransitions(t *testing.T) {
	now := time.Date(2026, 12, 20, 19, 8, 0, 0, time.UTC)
	entry := apm.LeaderboardEntry{
		ServiceName:    "checkout",
		Env:            "prod",
		SignalCategory: "reliability",
		Comparison: apm.SignalComparison{
			Classification: "regression",
			Direction:      "increased",
			Current:        apm.WindowSummary{Value: 2.4},
			Baseline:       apm.WindowSummary{Value: 1.4},
		},
	}
	previous := cursorState{State: map[string]string{"checkout|prod|reliability": "regression"}}
	next := cloneCursorState(previous, now)

	events := serviceDeviationOccurrences(serviceDeviationTransitionInput{
		entries:  []apm.LeaderboardEntry{entry},
		previous: previous,
		next:     next,
		now:      now,
	})
	if len(events) != 0 {
		t.Fatalf("ongoing regression emitted %d events, want none", len(events))
	}

	entry.Comparison.Classification = "improvement"
	entry.Comparison.Direction = "decreased"
	events = serviceDeviationOccurrences(serviceDeviationTransitionInput{
		entries:  []apm.LeaderboardEntry{entry},
		previous: previous,
		next:     next,
		now:      now.Add(time.Minute),
	})
	if len(events) != 0 {
		t.Fatalf("improvement emitted %d events, want none", len(events))
	}
	if got := next.State["checkout|prod|reliability"]; got != "improvement" {
		t.Fatalf("state after improvement = %q, want improvement", got)
	}

	previous = next
	next = cloneCursorState(previous, now.Add(2*time.Minute))
	entry.Comparison.Classification = "regression"
	entry.Comparison.Direction = "increased"
	events = serviceDeviationOccurrences(serviceDeviationTransitionInput{
		entries:  []apm.LeaderboardEntry{entry},
		previous: previous,
		next:     next,
		now:      now.Add(2 * time.Minute),
	})
	if len(events) != 1 {
		t.Fatalf("new regression emitted %d events, want one", len(events))
	}
}

func TestPollDoesNotCoalesceDifferentCallers(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-release
		name := strings.TrimPrefix(r.Header.Get("X-LAST9-API-TOKEN"), "Bearer ")
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
			{"rule_id": name, "rule_name": name, "state": "firing", "alerts": []any{}},
		}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	results := make(chan *PollEventsResult, 2)
	for _, token := range []string{"user-a", "user-b"} {
		go func(token string) {
			ctx := auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), token), token)
			result, err := mgr.Poll(ctx, &PollEventsParams{Name: EventAlertStateChanged})
			if err != nil {
				t.Errorf("Poll(%s): %v", token, err)
				return
			}
			results <- result
		}(token)
	}
	<-started
	select {
	case <-started:
	case <-time.After(100 * time.Millisecond):
		close(release)
		t.Fatal("different callers were coalesced")
	}
	close(release)
	first, second := <-results, <-results
	if first.Cursor == nil || second.Cursor == nil || *first.Cursor == *second.Cursor {
		t.Fatal("different callers received the same bootstrap cursor")
	}
}

func TestInvestigationCompletedDescriptorIsWebhookOnly(t *testing.T) {
	alerts, err := toolsets.Parse("alerts")
	if err != nil {
		t.Fatal(err)
	}
	logs, err := toolsets.Parse("logs")
	if err != nil {
		t.Fatal(err)
	}
	descriptor, ok := LookupDescriptor(alerts, false, EventInvestigationCompleted)
	if !ok {
		t.Fatal("alerts toolset does not offer last9.investigation.completed")
	}
	if !slices.Equal(descriptor.Delivery, []string{DeliveryModeWebhook}) {
		t.Fatalf("delivery = %v, want [webhook]", descriptor.Delivery)
	}
	bootstrap, _ := descriptor.Meta["bootstrapBehavior"].(string)
	if strings.Contains(bootstrap, "events/poll without a cursor") || strings.Contains(bootstrap, changelogPageURL) {
		t.Fatalf("bootstrapBehavior = %q, want webhook-only guidance", bootstrap)
	}
	// The descriptor is served to every client from events/list, so it must use
	// public product names only.
	served, err := json.Marshal(descriptor)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(served)), "supervisor") {
		t.Fatalf("served descriptor names an internal codename: %s", served)
	}
	if _, ok := LookupDescriptor(logs, false, EventInvestigationCompleted); ok {
		t.Fatal("logs toolset offers last9.investigation.completed")
	}
	if _, ok := LookupDescriptor(alerts, true, EventInvestigationCompleted); ok {
		t.Fatal("read-only server offers a webhook-only event it cannot subscribe to")
	}
}

func TestPollDoesNotCoalesceDifferentSinceWindows(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []any{}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	now := time.Now().UTC()
	done := make(chan struct{}, 2)
	for _, ago := range []time.Duration{10 * time.Minute, 20 * time.Minute} {
		go func(since string) {
			defer func() { done <- struct{}{} }()
			if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Since: since}); err != nil {
				t.Errorf("Poll(since=%s): %v", since, err)
			}
		}(now.Add(-ago).Format(time.RFC3339))
	}
	<-started
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("polls with different since windows were coalesced")
	}
	close(release)
	<-done
	<-done
}

func TestPollRebaselinesOverflowedAlertState(t *testing.T) {
	for _, count := range []int{maxStateEntries, maxStateEntries + 1} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			rules := make([]map[string]any, count)
			for i := range rules {
				id := strconv.Itoa(i)
				rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
			}))
			defer upstream.Close()

			mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
			initial, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
			if err != nil {
				t.Fatal(err)
			}
			next, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: initial.Cursor})
			if err != nil {
				t.Fatal(err)
			}
			if len(next.Events) != 0 {
				t.Fatalf("unchanged rules emitted %d events", len(next.Events))
			}
			if next.Truncated != (count > maxStateEntries) {
				t.Fatalf("truncated = %v, want %v", next.Truncated, count > maxStateEntries)
			}
		})
	}
}

func TestPollOverflowStillReportsTrackedTransitions(t *testing.T) {
	mgr, cursor := overflowAlertManager(t)
	result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != 1 || result.Events[0].Data["rule_id"] != "rule-000" {
		t.Fatalf("events = %+v, want tracked rule-000 transition", result.Events)
	}
	if !result.Truncated {
		t.Fatal("truncated = false, want true")
	}
}

func TestPollCapsOccurrencesAndAdvancesAlertStatePerCursor(t *testing.T) {
	const pollCap = 100
	rules := make([]map[string]any, pollCap+1)
	state := make(map[string]string, len(rules))
	for i := range rules {
		id := fmt.Sprintf("rule-%03d", i)
		state[id] = "normal"
		rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != pollCap {
		t.Fatalf("events = %d, want %d", len(result.Events), pollCap)
	}
	delivered := map[string]bool{}
	for i, event := range result.Events {
		delivered[event.Data["rule_id"].(string)] = true
		progress, _, err := mgr.decodeCursor(*event.Cursor, EventAlertStateChanged, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for j := range rules {
			want := "normal"
			if delivered[fmt.Sprintf("rule-%03d", j)] {
				want = "firing"
			}
			if got := progress.State[fmt.Sprintf("rule-%03d", j)]; got != want {
				t.Fatalf("event %d state[%d] = %q, want %q", i, j, got, want)
			}
		}
	}
}

func TestPollCapResultCursorDoesNotSkipUndeliveredOccurrence(t *testing.T) {
	const pollCap = 100
	rules := make([]map[string]any, pollCap+1)
	state := make(map[string]string, len(rules))
	for i := range rules {
		id := fmt.Sprintf("rule-%03d", i)
		state[id] = "normal"
		rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	first, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	second, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: first.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 1 {
		t.Fatalf("resumed events = %d, want 1", len(second.Events))
	}
	third, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: second.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(third.Events) != 0 {
		t.Fatalf("events after complete resume = %d, want 0", len(third.Events))
	}

	t.Run("push", func(t *testing.T) {
		mgr.SetStreamTimingForTests(1, 1000)
		// The sender cancels once every event arrives; the timeout is only a backstop for -race.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		sender := &recordingSender{}
		canceling := &cancelAfterEventsSender{sender: sender, cancel: cancel, count: len(rules)}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: &cursor}, canceling); err != nil {
			t.Fatal(err)
		}
		pushed := 0
		for _, method := range sender.snapshot() {
			if method == NotifyEvent {
				pushed++
			}
		}
		if pushed != len(rules) {
			t.Fatalf("pushed events = %d, want %d", pushed, len(rules))
		}
	})

	t.Run("webhook", func(t *testing.T) {
		store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
			ID: "sub", EventName: EventAlertStateChanged, Cursor: cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
		}}
		mgr.SetSubscriptionStoreForTests(store)
		for range 2 {
			if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if store.deliveries != len(rules) {
			t.Fatalf("webhook deliveries = %d, want %d", store.deliveries, len(rules))
		}
	})
}

func TestPollCapResumesBeyondSeenIDCapacity(t *testing.T) {
	const eventCount = maxSeenIDs + maxPollOccurrences + 1
	newManager := func(t *testing.T) (*Manager, string) {
		t.Helper()
		start := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
		series := make([]map[string]any, eventCount)
		for i := range series {
			series[i] = map[string]any{
				"metric": map[string]any{
					"event_name": fmt.Sprintf("deploy-%03d", i), "event_state": "start", "service_name": "checkout",
				},
				"values": [][]any{{float64(start.Unix()), "1"}},
			}
		}
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(series)
		}))
		t.Cleanup(upstream.Close)

		mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
		mgr.SetClockForTests(func() time.Time { return start.Add(time.Hour) })
		cursor, err := encodeCursor(cursorState{
			Event: EventChangeEventRecorded, SinceMs: start.Add(-time.Second).UnixMilli(), State: map[string]string{},
		}, mgr.cursorKey)
		if err != nil {
			t.Fatal(err)
		}
		return mgr, cursor
	}

	t.Run("poll", func(t *testing.T) {
		mgr, cursor := newManager(t)
		seen := map[string]bool{}
		for poll := range 11 {
			result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor})
			if err != nil {
				t.Fatal(err)
			}
			if poll == 0 {
				body, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				if len(body) > 256*1024 {
					t.Fatalf("serialized first poll = %d bytes, want at most 256 KiB", len(body))
				}
			}
			cursor = *result.Cursor
			for _, event := range result.Events {
				seen[event.EventID] = true
			}
		}
		if len(seen) != eventCount {
			t.Fatalf("unique events = %d, want %d", len(seen), eventCount)
		}
	})

	t.Run("push", func(t *testing.T) {
		mgr, cursor := newManager(t)
		mgr.SetStreamTimingForTests(1, 1000)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		sender := &recordingSender{}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor}, &cancelAfterEventsSender{
			sender: sender, cancel: cancel, count: eventCount,
		}); err != nil {
			t.Fatal(err)
		}
		pushed := 0
		for _, method := range sender.snapshot() {
			if method == NotifyEvent {
				pushed++
			}
		}
		if pushed != eventCount {
			t.Fatalf("unique pushed events = %d, want %d", pushed, eventCount)
		}
	})

	t.Run("webhook", func(t *testing.T) {
		mgr, cursor := newManager(t)
		store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
			ID: "sub", EventName: EventChangeEventRecorded, Cursor: cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
		}}
		mgr.SetSubscriptionStoreForTests(store)
		for range 11 {
			if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if store.deliveries != eventCount {
			t.Fatalf("webhook deliveries = %d, want %d", store.deliveries, eventCount)
		}
	})
}

func TestOlderStateTransitionsReachEveryDeliveryMode(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		eventName string
		state     map[string]string
		response  any
	}{
		{
			name:      "alert",
			eventName: EventAlertStateChanged,
			state:     map[string]string{"rule-1": "normal"},
			response: map[string]any{
				"timestamp": now.Unix(), "window": 900,
				"alert_rules": []map[string]any{{
					"rule_id": "rule-1", "rule_name": "High latency", "state": "firing",
					"last_fired_at": now.Add(-time.Hour).Unix(), "alerts": []any{},
				}},
			},
		},
		{
			name:      "loop",
			eventName: EventLoopRunCompleted,
			state:     map[string]string{"loop-1": "run-old:completed"},
			response: []map[string]any{{
				"id": "loop-1", "name": "Triage", "enabled": true,
				"last_run": map[string]any{
					"id": "run-new", "status": "completed", "started_at": now.Add(-time.Hour).Format(time.RFC3339),
				},
			}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			newManager := func(t *testing.T) (*Manager, string) {
				t.Helper()
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_ = json.NewEncoder(w).Encode(tc.response)
				}))
				t.Cleanup(upstream.Close)
				mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
				mgr.SetClockForTests(func() time.Time { return now })
				cursor, err := encodeCursor(cursorState{
					Event: tc.eventName, SinceMs: now.Add(-time.Minute).UnixMilli(), State: tc.state,
					LastTimestamp: now.Format(time.RFC3339), LastID: "later-event",
				}, mgr.cursorKey)
				if err != nil {
					t.Fatal(err)
				}
				return mgr, cursor
			}

			t.Run("poll", func(t *testing.T) {
				mgr, cursor := newManager(t)
				result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: tc.eventName, Cursor: &cursor})
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Events) != 1 {
					t.Fatalf("events = %d, want 1", len(result.Events))
				}
			})

			t.Run("push", func(t *testing.T) {
				mgr, cursor := newManager(t)
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				sender := &cancelingSender{cancel: cancel}
				if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: tc.eventName, Cursor: &cursor}, sender); err != nil {
					t.Fatal(err)
				}
				if len(sender.events) != 1 {
					t.Fatalf("pushed events = %d, want 1", len(sender.events))
				}
			})

			t.Run("webhook", func(t *testing.T) {
				mgr, cursor := newManager(t)
				store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
					ID: "sub", EventName: tc.eventName, Cursor: cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
				}}
				mgr.SetSubscriptionStoreForTests(store)
				if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
					t.Fatal(err)
				}
				if store.deliveries != 1 {
					t.Fatalf("webhook deliveries = %d, want 1", store.deliveries)
				}
			})
		})
	}
}

func TestPollLoopRunsCarriesThrottledAndSkipReason(t *testing.T) {
	now := time.Unix(1765965600, 0).UTC()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[{"id":"loop-1","name":"Triage","enabled":true,"lastRun":{"id":"run-new","status":"completed","startedAt":"2025-12-17T09:00:00Z","throttled":true,"skipped":true,"skipReason":"Throttled — \"checkout\" already ran inside the last 15 minutes."}}]`)
	}))
	defer upstream.Close()
	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	cursor, err := encodeCursor(cursorState{
		Event: EventLoopRunCompleted, SinceMs: now.Add(-time.Minute).UnixMilli(),
		State: map[string]string{"loop-1": "run-old:completed"},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventLoopRunCompleted, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != 1 {
		t.Fatalf("events = %d, want 1", len(result.Events))
	}
	data := result.Events[0].Data
	if data["run_status"] != "completed" || data["throttled"] != true || data["skipped"] != true {
		t.Fatalf("loop run data = %+v, want completed, throttled and skipped", data)
	}
	if reason, _ := data["skip_reason"].(string); !strings.Contains(reason, "already ran inside the last 15 minutes") {
		t.Fatalf("skip_reason = %q", data["skip_reason"])
	}
}

func TestChangeEventContinuationKeepsLateVisibleSampleAtExactTimestamp(t *testing.T) {
	baseTime := time.Date(2026, 12, 20, 10, 0, 1, 0, time.UTC)
	lateTime := baseTime
	decodedBaseTime := time.UnixMilli(int64(float64(baseTime.UnixMilli()) / 1000 * 1000)).UTC()
	decodedLateTime := time.UnixMilli(int64(float64(lateTime.UnixMilli()) / 1000 * 1000)).UTC()
	baseName := "baseline"
	baseID := deterministicID("chg", baseName, "start", "checkout", "prod", decodedBaseTime.Format(time.RFC3339Nano))
	lateNames := map[string]string{}
	for i := 0; len(lateNames) < 2; i++ {
		name := fmt.Sprintf("delayed-%d", i)
		id := deterministicID("chg", name, "start", "checkout", "prod", decodedLateTime.Format(time.RFC3339Nano))
		if id < baseID {
			lateNames["id_before"] = name
		} else if id > baseID {
			lateNames["id_after"] = name
		}
	}

	for order, lateName := range lateNames {
		t.Run(order, func(t *testing.T) {
			for _, mode := range []string{"poll", "push", "webhook"} {
				t.Run(mode, func(t *testing.T) {
					var phase atomic.Int32
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						values := []map[string]any{{
							"metric": map[string]any{"event_name": baseName, "event_state": "start", "service_name": "checkout", "deployment_environment": "prod"},
							"values": [][]any{{float64(baseTime.UnixMilli()) / 1000, "1"}},
						}}
						if phase.Load() > 0 {
							values = append(values, map[string]any{
								"metric": map[string]any{"event_name": lateName, "event_state": "start", "service_name": "checkout", "deployment_environment": "prod"},
								"values": [][]any{{float64(lateTime.UnixMilli()) / 1000, "1"}},
							})
						}
						_ = json.NewEncoder(w).Encode(values)
					}))
					defer upstream.Close()

					now := baseTime
					mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
					mgr.SetClockForTests(func() time.Time { return now })
					initial, err := encodeCursor(cursorState{
						Event: EventChangeEventRecorded, SinceMs: baseTime.Add(-time.Second).UnixMilli(), State: map[string]string{},
					}, mgr.cursorKey)
					if err != nil {
						t.Fatal(err)
					}
					first, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &initial})
					if err != nil {
						t.Fatal(err)
					}
					if len(first.Events) != 1 {
						t.Fatalf("initial events = %d, want 1", len(first.Events))
					}

					phase.Store(1)
					now = lateTime
					switch mode {
					case "poll":
						result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: first.Cursor})
						if err != nil {
							t.Fatal(err)
						}
						if len(result.Events) != 1 || result.Events[0].Data["event_name"] != lateName {
							t.Fatalf("delayed events = %+v, want %q", result.Events, lateName)
						}
					case "push":
						ctx, cancel := context.WithTimeout(context.Background(), time.Second)
						sender := &cancelingSender{cancel: cancel}
						if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventChangeEventRecorded, Cursor: first.Cursor}, sender); err != nil {
							t.Fatal(err)
						}
						if len(sender.events) != 1 || sender.events[0].Data["event_name"] != lateName {
							t.Fatalf("delayed pushed events = %+v, want %q", sender.events, lateName)
						}
					case "webhook":
						store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
							ID: "sub", EventName: EventChangeEventRecorded, Cursor: *first.Cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
						}}
						mgr.SetSubscriptionStoreForTests(store)
						if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
							t.Fatal(err)
						}
						if store.deliveries != 1 {
							t.Fatalf("delayed webhook deliveries = %d, want 1", store.deliveries)
						}
					}
				})
			}
		})
	}
}

func overflowAlertManager(t *testing.T) (*Manager, string) {
	t.Helper()
	rules := make([]map[string]any, maxStateEntries+1)
	state := make(map[string]string, maxStateEntries)
	for i := range rules {
		id := fmt.Sprintf("rule-%03d", i)
		ruleState := "normal"
		if i == 0 {
			ruleState = "firing"
		} else if i < maxStateEntries {
			state[id] = "normal"
		}
		rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": ruleState, "alerts": []any{}}
	}
	state["rule-000"] = "normal"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	t.Cleanup(upstream.Close)

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	cursor, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state, Overflow: true,
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	return mgr, cursor
}

func TestCursorRejectsTamperedState(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	cursor, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: time.Now().UnixMilli(),
		State: map[string]string{"rule": "normal"},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(cursor, ".")
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	var state cursorState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	state.State["rule"] = "firing"
	raw, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	tampered := base64.RawURLEncoding.EncodeToString(raw) + "." + parts[1]
	if _, _, err := decodeCursor(tampered, EventAlertStateChanged, time.Now(), mgr.cursorKey); err == nil {
		t.Fatal("tampered cursor was accepted")
	}
}

func TestCursorKeyIsStableAcrossManagers(t *testing.T) {
	first := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys(), RefreshToken: "first"}, nil)
	second := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys(), RefreshToken: "second"}, nil)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().UnixMilli()}, first.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := decodeCursor(cursor, EventAlertStateChanged, time.Now(), second.cursorKey); err != nil {
		t.Fatalf("second manager rejected cursor: %v", err)
	}
}

func TestCursorRejectedWithDifferentKey(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys(), RefreshToken: "token"}, nil)
	previousRelease := sha256.Sum256([]byte("last9-mcp-events-cursor\x00token"))
	for _, tc := range []struct {
		name string
		key  []byte
	}{
		{name: "another configured key", key: bytes.Repeat([]byte{9}, 32)},
		{name: "key derived from the refresh token", key: previousRelease[:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().UnixMilli()}, tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := mgr.decodeCursor(cursor, EventAlertStateChanged, time.Now()); err == nil || !strings.Contains(err.Error(), "invalid event cursor") {
				t.Fatalf("decodeCursor() error = %v, want invalid event cursor", err)
			}
		})
	}
}

func TestWebhookSealUsesWebhookKey(t *testing.T) {
	const callbackURL = "https://subscriber.example/hook"
	sealer := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	sub := SubscriptionRecord{
		CallbackURL:          callbackURL,
		AuthorizationContext: sealedTestToken(t, sealer, "subscriber-token", callbackURL),
	}
	open := func(keys signingkeys.Keys) (context.Context, error) {
		return NewManager(http.DefaultClient, models.Config{SigningKeys: keys}, nil).subscriptionContext(context.Background(), sub)
	}

	t.Run("same webhook key and different cursor key", func(t *testing.T) {
		keys := testKeys()
		keys.Cursor.Bytes = bytes.Repeat([]byte{9}, 32)
		ctx, err := open(keys)
		if err != nil {
			t.Fatal(err)
		}
		if token, _ := auth.RequestTokenFromContext(ctx); token != "subscriber-token" {
			t.Fatalf("request token = %q, want subscriber-token", token)
		}
	})
	t.Run("different webhook key and same cursor key", func(t *testing.T) {
		keys := testKeys()
		keys.Webhook.Bytes = bytes.Repeat([]byte{9}, 32)
		if _, err := open(keys); err == nil || !strings.Contains(err.Error(), "invalid subscription authorization context") {
			t.Fatalf("subscriptionContext() error = %v, want invalid subscription authorization context", err)
		}
	})
}

type recordingSender struct {
	mu     sync.Mutex
	events []string
	params []any
}

type cancelingSender struct {
	cancel context.CancelFunc
	events []EventOccurrence
}

type cancelOnActiveSender struct {
	cancel context.CancelFunc
	active ActiveNotificationParams
}

func (s *cancelOnActiveSender) SendNotification(_ context.Context, method string, params any) error {
	if method == NotifyActive {
		s.active = params.(ActiveNotificationParams)
		s.cancel()
	}
	return nil
}

func (s *cancelingSender) SendNotification(_ context.Context, method string, params any) error {
	if method == NotifyEvent {
		s.events = append(s.events, params.(EventOccurrence))
		s.cancel()
	}
	return nil
}

func (r *recordingSender) SendNotification(_ context.Context, method string, params any) error {
	r.mu.Lock()
	r.events = append(r.events, method)
	r.params = append(r.params, params)
	r.mu.Unlock()
	return nil
}

func TestRunStreamPublishesResumeStateAndPerEventCursors(t *testing.T) {
	var phase atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state := "normal"
		if phase.Load() > 0 {
			state = "firing"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900,
			"alert_rules": []map[string]any{
				{"rule_id": "rule-1", "rule_name": "one", "state": state, "alerts": []any{}},
				{"rule_id": "rule-2", "rule_name": "two", "state": state, "alerts": []any{}},
			},
		})
	}))
	defer srv.Close()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetStreamTimingForTests(1, 1234)
	bootstrap, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}
	phase.Store(1)
	cursor := *bootstrap.Cursor
	ctx, cancel := context.WithCancel(context.Background())
	sender := &recordingSender{}
	senderCancel := &cancelAfterEventsSender{sender: sender, cancel: cancel, count: 2}

	if _, err := RunStream(ctx, mgr, &StreamEventsParams{
		Name: EventAlertStateChanged, Cursor: &cursor, HeartbeatMs: 1234,
	}, senderCancel); err != nil {
		t.Fatal(err)
	}

	sender.mu.Lock()
	defer sender.mu.Unlock()
	active := sender.params[0].(ActiveNotificationParams)
	if active.Cursor == nil || *active.Cursor != cursor || active.Truncated || active.HeartbeatMs != 1234 {
		t.Fatalf("active = %+v, want starting cursor %q, truncated=false, heartbeatMs=1234", active, cursor)
	}
	first := sender.params[1].(EventOccurrence)
	second := sender.params[2].(EventOccurrence)
	if first.Cursor == nil || second.Cursor == nil || *first.Cursor == *second.Cursor {
		t.Fatalf("event cursors = %v, %v, want distinct per-event cursors", first.Cursor, second.Cursor)
	}
}

func TestRunStreamDrainsFullBatchesWithoutWaiting(t *testing.T) {
	start := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	series := make([]map[string]any, maxPollOccurrences+1)
	for i := range series {
		series[i] = map[string]any{
			"metric": map[string]any{
				"event_name": fmt.Sprintf("deploy-%03d", i), "event_state": "start", "service_name": "checkout", "env": "prod",
			},
			"values": [][]any{{float64(start.Add(time.Duration(i) * time.Second).Unix()), "1"}},
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(series)
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	mgr.SetClockForTests(func() time.Time { return start.Add(time.Hour) })
	// A poll interval far beyond the test deadline: only an immediate drain delivers the last event.
	mgr.SetStreamTimingForTests(60_000, 60_000)
	cursor, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, SinceMs: start.Add(-time.Second).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	deadline, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	sender := &recordingSender{}
	if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor},
		&cancelAfterEventsSender{sender: sender, cancel: cancel, count: len(series)}); err != nil {
		t.Fatal(err)
	}

	if deadline.Err() != nil {
		events := 0
		for _, method := range sender.snapshot() {
			if method == NotifyEvent {
				events++
			}
		}
		t.Fatalf("stream delivered %d of %d events before the deadline; a hasMore batch must be drained without waiting for the poll interval", events, len(series))
	}
}

func TestRunStreamNeverDeliversEventsSkippedByMaxAge(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		maxAgeMs int64
		want     []string
	}{
		{name: "unbounded", want: []string{"old", "fresh"}},
		{name: "bounded", maxAgeMs: (5 * time.Minute).Milliseconds(), want: []string{"fresh"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
					"alert_rules": []map[string]any{
						{"rule_id": "old", "state": "firing", "last_fired_at": now.Add(-10 * time.Minute).Unix()},
						{"rule_id": "fresh", "state": "firing", "last_fired_at": now.Add(-time.Minute).Unix()},
					}})
			}))
			defer srv.Close()
			mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
			mgr.SetClockForTests(func() time.Time { return now })
			mgr.SetStreamTimingForTests(1, 1)
			cursor, err := encodeCursor(cursorState{
				Event: EventAlertStateChanged, SinceMs: now.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
			}, mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}

			// Later polls run every millisecond; a skipped event that reappeared would deliver "old" well before the deadline.
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			sender := &recordingSender{}
			if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: &cursor, MaxAgeMs: tc.maxAgeMs},
				&cancelAfterEventsSender{sender: sender, cancel: cancel, count: 2}); err != nil {
				t.Fatal(err)
			}
			var got []string
			sender.mu.Lock()
			for i, method := range sender.events {
				if method == NotifyEvent {
					got = append(got, sender.params[i].(EventOccurrence).Data["rule_id"].(string))
				}
			}
			sender.mu.Unlock()
			if !slices.Equal(got, tc.want) {
				t.Fatalf("delivered %v, want %v", got, tc.want)
			}
		})
	}
}

// maxAgeMs bounds replay from a cursor; a stream that starts from now (no
// cursor, or an expired one) must not drop live transitions of old rules.
func TestRunStreamWithoutReplayIgnoresMaxAge(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	bound := (5 * time.Minute).Milliseconds()
	noCursor := func(*Manager) *string { return nil }
	expiredCursor := func(mgr *Manager) *string {
		expired, err := encodeCursor(cursorState{
			Event: EventAlertStateChanged, SinceMs: now.Add(-cursorRetention - time.Minute).UnixMilli(), State: map[string]string{},
		}, mgr.cursorKey)
		if err != nil {
			t.Fatal(err)
		}
		return &expired
	}
	for _, tc := range []struct {
		name     string
		cursor   func(*Manager) *string
		maxAgeMs int64
	}{
		{name: "no cursor unbounded", cursor: noCursor},
		{name: "no cursor bounded", cursor: noCursor, maxAgeMs: bound},
		{name: "expired cursor bounded", cursor: expiredCursor, maxAgeMs: bound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				state := "firing"
				if calls.Add(1) > 1 {
					state = "normal"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
					"alert_rules": []map[string]any{{"rule_id": "a", "state": state, "last_fired_at": now.Add(-10 * time.Minute).Unix()}},
				})
			}))
			defer srv.Close()
			mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
			mgr.SetClockForTests(func() time.Time { return now })
			mgr.SetStreamTimingForTests(1, 1)

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			sender := &recordingSender{}
			if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: tc.cursor(mgr), MaxAgeMs: tc.maxAgeMs},
				&cancelAfterEventsSender{sender: sender, cancel: cancel, count: 1}); err != nil {
				t.Fatal(err)
			}
			if calls.Load() < 2 {
				t.Fatal("fixture never observed the transition")
			}
			var got []string
			sender.mu.Lock()
			for i, method := range sender.events {
				if method == NotifyEvent {
					got = append(got, sender.params[i].(EventOccurrence).Data["state"].(string))
				}
			}
			sender.mu.Unlock()
			if !slices.Equal(got, []string{"normal"}) {
				t.Fatalf("delivered %v, want [normal]", got)
			}
		})
	}
}

// maxAgeMs bounds the replay a resumed stream starts with; transitions it
// observes afterwards are live, even when they carry an old upstream timestamp.
func TestRunStreamWithReplayKeepsLiveTransitions(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		// firingCalls is how many upstream calls see the rule firing before it recovers.
		firingCalls int32
		cursor      func(*Manager) *string
	}{
		{name: "recent cursor", firingCalls: 2, cursor: func(mgr *Manager) *string {
			seed, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
			if err != nil {
				t.Fatal(err)
			}
			return seed.Cursor
		}},
		{name: "cursor past the floor", firingCalls: 1, cursor: func(mgr *Manager) *string {
			stale, err := encodeCursor(cursorState{
				Event: EventAlertStateChanged, SinceMs: now.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
			}, mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}
			return &stale
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				state := "firing"
				if calls.Add(1) > tc.firingCalls {
					state = "normal"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
					"alert_rules": []map[string]any{{"rule_id": "a", "state": state, "last_fired_at": now.Add(-10 * time.Minute).Unix()}},
				})
			}))
			defer srv.Close()
			mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
			mgr.SetClockForTests(func() time.Time { return now })
			mgr.SetStreamTimingForTests(1, 1)
			cursor := tc.cursor(mgr)

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			sender := &recordingSender{}
			if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: cursor, MaxAgeMs: (5 * time.Minute).Milliseconds()},
				&cancelAfterEventsSender{sender: sender, cancel: cancel, count: 1}); err != nil {
				t.Fatal(err)
			}
			if calls.Load() <= tc.firingCalls {
				t.Fatal("fixture never observed the transition")
			}
			var got []string
			sender.mu.Lock()
			for i, method := range sender.events {
				if method == NotifyEvent {
					got = append(got, sender.params[i].(EventOccurrence).Data["state"].(string))
				}
			}
			sender.mu.Unlock()
			if !slices.Equal(got, []string{"normal"}) {
				t.Fatalf("delivered %v, want [normal]", got)
			}
		})
	}
}

func TestRunStreamPublishesAcceptedStartCursor(t *testing.T) {
	now := time.Unix(1765965600, 0).UTC()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": now.Unix(), "window": 900, "alert_rules": []any{},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	valid, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: now.Add(-time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: now.Add(-cursorRetention - time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	empty := ""

	for _, tc := range []struct {
		name           string
		cursor         *string
		preserveCursor bool
	}{
		{name: "missing"},
		{name: "empty", cursor: &empty},
		{name: "valid", cursor: &valid, preserveCursor: true},
		{name: "expired", cursor: &expired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expected, err := mgr.Poll(context.Background(), &PollEventsParams{
				Name: EventAlertStateChanged, Cursor: tc.cursor,
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			sender := &cancelOnActiveSender{cancel: cancel}
			if _, err := RunStream(ctx, mgr, &StreamEventsParams{
				Name: EventAlertStateChanged, Cursor: tc.cursor,
			}, sender); err != nil {
				t.Fatal(err)
			}
			want := expected.Cursor
			if tc.preserveCursor {
				want = tc.cursor
			}
			if sender.active.Cursor == nil || want == nil || *sender.active.Cursor != *want {
				t.Fatalf("active cursor = %v, want accepted cursor %v", sender.active.Cursor, want)
			}
			if sender.active.Truncated != expected.Truncated {
				t.Fatalf("active truncated = %v, want %v", sender.active.Truncated, expected.Truncated)
			}
		})
	}
}

type cancelAfterEventsSender struct {
	sender *recordingSender
	cancel context.CancelFunc
	count  int
}

func (s *cancelAfterEventsSender) SendNotification(ctx context.Context, method string, params any) error {
	if err := s.sender.SendNotification(ctx, method, params); err != nil {
		return err
	}
	if method == NotifyEvent {
		s.count--
		if s.count == 0 {
			s.cancel()
		}
	}
	return nil
}

func (r *recordingSender) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

func TestOverflowTransitionReachesPushAndWebhookDelivery(t *testing.T) {
	t.Run("push", func(t *testing.T) {
		mgr, cursor := overflowAlertManager(t)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		sender := &cancelingSender{cancel: cancel}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: &cursor}, sender); err != nil {
			t.Fatal(err)
		}
		if len(sender.events) != 1 || sender.events[0].Data["rule_id"] != "rule-000" {
			t.Fatalf("events = %+v, want tracked rule-000 transition", sender.events)
		}
	})

	t.Run("webhook", func(t *testing.T) {
		mgr, cursor := overflowAlertManager(t)
		store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
			ID: "sub", EventName: EventAlertStateChanged, Cursor: cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
		}}
		mgr.SetSubscriptionStoreForTests(store)
		if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if store.deliveries != 1 {
			t.Fatalf("deliveries = %d, want 1", store.deliveries)
		}
		if store.commits != 1 || store.record.Cursor == cursor {
			t.Fatalf("cursor commits = %d, cursor advanced = %v, want one advanced commit", store.commits, store.record.Cursor != cursor)
		}
	})
}

func TestRunStreamEmitsActiveEventHeartbeatAndExitsCleanly(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n := calls.Add(1)
		state := "normal"
		if n == 2 {
			state = "firing"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{{
				"alert_group_id": "ag-1",
				"rule_id":        "rule-1",
				"rule_name":      "High Latency",
				"state":          state,
				"alerts":         []any{},
			}},
		})
	}))
	defer srv.Close()

	var tick atomic.Int64
	base := time.Unix(1765965600, 0).UTC()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time {
		return base.Add(time.Duration(tick.Add(1)) * time.Second)
	})
	mgr.SetStreamTimingForTests(20, 15)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	sender := &recordingSender{}
	res, err := RunStream(ctx, mgr, &StreamEventsParams{
		Name:        EventAlertStateChanged,
		HeartbeatMs: 15,
	}, sender)
	if err != nil {
		t.Fatal(err)
	}
	if res.ResultType != "complete" {
		t.Fatalf("resultType = %q", res.ResultType)
	}
	recorded := sender.snapshot()
	if len(recorded) < 2 || recorded[0] != NotifyActive {
		t.Fatalf("notifications = %v", recorded)
	}
	hasEvent := false
	for _, m := range recorded {
		if m == NotifyEvent {
			hasEvent = true
		}
	}
	if !hasEvent {
		t.Fatalf("expected %s in %v", NotifyEvent, recorded)
	}
}

func TestWebhookSubscribeDeliverAndUnsubscribe(t *testing.T) {
	rawKey := []byte("0123456789abcdef0123456789abcdef")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(rawKey)

	var deliveredCount atomic.Int32
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		id := r.Header.Get("webhook-id")
		ts := r.Header.Get("webhook-timestamp")
		sig := r.Header.Get("webhook-signature")
		wantSig, err := SignStandardWebhook(secret, id, ts, body)
		if err != nil || !hmac.Equal([]byte(sig), []byte(wantSig)) {
			t.Errorf("invalid webhook signature: got %q want %q", sig, wantSig)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var msg map[string]any
		_ = json.Unmarshal(body, &msg)
		if msg["type"] == "challenge" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": msg["challenge"].(string)})
			return
		}
		deliveredCount.Add(1)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer receiver.Close()

	var alertPhase atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		state := "normal"
		if alertPhase.Load() > 0 {
			state = "firing"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600,
			"window":    900,
			"alert_rules": []map[string]any{{
				"alert_group_id": "ag-1",
				"rule_id":        "rule-1",
				"rule_name":      "Errors",
				"state":          state,
				"alerts":         []any{},
			}},
		})
	}))
	defer upstream.Close()

	cfg := testConfig(upstream.URL)
	mgr := NewManager(upstream.Client(), cfg, nil)
	memStore := NewMemorySubscriptionStore()
	memStore.SetHTTPClientForTests(receiver.Client())
	mgr.SetSubscriptionStoreForTests(memStore)
	mgr.SetWebhookTimingForTests(10)
	mgr.StartWebhookDispatcher()
	defer mgr.Close()

	sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name: EventAlertStateChanged,
		Delivery: DeliveryConfig{
			Mode:   DeliveryModeWebhook,
			URL:    receiver.URL + "/hook",
			Secret: secret,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sub.ID == "" || sub.DeliveryStatus != "healthy" {
		t.Fatalf("subscribe = %+v", sub)
	}

	alertPhase.Store(1)
	deadline := time.Now().Add(time.Second)
	for deliveredCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if deliveredCount.Load() == 0 {
		t.Fatal("background dispatcher did not deliver the event")
	}

	if _, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{ID: sub.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{ID: sub.ID}); err == nil {
		t.Fatal("expected SubscriptionNotFound on second unsubscribe")
	}
}

func sealedTestToken(t *testing.T, mgr *Manager, token, callbackURL string) string {
	t.Helper()
	sealed, err := mgr.authorizationContext(auth.WithRequestToken(context.Background(), token), callbackURL)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestDispatchRefusesSubscriptionsNotSealedForTheirCallback(t *testing.T) {
	var polls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		polls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []any{}})
	}))
	defer upstream.Close()
	const subscriberURL, otherURL = "https://subscriber.example/hook", "https://other.example/hook"
	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	tests := []struct {
		name, callbackURL, sealed string
		wantPolls                 int32
	}{
		{"caller token on its callback", subscriberURL, sealedTestToken(t, mgr, "subscriber-token", subscriberURL), 1},
		{"caller token copied to another callback", otherURL, sealedTestToken(t, mgr, "subscriber-token", subscriberURL), 0},
		{"server subscription on its callback", subscriberURL, sealedTestToken(t, mgr, "", subscriberURL), 1},
		{"server subscription copied to another callback", otherURL, sealedTestToken(t, mgr, "", subscriberURL), 0},
		{"no sealed token", otherURL, "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			previousLogger := slog.Default()
			handler := &webhookLogHandler{records: make(chan slog.Record, 16)}
			slog.SetDefault(slog.New(handler))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })
			polls.Store(0)
			mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1, record: SubscriptionRecord{
				ID: "sub-42", EventName: EventAlertStateChanged, CallbackURL: tc.callbackURL, AuthorizationContext: tc.sealed,
			}})
			// A refused subscription must not fail the whole pass, which would
			// log an ERROR every cycle for every other subscription too.
			if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
				t.Fatalf("dispatch error = %v", err)
			}
			if got := polls.Load(); got != tc.wantPolls {
				t.Fatalf("polls = %d, want %d", got, tc.wantPolls)
			}
			var skipped []string
			for len(handler.records) > 0 {
				record := <-handler.records
				if record.Level != slog.LevelWarn || record.Message != "skipped webhook subscription" {
					continue
				}
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "subscription_id" {
						skipped = append(skipped, attr.Value.String())
					}
					return true
				})
			}
			if wantSkipped := tc.wantPolls == 0; wantSkipped != slices.Equal(skipped, []string{"sub-42"}) {
				t.Fatalf("skip warnings for subscription ids %q, want skipped=%v", skipped, wantSkipped)
			}
		})
	}
}

type failingDeliveryStore struct {
	record         SubscriptionRecord
	listErr        error
	failAt         int
	deliveries     int
	delivered      []EventOccurrence
	deliverCursors []string
	commits        int
}

type authorizationRecordingStore struct {
	record    SubscriptionRecord
	delivered chan string
	ready     chan struct{}
}

func (s *authorizationRecordingStore) CreateOrRefresh(_ context.Context, record SubscriptionRecord) (SubscriptionRecord, error) {
	record.ID = "sub"
	s.record = record
	return record, nil
}
func (s *authorizationRecordingStore) Delete(context.Context, string) error { return nil }
func (s *authorizationRecordingStore) ListActive(context.Context) ([]SubscriptionRecord, error) {
	<-s.ready
	return []SubscriptionRecord{s.record}, nil
}
func (s *authorizationRecordingStore) Deliver(ctx context.Context, _ SubscriptionRecord, _ EventOccurrence, _ string) error {
	token, _ := auth.RequestTokenFromContext(ctx)
	s.delivered <- token
	return nil
}
func (s *authorizationRecordingStore) CommitCursor(context.Context, SubscriptionRecord, string) error {
	return nil
}

func TestWebhookDispatchUsesSubscriberAuthorization(t *testing.T) {
	requests := make(chan string, 4)
	var phase atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- strings.TrimPrefix(r.Header.Get("X-LAST9-API-TOKEN"), "Bearer ")
		state := "normal"
		if phase.Load() > 0 {
			state = "firing"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
			{"rule_id": "rule", "rule_name": "Rule", "state": state, "alerts": []any{}},
		}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	store := &authorizationRecordingStore{delivered: make(chan string, 1), ready: make(chan struct{})}
	mgr.SetSubscriptionStoreForTests(store)
	mgr.StartWebhookDispatcher()
	defer mgr.Close()
	ctx := auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), "subscriber-token"), "subscriber-token")
	if _, err := mgr.Subscribe(ctx, &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook", Secret: "secret"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := <-requests; got != "subscriber-token" {
		t.Fatalf("setup authorization = %q", got)
	}
	phase.Store(1)
	close(store.ready)
	select {
	case got := <-store.delivered:
		if got != "subscriber-token" {
			t.Fatalf("delivery authorization = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("webhook was not dispatched")
	}
}

func TestNewManagerDispatchesPersistedSubscriptions(t *testing.T) {
	seed := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	const callbackURL = "https://subscriber.example/hook"
	authorizationContext := sealedTestToken(t, seed, "subscriber-token", callbackURL)
	cursor, err := encodeCursor(cursorState{
		Version: cursorVersion,
		Event:   EventAlertStateChanged,
		Owner:   cursorOwner("subscriber-token", seed.cursorKey),
		SinceMs: time.Now().Add(-time.Minute).UnixMilli(),
		State:   map[string]string{},
	}, seed.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("X-LAST9-API-TOKEN"), "Bearer ")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/mcp_event_subscriptions":
			_ = json.NewEncoder(w).Encode(map[string]any{"subscriptions": []map[string]any{{
				"id": "sub", "event_name": EventAlertStateChanged, "callback_url": callbackURL, "cursor": cursor,
				"expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "authorization_context": authorizationContext,
			}}})
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			if token != "subscriber-token" {
				t.Errorf("poll authorization = %q, want the subscriber's token", token)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
				{"rule_id": "rule", "rule_name": "Rule", "state": "firing", "alerts": []any{}},
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/mcp_event_subscriptions/sub/deliver":
			var body struct {
				CallbackURL string `json:"callback_url"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.CallbackURL != callbackURL {
				t.Errorf("delivery callback_url = %q, %v; want %q", body.CallbackURL, err, callbackURL)
			}
			delivered <- token
			_ = json.NewEncoder(w).Encode(map[string]any{"delivered": true, "subscription_id": "sub", "event_id": "event"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	mgr.StartWebhookDispatcher()
	defer mgr.Close()
	select {
	case token := <-delivered:
		if token != "subscriber-token" {
			t.Fatalf("delivery authorization = %q", token)
		}
	case <-time.After(time.Second):
		t.Fatal("persisted subscription was not dispatched at startup")
	}
}

func (s *failingDeliveryStore) CreateOrRefresh(_ context.Context, record SubscriptionRecord) (SubscriptionRecord, error) {
	s.record = record
	return record, nil
}
func (s *failingDeliveryStore) Delete(context.Context, string) error { return nil }
func (s *failingDeliveryStore) ListActive(context.Context) ([]SubscriptionRecord, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return []SubscriptionRecord{s.record}, nil
}
func (s *failingDeliveryStore) Deliver(_ context.Context, _ SubscriptionRecord, occurrence EventOccurrence, cursor string) error {
	s.deliveries++
	s.delivered = append(s.delivered, occurrence)
	s.deliverCursors = append(s.deliverCursors, cursor)
	if s.deliveries == s.failAt {
		return errors.New("delivery failed")
	}
	return nil
}
func (s *failingDeliveryStore) CommitCursor(_ context.Context, _ SubscriptionRecord, cursor string) error {
	s.commits++
	s.record.Cursor = cursor
	return nil
}

type webhookLogHandler struct {
	records chan slog.Record
}

func (h *webhookLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *webhookLogHandler) Handle(_ context.Context, record slog.Record) error {
	h.records <- record.Clone()
	return nil
}

func (h *webhookLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *webhookLogHandler) WithGroup(string) slog.Handler { return h }

func TestScheduledWebhookDispatcherReportsFailures(t *testing.T) {
	previousLogger := slog.Default()
	handler := &webhookLogHandler{records: make(chan slog.Record, 1)}
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	mgr := NewManager(http.DefaultClient, models.Config{}, nil)
	mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{listErr: errors.New("list failed")})
	mgr.SetWebhookTimingForTests(time.Hour.Milliseconds())
	mgr.StartWebhookDispatcher()
	defer mgr.Close()

	select {
	case record := <-handler.records:
		if record.Message != "scheduled webhook dispatch failed" {
			t.Fatalf("log message = %q", record.Message)
		}
		var loggedErr error
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" {
				loggedErr, _ = attr.Value.Any().(error)
			}
			return true
		})
		if loggedErr == nil || loggedErr.Error() != "list failed" {
			t.Fatalf("logged error = %v", loggedErr)
		}
	case <-time.After(time.Second):
		t.Fatal("scheduled webhook failure was not logged")
	}
}

func TestDispatchWebhooksDoesNotCommitPartialBatch(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(strconv.Itoa(failAt), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
					{"rule_id": "one", "rule_name": "One", "state": "firing", "alerts": []any{}},
					{"rule_id": "two", "rule_name": "Two", "state": "firing", "alerts": []any{}},
				}})
			}))
			defer upstream.Close()
			mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
			initial, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: map[string]string{}}, mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}
			store := &failingDeliveryStore{failAt: failAt, record: SubscriptionRecord{ID: "sub", EventName: EventAlertStateChanged, Cursor: initial, AuthorizationContext: sealedTestToken(t, mgr, "", "")}}
			mgr.SetSubscriptionStoreForTests(store)
			if err := mgr.DispatchWebhooksOnce(context.Background()); err == nil {
				t.Fatal("delivery failure was discarded")
			}
			if store.record.Cursor != initial {
				t.Fatalf("cursor = %q, want initial cursor after partial failure", store.record.Cursor)
			}
			if store.commits != 0 {
				t.Fatalf("cursor commits = %d, want 0 after partial failure", store.commits)
			}
		})
	}
}

func TestDispatchWebhooksDeliversPostOccurrenceCursors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
			{"rule_id": "one", "rule_name": "One", "state": "firing", "alerts": []any{}},
			{"rule_id": "two", "rule_name": "Two", "state": "firing", "alerts": []any{}},
		}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	initial, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: map[string]string{}}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{ID: "sub", EventName: EventAlertStateChanged, Cursor: initial, AuthorizationContext: sealedTestToken(t, mgr, "", "")}}
	mgr.SetSubscriptionStoreForTests(store)
	if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.deliverCursors) != 2 {
		t.Fatalf("delivered cursors = %d, want 2", len(store.deliverCursors))
	}
	if store.deliverCursors[0] == initial || store.deliverCursors[1] == initial || store.deliverCursors[0] == store.deliverCursors[1] {
		t.Fatalf("delivered cursors = %q, want distinct post-occurrence cursors", store.deliverCursors)
	}
}

func TestSubscribeDoesNotStartWebhookRecovery(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	store := &failingDeliveryStore{failAt: -1}
	mgr.SetSubscriptionStoreForTests(store)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().UnixMilli(), State: map[string]string{}}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:   EventAlertStateChanged,
		Cursor: &cursor,
		Delivery: DeliveryConfig{
			Mode: DeliveryModeWebhook,
			URL:  "https://callback.example/hook",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if mgr.dispatchDone != nil {
		mgr.Close()
		t.Fatal("subscription manager started a webhook recovery loop")
	}
}

func TestSubscribeMaxAgeMsResetsCursorPastFloor(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900, "alert_rules": []any{}})
	}))
	defer srv.Close()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1})
	cursor, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: now.Add(-10 * time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	subscribe := func(maxAgeMs int64) (*SubscribeEventsResult, error) {
		return mgr.Subscribe(context.Background(), &SubscribeEventsParams{
			Name: EventAlertStateChanged, Cursor: &cursor, MaxAgeMs: maxAgeMs,
			Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook"},
		})
	}

	if _, err := subscribe(-1); err == nil {
		t.Fatal("expected error for negative maxAgeMs")
	}
	within, err := subscribe((10 * time.Minute).Milliseconds())
	if err != nil {
		t.Fatal(err)
	}
	if within.Truncated || within.Cursor == nil || *within.Cursor != cursor {
		t.Fatalf("maxAgeMs at cursor: truncated=%v cursor changed=%v, want cursor kept", within.Truncated, within.Cursor == nil || *within.Cursor != cursor)
	}
	past, err := subscribe((5 * time.Minute).Milliseconds())
	if err != nil {
		t.Fatal(err)
	}
	if !past.Truncated || past.Cursor == nil || *past.Cursor == cursor {
		t.Fatalf("maxAgeMs past cursor: truncated=%v, want truncated=true and a fresh cursor", past.Truncated)
	}
}

// A per-event cursor keeps the batch's original SinceMs; its delivered position
// is the last event's timestamp, which is what maxAgeMs must be compared with.
func TestMaxAgeMsComparesDeliveredPositionOfEventCursor(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
			"alert_rules": []map[string]any{
				{"rule_id": "first", "state": "firing", "last_fired_at": now.Add(-2 * time.Minute).Unix()},
				{"rule_id": "second", "state": "firing", "last_fired_at": now.Add(-time.Minute).Unix()},
			}})
	}))
	defer srv.Close()
	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return now })
	mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1})
	initial, err := encodeCursor(cursorState{
		Event: EventAlertStateChanged, SinceMs: now.Add(-10 * time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &initial})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Events) != 2 {
		t.Fatalf("fixture: got %d events, want 2", len(batch.Events))
	}
	afterFirst := batch.Events[0].Cursor
	maxAgeMs := (5 * time.Minute).Milliseconds()

	polled, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: afterFirst, MaxAgeMs: maxAgeMs})
	if err != nil {
		t.Fatal(err)
	}
	if polled.Truncated || len(polled.Events) != 1 || polled.Events[0].Data["rule_id"] != "second" {
		t.Fatalf("poll: truncated=%v events=%d, want the pending one-minute-old event and no gap", polled.Truncated, len(polled.Events))
	}

	sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name: EventAlertStateChanged, Cursor: afterFirst, MaxAgeMs: maxAgeMs,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook"},
	})
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: sub.Cursor})
	if err != nil {
		t.Fatal(err)
	}
	if sub.Truncated || len(replayed.Events) != 1 || replayed.Events[0].Data["rule_id"] != "second" {
		t.Fatalf("subscribe: truncated=%v pending=%d, want the cursor kept with the one-minute-old event pending", sub.Truncated, len(replayed.Events))
	}
}

func TestPollMaxAgeMsSkipsOnlyReplayedHistory(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	maxAgeMs := (5 * time.Minute).Milliseconds()

	t.Run("skipped events stay skipped after a capped batch", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
				"alert_rules": []map[string]any{
					{"rule_id": "stale", "state": "firing", "last_fired_at": now.Add(-10 * time.Minute).Unix()},
					{"rule_id": "first", "state": "firing", "last_fired_at": now.Add(-2 * time.Minute).Unix()},
					{"rule_id": "second", "state": "firing", "last_fired_at": now.Add(-time.Minute).Unix()},
				}})
		}))
		defer srv.Close()
		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetClockForTests(func() time.Time { return now })
		cursor, err := encodeCursor(cursorState{
			Event: EventAlertStateChanged, SinceMs: now.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
		}, mgr.cursorKey)
		if err != nil {
			t.Fatal(err)
		}
		capped, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor, MaxAgeMs: maxAgeMs, MaxEvents: 1})
		if err != nil {
			t.Fatal(err)
		}
		if !capped.Truncated || !capped.HasMore || len(capped.Events) != 1 || capped.Events[0].Data["rule_id"] != "first" {
			t.Fatalf("capped replay: truncated=%v hasMore=%v events=%d, want only first, truncated and hasMore", capped.Truncated, capped.HasMore, len(capped.Events))
		}
		for name, next := range map[string]*string{"batch cursor": capped.Cursor, "event cursor": capped.Events[0].Cursor} {
			drained, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: next})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, occurrence := range drained.Events {
				got = append(got, occurrence.Data["rule_id"].(string))
			}
			if !slices.Equal(got, []string{"second"}) {
				t.Fatalf("drain from %s delivered %v, want [second]: a skipped event must not reappear", name, got)
			}
		}
	})

	t.Run("cursor within the window keeps old-timestamped transitions", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			state := "firing"
			if calls.Add(1) > 1 {
				state = "normal"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": now.Unix(), "window": 900,
				"alert_rules": []map[string]any{{"rule_id": "a", "state": state, "last_fired_at": now.Add(-10 * time.Minute).Unix()}},
			})
		}))
		defer srv.Close()
		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetClockForTests(func() time.Time { return now })
		seed, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
		if err != nil {
			t.Fatal(err)
		}
		polled, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: seed.Cursor, MaxAgeMs: maxAgeMs})
		if err != nil {
			t.Fatal(err)
		}
		if polled.Truncated || len(polled.Events) != 1 || polled.Events[0].Data["state"] != "normal" {
			t.Fatalf("truncated=%v events=%d, want the normal transition and no gap", polled.Truncated, len(polled.Events))
		}
	})
}

func TestSubscribeToWebhookOnlyEventWithoutCursorOrSince(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1})
	before := time.Now().UnixMilli()
	sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventInvestigationCompleted,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook"},
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if sub.Cursor == nil {
		t.Fatal("subscription has no starting cursor")
	}
	state, _, err := mgr.decodeCursorForOwner(*sub.Cursor, EventInvestigationCompleted, time.Now(), mgr.cursorOwner(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if state.SinceMs < before {
		t.Fatalf("cursor starts at %d, want subscription time (>= %d)", state.SinceMs, before)
	}
}

func TestSubscribeWebhookOnlyEventRebaselinesExpiredCursor(t *testing.T) {
	now := time.Unix(1765965600, 0).UTC()
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	mgr.SetClockForTests(func() time.Time { return now })
	mgr.SetSubscriptionStoreForTests(&failingDeliveryStore{failAt: -1})
	owner := mgr.cursorOwner(context.Background())

	for _, tc := range []struct {
		name          string
		sinceMs       int64
		wantTruncated bool
		wantSinceMs   int64
	}{
		{name: "current", sinceMs: now.Add(-time.Hour).UnixMilli(), wantSinceMs: now.Add(-time.Hour).UnixMilli()},
		{name: "expired", sinceMs: now.Add(-cursorRetention - time.Minute).UnixMilli(), wantTruncated: true, wantSinceMs: now.UnixMilli()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			supplied, err := encodeCursor(cursorState{
				Version: cursorVersion, Event: EventInvestigationCompleted, Owner: owner,
				SinceMs: tc.sinceMs, State: map[string]string{},
			}, mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}
			sub, err := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
				Name:     EventInvestigationCompleted,
				Cursor:   &supplied,
				Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook"},
			})
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}
			if sub.Truncated != tc.wantTruncated {
				t.Fatalf("truncated = %v, want %v", sub.Truncated, tc.wantTruncated)
			}
			state, _, err := mgr.decodeCursorForOwner(*sub.Cursor, EventInvestigationCompleted, now, owner)
			if err != nil {
				t.Fatal(err)
			}
			if state.SinceMs != tc.wantSinceMs {
				t.Fatalf("cursor starts at %d, want %d", state.SinceMs, tc.wantSinceMs)
			}
		})
	}
}

func TestOccurrenceCursorsAdvanceInTimestampIDOrder(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	previous := cursorState{
		Version: cursorVersion,
		Event:   EventChangeEventRecorded,
		SinceMs: time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC).UnixMilli(),
		State:   map[string]string{"baseline": "kept"},
	}
	occurrences := []EventOccurrence{
		{EventID: "event-b", Timestamp: "2026-12-20T07:01:00Z"},
		{EventID: "event-c", Timestamp: "2026-12-20T07:02:00Z"},
		{EventID: "event-a", Timestamp: "2026-12-20T07:01:00Z"},
	}
	if _, err := mgr.assignOccurrenceCursors(occurrences, previous); err != nil {
		t.Fatal(err)
	}
	if got := []string{occurrences[0].EventID, occurrences[1].EventID, occurrences[2].EventID}; !slices.Equal(got, []string{"event-a", "event-b", "event-c"}) {
		t.Fatalf("event order = %v, want timestamp then id", got)
	}
	for i, occurrence := range occurrences {
		state, _, err := mgr.decodeCursor(*occurrence.Cursor, EventChangeEventRecorded, time.Date(2026, 12, 20, 7, 3, 0, 0, time.UTC))
		if err != nil {
			t.Fatal(err)
		}
		wantSeen := []string{"event-a", "event-b", "event-c"}[:i+1]
		if !slices.Equal(state.Seen, wantSeen) {
			t.Fatalf("cursor %d seen = %v, want %v", i, state.Seen, wantSeen)
		}
		wantBoundarySeen := [][]string{{"event-a"}, {"event-a", "event-b"}, {"event-c"}}[i]
		if !slices.Equal(state.BoundarySeen, wantBoundarySeen) {
			t.Fatalf("cursor %d boundary seen = %v, want %v", i, state.BoundarySeen, wantBoundarySeen)
		}
		if state.LastTimestamp != occurrence.Timestamp || state.LastID != occurrence.EventID {
			t.Fatalf("cursor %d tuple = (%q, %q), want (%q, %q)", i, state.LastTimestamp, state.LastID, occurrence.Timestamp, occurrence.EventID)
		}
		if state.State["baseline"] != "kept" {
			t.Fatalf("cursor %d discarded previous source state", i)
		}
	}
}

func TestOccurrenceCursorsAreSelfContainedAndBounded(t *testing.T) {
	cfg := models.Config{SigningKeys: testKeys()}
	mgr := NewManager(http.DefaultClient, cfg, nil)
	state := cursorState{
		Event: EventChangeEventRecorded, SinceMs: time.Now().UnixMilli(), State: map[string]string{}, BoundarySeen: []string{},
	}
	for i := range maxSeenIDs {
		id := fmt.Sprintf("event-%04d", i)
		state.Seen = append(state.Seen, id)
		state.BoundarySeen = append(state.BoundarySeen, id)
		state.State[id] = "recorded"
	}
	cursor, err := mgr.encodeOccurrenceCursor(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(cursor) > 16*1024 {
		t.Fatalf("cursor = %d bytes, want at most 16 KiB", len(cursor))
	}
	second := NewManager(http.DefaultClient, cfg, nil)
	resolved, _, err := second.decodeCursor(cursor, EventChangeEventRecorded, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resolved.BoundarySeen, state.BoundarySeen) || len(resolved.State) != len(state.State) {
		t.Fatalf("resolved cursor lost continuation state: %+v", resolved)
	}
}

func TestLargeSameTimestampCursorRemainsResumable(t *testing.T) {
	mgr := NewManager(http.DefaultClient, models.Config{SigningKeys: testKeys()}, nil)
	state := cursorState{
		Event: EventChangeEventRecorded, SinceMs: time.Now().UnixMilli(), State: map[string]string{},
		LastTimestamp: "2026-12-20T12:00:00Z",
	}
	for i := range 50_000 {
		state.BoundarySeen = append(state.BoundarySeen, deterministicID("chg", strconv.Itoa(i)))
	}
	cursor, err := mgr.encodeOccurrenceCursor(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(cursor) > 16*1024 {
		t.Fatalf("cursor = %d bytes, want at most 16 KiB", len(cursor))
	}
	if _, _, err := mgr.decodeCursor(cursor, EventChangeEventRecorded, time.Now()); err != nil {
		t.Fatalf("resume large same-timestamp boundary: %v", err)
	}
}

func TestPollCursorSurvivesManagerReplacementAndReferenceEviction(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1766232000, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	cfg := testConfig(upstream.URL)
	first := NewManager(upstream.Client(), cfg, nil)
	first.SetClockForTests(func() time.Time { return start })
	baseline, err := first.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	second := NewManager(upstream.Client(), cfg, nil)
	second.SetClockForTests(func() time.Time { return start.Add(time.Minute) })
	if _, err := second.Poll(context.Background(), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err != nil {
		t.Fatalf("resume after manager replacement: %v", err)
	}

	for range 1001 {
		if _, err := first.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.Poll(context.Background(), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err != nil {
		t.Fatalf("resume after reference eviction: %v", err)
	}
}

func TestPollCursorIsBoundToVerifiedCallerAcrossManagerReplacement(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1766232000, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := testConfig(upstream.URL)
	callerA := auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), "user-a"), "user-a")
	callerB := auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), "user-b"), "user-b")
	first := NewManager(upstream.Client(), cfg, nil)
	baseline, err := first.Poll(callerA, &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	second := NewManager(upstream.Client(), cfg, nil)
	if _, err := second.Poll(callerB, &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err == nil {
		t.Fatal("different caller resumed cursor")
	}
	if _, err := RunStream(callerB, second, &StreamEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}, &recordingSender{}); err == nil {
		t.Fatal("different caller resumed push stream")
	}
	if _, err := second.Subscribe(callerB, &SubscribeEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook", Secret: "secret"},
	}); err == nil {
		t.Fatal("different caller resumed webhook subscription")
	}
	if _, err := second.Poll(callerA, &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err != nil {
		t.Fatalf("same caller resume after manager replacement: %v", err)
	}
}

func testPrincipalJWT(t *testing.T, claims map[string]any, sig string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + "." + sig
}

func TestPollCursorResumesAcrossTokenRenewalAndRejectsMismatchedPrincipal(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1766232000, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := testConfig(upstream.URL)
	withToken := func(token string) context.Context {
		return auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), token), token)
	}

	tokenA1 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
		"aud": []string{upstream.URL, "https://extra.example"}, "sub": "user-a",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "jti": "jti-1",
	}, "sig-1")
	tokenA2 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
		"aud": []string{"https://extra.example", upstream.URL}, "sub": "user-a",
		"exp": time.Now().Add(2 * time.Hour).Unix(), "iat": time.Now().Add(time.Minute).Unix(), "jti": "jti-2",
	}, "sig-2")
	noSubA := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
		"aud": []string{upstream.URL}, "exp": time.Now().Add(time.Hour).Unix(),
	}, "sig-nosub-a")
	noSubB := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
		"aud": []string{upstream.URL}, "exp": time.Now().Add(time.Hour).Unix(),
	}, "sig-nosub-b")

	first := NewManager(upstream.Client(), cfg, nil)
	first.SetStreamTimingForTests(20, 15)
	baseline, err := first.Poll(withToken(tokenA1), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	second := NewManager(upstream.Client(), cfg, nil)
	second.SetStreamTimingForTests(20, 15)
	if _, err := second.Poll(withToken(tokenA2), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err != nil {
		t.Fatalf("renewed token failed to resume poll cursor: %v", err)
	}
	streamCtx, cancel := context.WithTimeout(withToken(tokenA2), 80*time.Millisecond)
	defer cancel()
	sender := &recordingSender{}
	if _, err := RunStream(streamCtx, second, &StreamEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}, sender); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("renewed token failed to resume stream cursor: %v", err)
	}
	if _, err := second.Subscribe(withToken(tokenA2), &SubscribeEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook", Secret: "secret"},
	}); err != nil {
		t.Fatalf("renewed token failed to resume webhook cursor: %v", err)
	}

	mismatches := []struct {
		name  string
		token string
	}{
		{"different_sub", testPrincipalJWT(t, map[string]any{
			"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
			"aud": []string{upstream.URL, "https://extra.example"}, "sub": "user-b",
		}, "sig-sub")},
		{"different_iss", testPrincipalJWT(t, map[string]any{
			"iss": "https://other.example", "organization_slug": "org-a", "organization_id": "101",
			"aud": []string{upstream.URL, "https://extra.example"}, "sub": "user-a",
		}, "sig-iss")},
		{"different_org_slug", testPrincipalJWT(t, map[string]any{
			"iss": "https://issuer.example", "organization_slug": "org-b", "organization_id": "101",
			"aud": []string{upstream.URL, "https://extra.example"}, "sub": "user-a",
		}, "sig-slug")},
		{"different_org_id", testPrincipalJWT(t, map[string]any{
			"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "202",
			"aud": []string{upstream.URL, "https://extra.example"}, "sub": "user-a",
		}, "sig-orgid")},
		{"different_aud", testPrincipalJWT(t, map[string]any{
			"iss": "https://issuer.example", "organization_slug": "org-a", "organization_id": "101",
			"aud": []string{upstream.URL}, "sub": "user-a",
		}, "sig-aud")},
		{"missing_sub_jwt", noSubA},
		{"opaque_token", "opaque-token-a"},
	}
	for _, tc := range mismatches {
		_, err := second.Poll(withToken(tc.token), &PollEventsParams{
			Name: EventAlertStateChanged, Cursor: baseline.Cursor,
		})
		if err == nil || !strings.Contains(err.Error(), "event cursor belongs to a different caller") {
			t.Fatalf("%s: expected different caller error, got %v", tc.name, err)
		}
	}

	noSubBaseline, err := first.Poll(withToken(noSubA), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Poll(withToken(noSubB), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: noSubBaseline.Cursor,
	}); err == nil || !strings.Contains(err.Error(), "event cursor belongs to a different caller") {
		t.Fatalf("different non-sub token resumed cursor: %v", err)
	}
	if _, err := second.Poll(withToken(noSubA), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: noSubBaseline.Cursor,
	}); err != nil {
		t.Fatalf("same non-sub token failed to resume cursor: %v", err)
	}

	if cursorOwner(tokenA1, second.cursorKey) == cursorOwner("opaque-token-a", second.cursorKey) {
		t.Fatal("principal and opaque token owners collided")
	}
}

func TestPollCursorResumesAcrossOAuthTokenRenewalWithoutSub(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1766232000, "window": 900, "alert_rules": []any{},
		})
	}))
	defer upstream.Close()

	cfg := testConfig(upstream.URL)
	withToken := func(token string) context.Context {
		return auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), token), token)
	}

	// Matches Last9 OAuth access token claims (no sub claim).
	oauthA1 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "kind": "access",
		"aud": []string{upstream.URL}, "email": "user@example.test", "refresh_token_id": "rt-1",
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "nbf": time.Now().Unix(),
		"jti": "jti-1", "token_id": "tok-1",
	}, "sig-1")
	oauthA2 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "kind": "access",
		"aud": []string{upstream.URL}, "email": "user@example.test", "refresh_token_id": "rt-1",
		"exp": time.Now().Add(2 * time.Hour).Unix(), "iat": time.Now().Add(time.Minute).Unix(), "nbf": time.Now().Add(time.Minute).Unix(),
		"jti": "jti-2", "token_id": "tok-2",
	}, "sig-2")
	diffRT := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "kind": "access",
		"aud": []string{upstream.URL}, "email": "user@example.test", "refresh_token_id": "rt-2",
	}, "sig-rt2")
	diffKind := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a", "kind": "client",
		"aud": []string{upstream.URL}, "email": "user@example.test", "refresh_token_id": "rt-1",
	}, "sig-kind")

	first := NewManager(upstream.Client(), cfg, nil)
	first.SetStreamTimingForTests(20, 15)
	baseline, err := first.Poll(withToken(oauthA1), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}

	second := NewManager(upstream.Client(), cfg, nil)
	second.SetStreamTimingForTests(20, 15)
	if _, err := second.Poll(withToken(oauthA2), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}); err != nil {
		t.Fatalf("renewed OAuth token without sub failed to resume poll cursor: %v", err)
	}
	streamCtx, cancel := context.WithTimeout(withToken(oauthA2), 80*time.Millisecond)
	defer cancel()
	if _, err := RunStream(streamCtx, second, &StreamEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
	}, &recordingSender{}); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("renewed OAuth token without sub failed to resume stream cursor: %v", err)
	}
	if _, err := second.Subscribe(withToken(oauthA2), &SubscribeEventsParams{
		Name: EventAlertStateChanged, Cursor: baseline.Cursor,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://callback.example/hook", Secret: "secret"},
	}); err != nil {
		t.Fatalf("renewed OAuth token without sub failed to resume webhook cursor: %v", err)
	}

	for _, tc := range []struct{ name, token string }{
		{"different_refresh_token_id", diffRT},
		{"different_kind", diffKind},
	} {
		_, err := second.Poll(withToken(tc.token), &PollEventsParams{
			Name: EventAlertStateChanged, Cursor: baseline.Cursor,
		})
		if err == nil || !strings.Contains(err.Error(), "event cursor belongs to a different caller") {
			t.Fatalf("%s: expected different caller error, got %v", tc.name, err)
		}
	}

	emailA1 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"aud": []string{upstream.URL}, "email": "User@Example.test", "jti": "e-1",
	}, "sig-e1")
	emailA2 := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"aud": []string{upstream.URL}, "email": "user@example.test", "jti": "e-2",
	}, "sig-e2")
	emailB := testPrincipalJWT(t, map[string]any{
		"iss": "https://issuer.example", "organization_slug": "org-a",
		"aud": []string{upstream.URL}, "email": "other@example.test", "jti": "e-3",
	}, "sig-e3")

	emailBaseline, err := first.Poll(withToken(emailA1), &PollEventsParams{Name: EventAlertStateChanged})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := second.Poll(withToken(emailA2), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: emailBaseline.Cursor,
	}); err != nil {
		t.Fatalf("email-only principal failed case-insensitive renewal resume: %v", err)
	}
	if _, err := second.Poll(withToken(emailB), &PollEventsParams{
		Name: EventAlertStateChanged, Cursor: emailBaseline.Cursor,
	}); err == nil || !strings.Contains(err.Error(), "event cursor belongs to a different caller") {
		t.Fatalf("different email resumed cursor: %v", err)
	}
}

func TestCatalogDocumentsAtLeastOnceDelivery(t *testing.T) {
	for _, descriptor := range CatalogFor(nil, false) {
		if descriptor.Meta["deliveryGuarantee"] != "at-least-once" || descriptor.Meta["deduplicateBy"] != "eventId" || descriptor.Meta["ordering"] != "timestamp,eventId" {
			t.Fatalf("%s delivery metadata = %v", descriptor.Name, descriptor.Meta)
		}
	}
}

func TestCatalogOffersWebhookDeliveryOnlyWhenWritable(t *testing.T) {
	for _, tc := range []struct {
		readOnly bool
		want     []string
	}{
		{readOnly: false, want: []string{DeliveryModePoll, DeliveryModePush, DeliveryModeWebhook}},
		{readOnly: true, want: []string{DeliveryModePoll, DeliveryModePush}},
	} {
		for _, descriptor := range CatalogFor(nil, tc.readOnly) {
			// TestInvestigationCompletedDescriptorIsWebhookOnly covers the webhook-only event.
			if descriptor.Name == EventInvestigationCompleted {
				continue
			}
			if !slices.Equal(descriptor.Delivery, tc.want) {
				t.Errorf("readOnly=%v %s delivery = %v, want %v", tc.readOnly, descriptor.Name, descriptor.Delivery, tc.want)
			}
		}
		descriptor, ok := LookupDescriptor(nil, tc.readOnly, EventAlertStateChanged)
		if !ok || SupportsDelivery(descriptor, DeliveryModeWebhook) == tc.readOnly {
			t.Errorf("readOnly=%v lookup webhook support = %v, found %v", tc.readOnly, SupportsDelivery(descriptor, DeliveryModeWebhook), ok)
		}
	}
}

func TestDispatchPersistsCursorAfterEmptySuccessfulPoll(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": []map[string]any{
			{"rule_id": "rule", "rule_name": "Rule", "state": "normal", "alerts": []any{}},
		}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	initial, err := encodeCursor(cursorState{
		Event:   EventAlertStateChanged,
		SinceMs: time.Now().Add(-time.Minute).UnixMilli(),
		State:   map[string]string{"rule": "normal"},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	store := &failingDeliveryStore{failAt: -1, record: SubscriptionRecord{ID: "sub", EventName: EventAlertStateChanged, Cursor: initial, AuthorizationContext: sealedTestToken(t, mgr, "", "")}}
	mgr.SetSubscriptionStoreForTests(store)
	if err := mgr.DispatchWebhooksOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.record.Cursor == initial {
		t.Fatal("cursor was not advanced after an empty successful poll")
	}
	if store.commits != 1 {
		t.Fatalf("cursor commits = %d, want 1", store.commits)
	}
}

func TestServiceDeviationMaxServicesMatchesAPMLimit(t *testing.T) {
	descriptor, ok := LookupDescriptor(nil, false, EventServiceDeviation)
	if !ok {
		t.Fatalf("missing descriptor %s", EventServiceDeviation)
	}
	props, _ := descriptor.InputSchema["properties"].(map[string]any)
	maxServicesSchema, _ := props["max_services"].(map[string]any)
	if maxServicesSchema["minimum"] != 1 || maxServicesSchema["maximum"] != 10 {
		t.Fatalf("max_services schema bounds = (%v, %v), want (1, 10)", maxServicesSchema["minimum"], maxServicesSchema["maximum"])
	}

	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": []any{}}})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	ctx := auth.WithCallerIdentity(auth.WithRequestToken(context.Background(), "user-a"), "user-a")
	_, err := mgr.Poll(ctx, &PollEventsParams{
		Name:      EventServiceDeviation,
		Arguments: json.RawMessage(`{"max_services":11}`),
	})
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
		t.Fatalf("max_services=11 err = %v, want JSON-RPC %d", err, CodeInvalidParams)
	}
	if calls.Load() != 0 {
		t.Fatalf("max_services=11 made %d upstream calls, want 0", calls.Load())
	}

	if _, err := ValidateEventArguments(descriptor, json.RawMessage(`{"max_services":10}`)); err != nil {
		t.Fatalf("max_services=10 rejected by schema validation: %v", err)
	}
}

func TestCatalogDescriptorAXMetadataAndToolsetFiltering(t *testing.T) {
	catalog := CatalogFor(nil, false)
	if len(catalog) != 8 {
		t.Fatalf("len(catalog) = %d, want 8", len(catalog))
	}
	for _, d := range catalog {
		if got, _ := d.Meta["referenceUri"].(string); got != "last9://reference/events" {
			t.Fatalf("%s referenceUri = %q, want last9://reference/events", d.Name, got)
		}
		if got, _ := d.Meta["bootstrapBehavior"].(string); SupportsDelivery(d, DeliveryModePoll) && !strings.Contains(got, "events: []") {
			t.Fatalf("%s missing bootstrapBehavior hint: %q", d.Name, got)
		}
		if _, ok := d.PayloadSchema["properties"].(map[string]any)["url"]; !ok {
			t.Fatalf("%s payloadSchema missing url property", d.Name)
		}
	}

	logsOnly, err := toolsets.Parse("logs")
	if err != nil {
		t.Fatalf("toolsets.Parse(logs): %v", err)
	}
	filtered := CatalogFor(logsOnly, false)
	var logPattern EventDescriptor
	for _, d := range filtered {
		if d.Name == EventLogEmergingPattern {
			logPattern = d
			break
		}
	}
	if logPattern.Name == "" {
		t.Fatal("expected last9.log.emerging_pattern in logs toolset")
	}
	discovery, _ := logPattern.Meta["discoveryTools"].([]string)
	if !slices.Contains(discovery, "get_log_services") || slices.Contains(discovery, "get_service_environments") {
		t.Fatalf("discoveryTools under logs toolset = %v, want get_log_services only", discovery)
	}
}

func TestEnrichOccurrenceAddsDeepLinkAndAXMeta(t *testing.T) {
	cfg := models.Config{OrgSlug: "acme", APIHost: "app.example.test"}
	occ := EventOccurrence{
		EventID:   "chg-1",
		Name:      EventChangeEventRecorded,
		Timestamp: "2026-12-22T10:00:00Z",
		Data:      map[string]any{"service_name": "checkout-api", "env": "prod"},
	}
	enrichOccurrence(&occ, cfg)

	urlVal, _ := occ.Data["url"].(string)
	if !strings.HasPrefix(urlVal, "https://app.example.test/v2/organizations/acme/") {
		t.Fatalf("unexpected deep link url: %q", urlVal)
	}
	if got := occ.Meta["correlationKey"]; got != "service:checkout-api:prod" {
		t.Fatalf("correlationKey = %v, want service:checkout-api:prod", got)
	}
	if got := occ.Meta["contentTrust"]; got != "untrusted" {
		t.Fatalf("contentTrust = %v, want untrusted", got)
	}
	window, _ := occ.Meta["suggestedWindow"].(map[string]string)
	if window["start_time_iso"] != "2026-12-22T09:45:00Z" || window["end_time_iso"] != "2026-12-22T10:05:00Z" {
		t.Fatalf("suggestedWindow = %v, want 09:45Z..10:05Z", window)
	}
}

func TestMergeOccurrenceMetaPreservesAXFields(t *testing.T) {
	existing := map[string]any{"correlationKey": "service:checkout-api:prod", "contentTrust": "untrusted"}
	merged := mergeOccurrenceMeta(existing, "sub-123")
	if merged[SubscriptionIDMetaKey] != "sub-123" {
		t.Fatalf("missing subscriptionId: %v", merged)
	}
	if merged["correlationKey"] != "service:checkout-api:prod" || merged["contentTrust"] != "untrusted" {
		t.Fatalf("existing _meta overwritten: %v", merged)
	}
	if _, leaked := existing[SubscriptionIDMetaKey]; leaked {
		t.Fatalf("existing map mutated: %v", existing)
	}
}

func TestAXErrorHintsOnCursorArgsAndWebhookUnavailable(t *testing.T) {
	_, _, err := decodeCursor("bad-cursor", EventChangeEventRecorded, time.Now(), []byte("secret"))
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
		t.Fatalf("decodeCursor err = %v, want CodeInvalidParams", err)
	}
	var cursorData map[string]any
	if err := json.Unmarshal(rpcErr.Data, &cursorData); err != nil {
		t.Fatalf("unmarshal cursor error data: %v", err)
	}
	if hint, _ := cursorData["hint"].(string); !strings.Contains(hint, "Omit cursor") {
		t.Fatalf("cursor hint = %q, want omit cursor guidance", hint)
	}

	desc, ok := LookupDescriptor(nil, false, EventLogEmergingPattern)
	if !ok {
		t.Fatal("missing EventLogEmergingPattern descriptor")
	}
	argData := argumentValidationErrorData(desc)
	if hint, _ := argData["hint"].(string); !strings.Contains(hint, "get_log_services") {
		t.Fatalf("arg validation hint = %q, want get_log_services", hint)
	}

	// These toolsets serve the event but none of its discovery tools.
	for toolset, name := range map[string]string{"traces": EventExceptionDetected, "alerts": EventChangeEventRecorded} {
		served, err := toolsets.Parse(toolset)
		if err != nil {
			t.Fatalf("toolsets.Parse(%s): %v", toolset, err)
		}
		filtered, ok := LookupDescriptor(served, false, name)
		if !ok {
			t.Fatalf("missing %s under %s toolset", name, toolset)
		}
		if len(filtered.DiscoveryTools) != 0 {
			t.Fatalf("%s discoveryTools under %s = %v, want none for this case", name, toolset, filtered.DiscoveryTools)
		}
		data := argumentValidationErrorData(filtered)
		if hint, _ := data["hint"].(string); !strings.Contains(hint, "inputSchema") {
			t.Fatalf("%s arg validation hint without discovery tools = %q, want inputSchema guidance", name, hint)
		}
		if _, ok := data["discoveryTools"]; ok {
			t.Fatalf("%s: discoveryTools = %v, want omitted when none are served", name, data["discoveryTools"])
		}
	}

	whData := webhookUnavailableErrorData()
	fallbacks, _ := whData["fallbackDelivery"].([]string)
	if !slices.Contains(fallbacks, DeliveryModePoll) || !slices.Contains(fallbacks, DeliveryModePush) {
		t.Fatalf("fallbackDelivery = %v, want poll and push", fallbacks)
	}
}

func TestManagerCursorRejectionsCarryRecoveryHint(t *testing.T) {
	mgr := NewManager(http.DefaultClient, testConfig("http://unused.test"), nil)
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	badContinuation, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, SinceMs: now.Add(-time.Minute).UnixMilli(), Continuation: "not-a-continuation",
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	otherCaller, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, Owner: "caller-a", SinceMs: now.Add(-time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	for name, cursor := range map[string]string{"bad_continuation": badContinuation, "different_caller": otherCaller} {
		_, _, err := mgr.decodeCursorForOwner(cursor, EventChangeEventRecorded, now, "caller-b")
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeInvalidParams {
			t.Fatalf("%s: err = %v, want CodeInvalidParams", name, err)
		}
		var data map[string]any
		if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
			t.Fatalf("%s: unmarshal error data %q: %v", name, rpcErr.Data, err)
		}
		if hint, _ := data["hint"].(string); !strings.Contains(hint, "Omit cursor") || !strings.Contains(hint, "get_change_events") {
			t.Fatalf("%s: hint = %q, want omit cursor guidance naming get_change_events", name, hint)
		}
		if data["backfillTool"] != "get_change_events" {
			t.Fatalf("%s: backfillTool = %v, want get_change_events", name, data["backfillTool"])
		}
	}

	_, err = mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &badContinuation})
	var mismatch *jsonrpc.Error
	if !errors.As(err, &mismatch) {
		t.Fatalf("mismatched event: err = %v, want jsonrpc error", err)
	}
	var mismatchData map[string]any
	if err := json.Unmarshal(mismatch.Data, &mismatchData); err != nil {
		t.Fatalf("mismatched event: unmarshal error data %q: %v", mismatch.Data, err)
	}
	if mismatchData["backfillTool"] != "get_alerts" {
		t.Fatalf("mismatched event: backfillTool = %v, want get_alerts (the polled event's tool)", mismatchData["backfillTool"])
	}
}

func TestPollFullBatchSetsHasMoreAndEnrichesEvents(t *testing.T) {
	start := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	series := make([]map[string]any, maxPollOccurrences+1)
	for i := range series {
		series[i] = map[string]any{
			"metric": map[string]any{
				"event_name": fmt.Sprintf("deploy-%03d", i), "event_state": "start", "service_name": "checkout", "env": "prod",
			},
			"values": [][]any{{float64(start.Unix()), "1"}},
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(series)
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	mgr.SetClockForTests(func() time.Time { return start.Add(time.Hour) })
	cursor, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, SinceMs: start.Add(-time.Second).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	result, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !result.HasMore {
		t.Fatal("expected hasMore=true for a batch over maxPollOccurrences")
	}
	if result.Truncated {
		t.Fatal("expected truncated=false for a batch capped without a gap")
	}

	if len(result.Events) != maxPollOccurrences {
		t.Fatalf("events = %d, want %d", len(result.Events), maxPollOccurrences)
	}
	for _, occ := range result.Events {
		if got := occ.Meta["correlationKey"]; got != "service:checkout:prod" {
			t.Fatalf("%s correlationKey = %v, want service:checkout:prod", occ.EventID, got)
		}
		if got := occ.Meta["contentTrust"]; got != "untrusted" {
			t.Fatalf("%s contentTrust = %v, want untrusted", occ.EventID, got)
		}
		if _, ok := occ.Meta["suggestedWindow"]; !ok {
			t.Fatalf("%s missing suggestedWindow in %v", occ.EventID, occ.Meta)
		}
		if url, _ := occ.Data["url"].(string); !strings.Contains(url, "/organizations/test-org/") {
			t.Fatalf("%s url = %q, want deep link for test-org", occ.EventID, url)
		}
	}
}

func TestPollReplayBoundsAndHasMore(t *testing.T) {
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"metric": map[string]any{"event_name": "deploy-old", "event_state": "start", "service_name": "api", "env": "prod"}, "values": [][]any{{float64(base.Add(-10 * time.Minute).Unix()), "1"}}},
			{"metric": map[string]any{"event_name": "deploy-1", "event_state": "start", "service_name": "api", "env": "prod"}, "values": [][]any{{float64(base.Add(-2 * time.Minute).Unix()), "1"}}},
			{"metric": map[string]any{"event_name": "deploy-2", "event_state": "start", "service_name": "api", "env": "prod"}, "values": [][]any{{float64(base.Add(-1 * time.Minute).Unix()), "1"}}},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return base })

	cursor, err := encodeCursor(cursorState{
		Version: cursorVersion, Event: EventChangeEventRecorded,
		SinceMs: base.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, MaxEvents: -1}); err == nil {
		t.Fatal("expected error for negative maxEvents")
	}
	if _, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, MaxAgeMs: -1}); err == nil {
		t.Fatal("expected error for negative maxAgeMs")
	}

	maxAgeRes, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, Cursor: &cursor, MaxAgeMs: int64((5 * time.Minute).Milliseconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(maxAgeRes.Events) != 2 {
		t.Fatalf("maxAgeMs events = %d, want 2 (stale event dropped)", len(maxAgeRes.Events))
	}
	// SEP-3415: a maxAgeMs floor past the cursor skips events, so the result must say so.
	if !maxAgeRes.Truncated || maxAgeRes.Meta["truncationReason"] != "max_age" || maxAgeRes.Meta["backfillTool"] != "get_change_events" {
		t.Fatalf("maxAgeMs past cursor: truncated=%v meta=%v, want truncated=true, reason max_age, backfillTool get_change_events", maxAgeRes.Truncated, maxAgeRes.Meta)
	}

	withinFloor, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, Cursor: &cursor, MaxAgeMs: int64((15 * time.Minute).Milliseconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(withinFloor.Events) != 3 || withinFloor.Truncated {
		t.Fatalf("maxAgeMs at cursor: len=%d truncated=%v, want len=3 truncated=false", len(withinFloor.Events), withinFloor.Truncated)
	}

	// maxAgeMs is ignored without a cursor: null already means "start from now".
	bootstrap, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, MaxAgeMs: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if bootstrap.Truncated {
		t.Fatalf("maxAgeMs without cursor: truncated=true meta=%v, want ignored", bootstrap.Meta)
	}

	maxEvtRes, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, Cursor: &cursor, MaxEvents: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(maxEvtRes.Events) != 1 || !maxEvtRes.HasMore || maxEvtRes.Truncated {
		t.Fatalf("maxEvents=1 got len=%d hasMore=%v truncated=%v, want len=1 hasMore=true truncated=false",
			len(maxEvtRes.Events), maxEvtRes.HasMore, maxEvtRes.Truncated)
	}
}

func changeEventBatchManager(t *testing.T, count int, spacing time.Duration, extraAttribute string) (*Manager, string) {
	t.Helper()
	start := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	series := make([]map[string]any, count)
	for i := range series {
		series[i] = map[string]any{
			"metric": map[string]any{
				"event_name": fmt.Sprintf("deploy-%03d", i), "event_state": "start", "service_name": "checkout", "env": "prod",
				"note": extraAttribute,
			},
			"values": [][]any{{float64(start.Add(time.Duration(i) * spacing).Unix()), "1"}},
		}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(series)
	}))
	t.Cleanup(upstream.Close)

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	mgr.SetClockForTests(func() time.Time { return start.Add(time.Hour) })
	cursor, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, SinceMs: start.Add(-time.Second).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	return mgr, cursor
}

// pollAllPages follows returned cursors until a result is complete and
// returns every delivered occurrence in order.
func pollAllPages(t *testing.T, mgr *Manager, name, cursor string, maxPolls int) []EventOccurrence {
	t.Helper()
	var delivered []EventOccurrence
	largest := 0
	for page := range maxPolls {
		result, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: name, Cursor: &cursor})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		largest = max(largest, len(body))
		if len(body) > 32*1024 {
			t.Fatalf("page %d = %d bytes, want at most 32 KiB", page, len(body))
		}
		delivered = append(delivered, result.Events...)
		if !result.Truncated && !result.HasMore {
			t.Logf("%d events in %d polls, largest page %d bytes", len(delivered), page+1, largest)
			return delivered
		}
		cursor = *result.Cursor
	}
	t.Fatalf("still incomplete after %d polls", maxPolls)
	return nil
}

// assertResumesAfterLastEvent checks that a size-capped page's cursor for a current-state source resumes after its last event and carries the rest of the batch.
func assertResumesAfterLastEvent(t *testing.T, mgr *Manager, result *PollEventsResult) {
	t.Helper()
	last := result.Events[len(result.Events)-1]
	state, err := mgr.decodeIssuedCursor(*result.Cursor, last.Name)
	if err != nil {
		t.Fatal(err)
	}
	if state.LastID != last.EventID || state.Deferred == nil || len(state.Deferred.Events) == 0 {
		t.Fatalf("cursor last ID = %q, deferred = %v, want resume after %q with deferred events", state.LastID, state.Deferred != nil, last.EventID)
	}
}

func TestPollResultStaysUnderResponseBound(t *testing.T) {
	mgr, cursor := changeEventBatchManager(t, 60, 0, "")
	result, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > 32*1024 {
		t.Fatalf("result = %d bytes, want at most 32 KiB", len(body))
	}
	// Nothing is lost on a size-capped page, so the client polls again instead of backfilling.
	if !result.Truncated || result.Meta["truncationReason"] != "size_capped" {
		t.Fatalf("truncated = %v, meta = %v, want size_capped", result.Truncated, result.Meta)
	}
	if _, ok := result.Meta["backfillTool"]; ok {
		t.Fatalf("meta = %v, want no backfillTool", result.Meta)
	}
	if hint, _ := result.Meta["hint"].(string); !strings.Contains(hint, "poll again with the returned cursor") || strings.Contains(hint, "omitted") {
		t.Fatalf("hint = %q, want a poll-again hint", hint)
	}
	if len(result.Events) < 1 || len(result.Events) >= 60 {
		t.Fatalf("events = %d, want 1..59", len(result.Events))
	}
	if *result.Cursor != *result.Events[len(result.Events)-1].Cursor {
		t.Fatal("result cursor is not the last returned event's cursor")
	}
}

func TestPollPagesThroughByteCappedBatchesWithoutLossOrRepeat(t *testing.T) {
	mgr, cursor := changeEventBatchManager(t, 60, 0, "")
	delivered := pollAllPages(t, mgr, EventChangeEventRecorded, cursor, 20)

	seen := map[string]bool{}
	names := map[any]bool{}
	for i, event := range delivered {
		if seen[event.EventID] {
			t.Fatalf("event %s delivered twice", event.EventID)
		}
		seen[event.EventID] = true
		names[event.Data["event_name"]] = true
		if i > 0 && compareOccurrencePosition(delivered[i-1].Timestamp, delivered[i-1].EventID, event.Timestamp, event.EventID) > 0 {
			t.Fatalf("event %d is out of position order", i)
		}
	}
	for i := range 60 {
		if name := fmt.Sprintf("deploy-%03d", i); !names[name] {
			t.Fatalf("%s never delivered", name)
		}
	}
	if len(delivered) != 60 {
		t.Fatalf("delivered = %d, want 60", len(delivered))
	}
}

func TestPollPagesThroughByteCappedAlertBatchesWithoutLossOrRepeat(t *testing.T) {
	rules := make([]map[string]any, 60)
	state := make(map[string]string, len(rules))
	for i := range rules {
		id := fmt.Sprintf("rule-%03d", i)
		state[id] = "normal"
		rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	delivered := pollAllPages(t, mgr, EventAlertStateChanged, cursor, 20)

	seen := map[any]bool{}
	for _, event := range delivered {
		if seen[event.Data["rule_id"]] {
			t.Fatalf("%v delivered twice", event.Data["rule_id"])
		}
		seen[event.Data["rule_id"]] = true
	}
	if len(seen) != len(rules) {
		t.Fatalf("delivered rules = %d, want %d", len(seen), len(rules))
	}
}

func TestPollBoundedDeliversObservedAlertsAfterUpstreamRecovers(t *testing.T) {
	var recovered atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state := "firing"
		if recovered.Load() {
			state = "normal"
		}
		rules := make([]map[string]any, 60)
		for i := range rules {
			id := fmt.Sprintf("rule-%03d", i)
			rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": state, "last_fired_at": 1765965600, "alerts": []any{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	state := map[string]string{}
	for i := range 60 {
		state[fmt.Sprintf("rule-%03d", i)] = "normal"
	}
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	first, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Truncated || len(first.Events) >= 60 {
		t.Fatalf("events = %d, truncated = %v, want a size-cut first page", len(first.Events), first.Truncated)
	}
	assertResumesAfterLastEvent(t, mgr, first)
	// The rules recover before the client polls again; the firing transitions the server already observed must still arrive.
	recovered.Store(true)
	delivered := append(first.Events, pollAllPages(t, mgr, EventAlertStateChanged, *first.Cursor, 20)...)

	firing := map[any]bool{}
	for _, event := range delivered {
		if event.Data["state"] != "firing" {
			continue
		}
		if firing[event.Data["rule_id"]] {
			t.Fatalf("%v firing delivered twice", event.Data["rule_id"])
		}
		firing[event.Data["rule_id"]] = true
	}
	if len(firing) != 60 {
		t.Fatalf("delivered %d of 60 observed firing transitions", len(firing))
	}
}

func TestDeferredAlertsSurviveResumeFromAnyEventCursor(t *testing.T) {
	// Stream and webhook delivery drain a deferred batch with Poll and hand out per-event cursors;
	// a stream that disconnects, or a webhook that fails, after one event resumes from that event's cursor.
	deliverOne := map[string]func(t *testing.T, mgr *Manager, cursor string) EventOccurrence{
		"stream": func(t *testing.T, mgr *Manager, cursor string) EventOccurrence {
			drained, err := mgr.Poll(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
			if err != nil {
				t.Fatal(err)
			}
			return drained.Events[0]
		},
		"webhook": func(t *testing.T, mgr *Manager, cursor string) EventOccurrence {
			store := &failingDeliveryStore{failAt: 2, record: SubscriptionRecord{
				ID: "sub", EventName: EventAlertStateChanged, Cursor: cursor, AuthorizationContext: sealedTestToken(t, mgr, "", ""),
			}}
			mgr.SetSubscriptionStoreForTests(store)
			if err := mgr.DispatchWebhooksOnce(context.Background()); err == nil || store.deliveries != 2 {
				t.Fatalf("deliveries = %d, err = %v, want the second delivery to fail", store.deliveries, err)
			}
			// The API keeps the cursor of each delivered event, so the subscription resumes after the first.
			first := store.delivered[0]
			first.Cursor = &store.deliverCursors[0]
			return first
		},
	}
	for mode, resume := range deliverOne {
		for _, recover := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recover=%v", mode, recover), func(t *testing.T) {
				testDeferredAlertsSurviveResume(t, recover, resume)
			})
		}
	}
}

func testDeferredAlertsSurviveResume(t *testing.T, recover bool, deliverOne func(t *testing.T, mgr *Manager, cursor string) EventOccurrence) {
	var recovered atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		state := "firing"
		if recovered.Load() {
			state = "normal"
		}
		rules := make([]map[string]any, 60)
		for i := range rules {
			id := fmt.Sprintf("rule-%03d", i)
			rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": state, "last_fired_at": 1765965600, "alerts": []any{}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	state := map[string]string{}
	for i := range 60 {
		state[fmt.Sprintf("rule-%03d", i)] = "normal"
	}
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	first, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Truncated || len(first.Events) >= 60 {
		t.Fatalf("events = %d, truncated = %v, want a size-cut first page", len(first.Events), first.Truncated)
	}
	recovered.Store(recover)
	one := deliverOne(t, mgr, *first.Cursor)
	delivered := append(append([]EventOccurrence{}, first.Events...), one)
	delivered = append(delivered, pollAllPages(t, mgr, EventAlertStateChanged, *one.Cursor, 30)...)

	firing := map[any]bool{}
	for _, event := range delivered {
		if event.Data["state"] != "firing" {
			continue
		}
		if firing[event.Data["rule_id"]] {
			t.Fatalf("%v firing delivered twice", event.Data["rule_id"])
		}
		firing[event.Data["rule_id"]] = true
	}
	if len(firing) != 60 {
		t.Fatalf("delivered %d of 60 observed firing transitions", len(firing))
	}
}

func TestPollReturnsSingleOversizedOccurrence(t *testing.T) {
	mgr, cursor := changeEventBatchManager(t, 2, 0, strings.Repeat("x", 40*1024))
	result, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Events) != 1 || !result.Truncated {
		t.Fatalf("events = %d, truncated = %v, want 1 event and truncated", len(result.Events), result.Truncated)
	}
}

func TestPollBoundedSetsHasMoreAndPreservesTruncationMetaWhenSizeCut(t *testing.T) {
	mgr, cursor := changeEventBatchManager(t, maxPollOccurrences+20, time.Second, "")
	params := &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor}
	uncapped, err := mgr.Poll(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	bounded, err := mgr.PollBounded(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if len(bounded.Events) >= maxPollOccurrences || !bounded.Truncated || !bounded.HasMore {
		t.Fatalf("events = %d, truncated = %v, hasMore = %v, want a size-cut page with hasMore", len(bounded.Events), bounded.Truncated, bounded.HasMore)
	}
	if uncapped.Truncated || !uncapped.HasMore || uncapped.Meta != nil {
		t.Fatalf("uncapped = (truncated=%v hasMore=%v meta=%v), want hasMore without truncation", uncapped.Truncated, uncapped.HasMore, uncapped.Meta)
	}
	if bounded.Meta["truncationReason"] != "size_capped" {
		t.Fatalf("meta = %v, want size_capped", bounded.Meta)
	}
	if *bounded.Cursor != *bounded.Events[len(bounded.Events)-1].Cursor {
		t.Fatal("result cursor is not the last returned event's cursor")
	}

	maxAgeRes, err := mgr.PollBounded(context.Background(), &PollEventsParams{
		Name:     EventChangeEventRecorded,
		Cursor:   &cursor,
		MaxAgeMs: int64((30 * time.Minute).Milliseconds()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !maxAgeRes.Truncated || maxAgeRes.Meta["truncationReason"] != "max_age" {
		t.Fatalf("size-cut + maxAgeMs meta = %v, want max_age preserved", maxAgeRes.Meta)
	}
}

func TestPollBoundedDrainsLongHistoryWithinResponseBound(t *testing.T) {
	for _, tc := range []struct {
		name    string
		count   int
		spacing time.Duration
	}{
		{"100 distinct timestamps", 100, time.Second},
		{"501 distinct timestamps", 501, time.Second},
		{"501 identical timestamps", 501, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, cursor := changeEventBatchManager(t, tc.count, tc.spacing, "")
			delivered := pollAllPages(t, mgr, EventChangeEventRecorded, cursor, 600)
			seen := map[string]bool{}
			for _, event := range delivered {
				seen[event.EventID] = true
			}
			if len(delivered) != tc.count || len(seen) != tc.count {
				t.Fatalf("delivered = %d, unique = %d, want %d", len(delivered), len(seen), tc.count)
			}
		})
	}
}

func TestRunStreamChangelogMaxAgeNeverDeliversSkippedEntry(t *testing.T) {
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		maxAgeMs int64
		want     []string
	}{
		{name: "unbounded", want: []string{"Old entry", "Fresh entry"}},
		{name: "bounded", maxAgeMs: (5 * time.Minute).Milliseconds(), want: []string{"Fresh entry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChangelogFixture(t, base)
			f.items = []string{
				changelogItem("changelog/old", "Old entry", base.Add(-10*time.Minute)),
				changelogItem("changelog/fresh", "Fresh entry", base.Add(-time.Minute)),
			}
			f.mgr.SetStreamTimingForTests(1, 1)
			cursor, err := encodeCursor(cursorState{
				Event: EventChangelogPublished, SinceMs: base.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
			}, f.mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}

			// Later polls run every millisecond; an un-folded skipped changelog entry
			// would reappear after "Fresh entry" before the deadline.
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
			defer cancel()
			sender := &recordingSender{}
			if _, err := RunStream(ctx, f.mgr, &StreamEventsParams{
				Name: EventChangelogPublished, Cursor: &cursor, MaxAgeMs: tc.maxAgeMs,
			}, &cancelAfterEventsSender{sender: sender, cancel: cancel, count: 2}); err != nil {
				t.Fatal(err)
			}

			var got []string
			sender.mu.Lock()
			for i, method := range sender.events {
				if method == NotifyEvent {
					got = append(got, sender.params[i].(EventOccurrence).Data["title"].(string))
				}
			}
			sender.mu.Unlock()
			if !slices.Equal(got, tc.want) {
				t.Fatalf("delivered %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPollChangelogMaxAgeSkipsAcrossPerEventAndCappedCursors(t *testing.T) {
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	f := newChangelogFixture(t, base)
	f.items = []string{
		changelogItem("changelog/old", "Old entry", base.Add(-10*time.Minute)),
		changelogItem("changelog/fresh-1", "Fresh 1", base.Add(-2*time.Minute)),
		changelogItem("changelog/fresh-2", "Fresh 2", base.Add(-time.Minute)),
	}
	cursor, err := encodeCursor(cursorState{
		Event: EventChangelogPublished, SinceMs: base.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
	}, f.mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}
	maxAgeMs := (5 * time.Minute).Milliseconds()

	capped, err := f.mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangelogPublished, Cursor: &cursor, MaxAgeMs: maxAgeMs, MaxEvents: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !capped.Truncated || !capped.HasMore || len(capped.Events) != 1 || capped.Events[0].Data["title"] != "Fresh 1" {
		t.Fatalf("capped = (truncated=%v hasMore=%v events=%d), want Fresh 1", capped.Truncated, capped.HasMore, len(capped.Events))
	}
	for name, next := range map[string]*string{"batch cursor": capped.Cursor, "event cursor": capped.Events[0].Cursor} {
		nextRes := f.poll(t, next)
		if len(nextRes.Events) != 1 || nextRes.Events[0].Data["title"] != "Fresh 2" {
			t.Fatalf("%s delivered %+v, want only Fresh 2", name, nextRes.Events)
		}
		tail := f.poll(t, nextRes.Cursor)
		if len(tail.Events) != 0 {
			t.Fatalf("%s tail delivered %+v, want 0", name, tail.Events)
		}
	}

	uncapped, err := f.mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangelogPublished, Cursor: &cursor, MaxAgeMs: maxAgeMs,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(uncapped.Events) != 2 {
		t.Fatalf("uncapped events = %d, want 2", len(uncapped.Events))
	}
	afterUncapped := f.poll(t, uncapped.Cursor)
	if len(afterUncapped.Events) != 0 {
		t.Fatalf("after uncapped delivered %+v, want 0", afterUncapped.Events)
	}
}

func TestPollChangeEventMaxAgeAllSkippedAdvancesTerminalCursor(t *testing.T) {
	base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"metric": map[string]any{"event_name": "deploy-old", "event_state": "start", "service_name": "api", "env": "prod"}, "values": [][]any{{float64(base.Add(-10 * time.Minute).Unix()), "1"}}},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetClockForTests(func() time.Time { return base })
	cursor, err := encodeCursor(cursorState{
		Event: EventChangeEventRecorded, SinceMs: base.Add(-15 * time.Minute).UnixMilli(), State: map[string]string{},
	}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	first, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, Cursor: &cursor, MaxAgeMs: (5 * time.Minute).Milliseconds(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Events) != 0 || !first.Truncated || first.Meta["truncationReason"] != "max_age" {
		t.Fatalf("first = (events=%d truncated=%v meta=%v), want 0 events and max_age", len(first.Events), first.Truncated, first.Meta)
	}

	second, err := mgr.Poll(context.Background(), &PollEventsParams{
		Name: EventChangeEventRecorded, Cursor: first.Cursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Events) != 0 {
		t.Fatalf("second poll replayed skipped change event: %+v", second.Events)
	}
}

func TestPollBoundedHonorsMaxEventsWhenResumingDeferred(t *testing.T) {
	rules := make([]map[string]any, 60)
	state := make(map[string]string, len(rules))
	for i := range rules {
		id := fmt.Sprintf("rule-%03d", i)
		state[id] = "normal"
		rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"timestamp": 1765965600, "window": 900, "alert_rules": rules})
	}))
	defer upstream.Close()

	mgr := NewManager(upstream.Client(), testConfig(upstream.URL), nil)
	cursor, err := encodeCursor(cursorState{Event: EventAlertStateChanged, SinceMs: time.Now().Add(-time.Minute).UnixMilli(), State: state}, mgr.cursorKey)
	if err != nil {
		t.Fatal(err)
	}

	first, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Truncated || !first.HasMore || len(first.Events) >= 60 {
		t.Fatalf("first = (events=%d truncated=%v hasMore=%v), want size-cut page with hasMore", len(first.Events), first.Truncated, first.HasMore)
	}

	next, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: first.Cursor, MaxEvents: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Events) != 2 || !next.HasMore || next.Truncated {
		t.Fatalf("resumed maxEvents=2 = (events=%d hasMore=%v truncated=%v), want 2 events, hasMore=true, truncated=false",
			len(next.Events), next.HasMore, next.Truncated)
	}

	delivered := append(append([]EventOccurrence{}, first.Events...), next.Events...)
	delivered = append(delivered, pollAllPages(t, mgr, EventAlertStateChanged, *next.Cursor, 30)...)
	seen := map[any]bool{}
	for _, ev := range delivered {
		if seen[ev.Data["rule_id"]] {
			t.Fatalf("duplicate rule %v", ev.Data["rule_id"])
		}
		seen[ev.Data["rule_id"]] = true
	}
	if len(seen) != 60 {
		t.Fatalf("delivered %d unique rules, want 60", len(seen))
	}
}

func TestManagerReadOnlyWebhookMutationsReturnUnsupported(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	}))
	defer upstream.Close()

	cfg := testConfig(upstream.URL)
	cfg.ToolFilter.ReadOnly = true
	mgr := NewManager(upstream.Client(), cfg, nil)

	_, subErr := mgr.Subscribe(context.Background(), &SubscribeEventsParams{
		Name:     EventAlertStateChanged,
		Delivery: DeliveryConfig{Mode: DeliveryModeWebhook, URL: "https://example.com/webhook"},
	})
	_, unsubErr := mgr.Unsubscribe(context.Background(), &UnsubscribeEventsParams{ID: "sub-1"})

	for name, err := range map[string]error{"Subscribe": subErr, "Unsubscribe": unsubErr} {
		var rpcErr *jsonrpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != CodeUnsupported {
			t.Fatalf("%s error = %v, want code %d", name, err, CodeUnsupported)
		}
		var data struct {
			Feature          string   `json:"feature"`
			FallbackDelivery []string `json:"fallbackDelivery"`
			Hint             string   `json:"hint"`
		}
		if err := json.Unmarshal(rpcErr.Data, &data); err != nil {
			t.Fatalf("%s error data = %s, unmarshal failed: %v", name, rpcErr.Data, err)
		}
		if data.Feature != DeliveryModeWebhook {
			t.Fatalf("%s feature = %q, want %q", name, data.Feature, DeliveryModeWebhook)
		}
		if !slices.Equal(data.FallbackDelivery, []string{DeliveryModePoll, DeliveryModePush}) {
			t.Fatalf("%s fallbackDelivery = %v, want [poll push]", name, data.FallbackDelivery)
		}
		if data.Hint == "" {
			t.Fatalf("%s hint is empty, want actionable guidance", name)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream HTTP calls in read-only mode, got %d", hits.Load())
	}
}

func TestRunStreamSpecConformance(t *testing.T) {
	t.Run("request_id_nested_error_no_terminated_on_cancel_and_heartbeat_clamp", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) >= 2 {
				http.Error(w, "upstream down", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
			})
		}))
		defer srv.Close()

		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetStreamTimingForTests(50, 10)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		sender := &recordingSender{}
		const reqID = "stream-req-42"
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			HeartbeatMs:    10,
			SubscriptionID: reqID,
		}, &cancelOnMethodSender{recordingSender: sender, cancel: cancel, method: NotifyError, count: 1}); err != nil {
			t.Fatal(err)
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		if len(sender.events) < 2 {
			t.Fatalf("events = %v, want active and error", sender.events)
		}
		if sender.events[0] != NotifyActive {
			t.Fatalf("first method = %q, want %q", sender.events[0], NotifyActive)
		}
		active := sender.params[0].(ActiveNotificationParams)
		if active.Meta[SubscriptionIDMetaKey] != reqID {
			t.Fatalf("active subscriptionId = %v, want %q", active.Meta[SubscriptionIDMetaKey], reqID)
		}
		if active.HeartbeatMs < 50 {
			t.Fatalf("active heartbeatMs = %d, want clamped >= 50", active.HeartbeatMs)
		}
		sawError := false
		for i, method := range sender.events {
			switch method {
			case NotifyError:
				sawError = true
				errParams := sender.params[i].(ErrorNotificationParams)
				if errParams.Error.Code == 0 || errParams.Error.Message == "" {
					t.Fatalf("error params = %+v, want nested error.code and error.message", errParams)
				}
				if errParams.Meta[SubscriptionIDMetaKey] != reqID {
					t.Fatalf("error subscriptionId = %v, want %q", errParams.Meta[SubscriptionIDMetaKey], reqID)
				}
			case NotifyTerminated:
				t.Fatalf("client cancel must not emit %s, got events=%v", NotifyTerminated, sender.events)
			}
		}
		if !sawError {
			t.Fatalf("events = %v, want %s", sender.events, NotifyError)
		}
	})

	t.Run("mid_stream_auth_revoked_emits_terminated_with_error", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) >= 2 {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
			})
		}))
		defer srv.Close()

		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetStreamTimingForTests(10, 1000)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		sender := &recordingSender{}
		res, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: "auth-req-9",
		}, sender)
		if err != nil {
			t.Fatalf("RunStream err = %v, want nil with terminated notification", err)
		}
		if res.ResultType != "complete" {
			t.Fatalf("resultType = %q, want complete", res.ResultType)
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		if len(sender.events) != 2 || sender.events[0] != NotifyActive || sender.events[1] != NotifyTerminated {
			t.Fatalf("events = %v, want [active terminated]", sender.events)
		}
		term := sender.params[1].(TerminatedNotificationParams)
		if term.Error.Code != CodeForbidden || term.Error.Message == "" {
			t.Fatalf("terminated error = %+v, want code %d and message", term.Error, CodeForbidden)
		}
		if term.Meta[SubscriptionIDMetaKey] != "auth-req-9" {
			t.Fatalf("terminated subscriptionId = %v, want auth-req-9", term.Meta[SubscriptionIDMetaKey])
		}
	})

	t.Run("mid_stream_batch_capped_does_not_emit_active", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			n := calls.Add(1)
			rules := []map[string]any{}
			if n >= 2 {
				for i := range maxPollOccurrences + 2 {
					rules = append(rules, map[string]any{
						"alert_group_id": "ag",
						"rule_id":        fmt.Sprintf("r-%03d", i),
						"rule_name":      "Rule",
						"state":          "firing",
						"alerts":         []any{},
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": rules,
			})
		}))
		defer srv.Close()

		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetStreamTimingForTests(10, 1000)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		sender := &recordingSender{}
		canceling := &cancelAfterEventsSender{sender: sender, cancel: cancel, count: 1}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: int64(7),
		}, canceling); err != nil {
			t.Fatal(err)
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		activeCount := 0
		for _, method := range sender.events {
			if method == NotifyActive {
				activeCount++
			}
		}
		if activeCount != 1 {
			t.Fatalf("events=%v activeCount=%d, want 1 (batch_capped must not emit mid-stream active)", sender.events, activeCount)
		}
	})

	t.Run("mid_stream_state_overflow_emits_active_with_truncated_true", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			n := calls.Add(1)
			rules := []map[string]any{}
			if n >= 2 {
				for i := range maxStateEntries + 5 {
					rules = append(rules, map[string]any{
						"alert_group_id": "ag",
						"rule_id":        fmt.Sprintf("r-%04d", i),
						"rule_name":      "Rule",
						"state":          "firing",
						"alerts":         []any{},
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": rules,
			})
		}))
		defer srv.Close()

		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetStreamTimingForTests(10, 1000)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		sender := &recordingSender{}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: int64(8),
		}, &cancelOnMethodSender{recordingSender: sender, cancel: cancel, method: NotifyActive, count: 2}); err != nil {
			t.Fatal(err)
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		activeCount := 0
		sawTruncatedActive := false
		for i, method := range sender.events {
			if method == NotifyActive {
				activeCount++
				ap := sender.params[i].(ActiveNotificationParams)
				if ap.Meta[SubscriptionIDMetaKey] != int64(8) {
					t.Fatalf("active subscriptionId = %v, want 8", ap.Meta[SubscriptionIDMetaKey])
				}
				if i > 0 && ap.Truncated {
					sawTruncatedActive = true
				}
			}
		}
		if activeCount < 2 || !sawTruncatedActive {
			t.Fatalf("events=%v activeCount=%d sawTruncatedActive=%v, want mid-stream active(truncated=true)", sender.events, activeCount, sawTruncatedActive)
		}
	})

	t.Run("mid_stream_overflow_active_carries_recovery_cursor", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			rules      int
			wantActive int
		}{
			{name: "under_cap", rules: maxStateEntries - 1, wantActive: 1},
			{name: "over_cap", rules: maxStateEntries + 1, wantActive: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var calls atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					rules := []map[string]any{}
					if calls.Add(1) >= 2 {
						for i := range tc.rules {
							rules = append(rules, map[string]any{
								"alert_group_id": "ag",
								"rule_id":        fmt.Sprintf("r-%04d", i),
								"rule_name":      "Rule",
								"state":          "normal",
								"alerts":         []any{},
							})
						}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"timestamp": 1765965600, "window": 900, "alert_rules": rules,
					})
				}))
				defer srv.Close()

				var clockTicks atomic.Int64
				base := time.Unix(1765965600, 0).UTC()
				mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
				mgr.SetClockForTests(func() time.Time {
					return base.Add(time.Duration(clockTicks.Add(1)) * 25 * time.Millisecond)
				})
				mgr.SetStreamTimingForTests(10, 40)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()

				sender := &recordingSender{}
				if _, err := RunStream(ctx, mgr, &StreamEventsParams{
					Name:           EventAlertStateChanged,
					SubscriptionID: "overflow-cursor-1",
				}, &cancelOnMethodSender{recordingSender: sender, cancel: cancel, method: NotifyHeartbeat, count: 2}); err != nil {
					t.Fatal(err)
				}

				sender.mu.Lock()
				defer sender.mu.Unlock()
				var actives []ActiveNotificationParams
				for i, method := range sender.events {
					if method == NotifyActive {
						actives = append(actives, sender.params[i].(ActiveNotificationParams))
					}
				}
				if len(actives) != tc.wantActive {
					t.Fatalf("events=%v active=%d, want %d", sender.events, len(actives), tc.wantActive)
				}
				if tc.wantActive < 2 {
					return
				}
				initial, gap := actives[0].Cursor, actives[1].Cursor
				if initial == nil || gap == nil {
					t.Fatalf("active cursors = %v, %v, want both set", initial, gap)
				}
				if *gap == *initial {
					t.Fatalf("gap active cursor = %q, want a fresh recovery cursor, not the initial one", *gap)
				}
			})
		}
	})

	t.Run("mid_stream_cursor_expiry_advances_cursor_and_delivers_next_alert", func(t *testing.T) {
		var expired, fireAlert atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			state := "normal"
			if fireAlert.Load() {
				state = "firing"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600,
				"window":    900,
				"alert_rules": []map[string]any{{
					"alert_group_id": "ag-exp",
					"rule_id":        "r-exp",
					"rule_name":      "Expiry Rule",
					"state":          state,
					"alerts":         []any{},
				}},
			})
		}))
		defer srv.Close()

		base := time.Unix(1765965600, 0).UTC()
		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetClockForTests(func() time.Time {
			if expired.Load() {
				return base.Add(25 * time.Hour)
			}
			return base
		})
		mgr.SetStreamTimingForTests(10, 5000)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		sender := &recordingSender{}
		hook := &callbackSender{
			recordingSender: sender,
			onSend: func(method string, _ any) {
				if method == NotifyActive {
					if !expired.Load() {
						expired.Store(true)
					} else {
						fireAlert.Store(true)
					}
				} else if method == NotifyEvent {
					cancel()
				}
			},
		}
		res, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: "expiry-req-1",
		}, hook)
		if err != nil {
			t.Fatal(err)
		}
		if res.Meta[SubscriptionIDMetaKey] != "expiry-req-1" {
			t.Fatalf("result _meta[%s] = %v, want expiry-req-1", SubscriptionIDMetaKey, res.Meta[SubscriptionIDMetaKey])
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		activeCount, eventCount := 0, 0
		for i, method := range sender.events {
			switch method {
			case NotifyActive:
				activeCount++
				if i > 0 && !sender.params[i].(ActiveNotificationParams).Truncated {
					t.Fatalf("mid-stream active must be truncated=true, got %+v", sender.params[i])
				}
			case NotifyEvent:
				eventCount++
			}
		}
		if activeCount != 2 || eventCount != 1 {
			t.Fatalf("events=%v activeCount=%d eventCount=%d, want 2 active and 1 alert event", sender.events, activeCount, eventCount)
		}
	})

	t.Run("steady_state_overflow_sends_no_repeated_active_and_heartbeats_continue", func(t *testing.T) {
		rules := make([]map[string]any, 0, maxStateEntries+5)
		for i := range maxStateEntries + 5 {
			rules = append(rules, map[string]any{
				"alert_group_id": "ag",
				"rule_id":        fmt.Sprintf("r-%04d", i),
				"rule_name":      "Rule",
				"state":          "firing",
				"alerts":         []any{},
			})
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": rules,
			})
		}))
		defer srv.Close()

		var clockTicks atomic.Int64
		base := time.Unix(1765965600, 0).UTC()
		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetClockForTests(func() time.Time {
			return base.Add(time.Duration(clockTicks.Add(1)) * 25 * time.Millisecond)
		})
		mgr.SetStreamTimingForTests(10, 40)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		sender := &recordingSender{}
		res, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: "overflow-req-1",
		}, &cancelOnMethodSender{recordingSender: sender, cancel: cancel, method: NotifyHeartbeat, count: 2})
		if err != nil {
			t.Fatal(err)
		}
		if res.Meta[SubscriptionIDMetaKey] != "overflow-req-1" {
			t.Fatalf("result _meta[%s] = %v, want overflow-req-1", SubscriptionIDMetaKey, res.Meta[SubscriptionIDMetaKey])
		}

		sender.mu.Lock()
		defer sender.mu.Unlock()
		activeCount, heartbeatCount := 0, 0
		for _, method := range sender.events {
			switch method {
			case NotifyActive:
				activeCount++
			case NotifyHeartbeat:
				heartbeatCount++
			}
		}
		if activeCount != 1 || heartbeatCount < 2 {
			t.Fatalf("events=%v activeCount=%d heartbeatCount=%d, want 1 active and >=2 heartbeats", sender.events, activeCount, heartbeatCount)
		}
	})

	t.Run("mid_stream_overflow_gap_with_events_reconnect_recovers_batch", func(t *testing.T) {
		const totalRules = maxStateEntries + 5
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			rules := []map[string]any{}
			if calls.Add(1) >= 2 {
				for i := range totalRules {
					rules = append(rules, map[string]any{
						"alert_group_id": "ag",
						"rule_id":        fmt.Sprintf("r-%04d", i),
						"rule_name":      "Rule",
						"state":          "firing",
						"alerts":         []any{},
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"timestamp": 1765965600, "window": 900, "alert_rules": rules,
			})
		}))
		defer srv.Close()

		mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
		mgr.SetStreamTimingForTests(10, 5000)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		var gapCursor *string
		var activeSeen atomic.Int32
		sender := &recordingSender{}
		hook := &callbackSender{
			recordingSender: sender,
			onSend: func(method string, params any) {
				if method == NotifyActive && activeSeen.Add(1) == 2 {
					ap := params.(ActiveNotificationParams)
					gapCursor = ap.Cursor
					cancel()
				}
			},
		}
		if _, err := RunStream(ctx, mgr, &StreamEventsParams{
			Name:           EventAlertStateChanged,
			SubscriptionID: "gap-reconnect-1",
		}, hook); err != nil {
			t.Fatal(err)
		}
		if gapCursor == nil {
			t.Fatalf("did not capture mid-stream gap cursor")
		}

		// Reconnect from the gap active frame's cursor and drain all pages.
		received := map[string]struct{}{}
		reconnectCursor := gapCursor
		for range 10 {
			polled, err := mgr.Poll(context.Background(), &PollEventsParams{
				Name:   EventAlertStateChanged,
				Cursor: reconnectCursor,
			})
			if err != nil {
				t.Fatalf("reconnect Poll failed: %v", err)
			}
			for _, ev := range polled.Events {
				if id, ok := ev.Data["rule_id"].(string); ok {
					received[id] = struct{}{}
				}
			}
			reconnectCursor = polled.Cursor
			if len(polled.Events) == 0 {
				break
			}
		}
		if len(received) != totalRules {
			t.Fatalf("recovered %d of %d firing rules after reconnecting from gap frame cursor", len(received), totalRules)
		}
	})
}

type callbackSender struct {
	*recordingSender
	onSend func(method string, params any)
}

func (c *callbackSender) SendNotification(ctx context.Context, method string, params any) error {
	if err := c.recordingSender.SendNotification(ctx, method, params); err != nil {
		return err
	}
	if c.onSend != nil {
		c.onSend(method, params)
	}
	return nil
}

// cancelOnMethodSender records notifications and cancels the stream once method has been
// sent count times, so tests stop on the signal they wait for rather than a wall-clock budget.
type cancelOnMethodSender struct {
	*recordingSender
	cancel context.CancelFunc
	method string
	count  int
}

func (s *cancelOnMethodSender) SendNotification(ctx context.Context, method string, params any) error {
	if err := s.recordingSender.SendNotification(ctx, method, params); err != nil {
		return err
	}
	seen := 0
	for _, sent := range s.snapshot() {
		if sent == s.method {
			seen++
		}
	}
	if seen >= s.count {
		s.cancel()
	}
	return nil
}

func upstreamError(status int) error {
	return utils.NewUpstreamHTTPError(&http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(""))}, "events poll")
}

func TestTerminalStreamError(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		terminal bool
		code     int64
	}{
		{"upstream 401", upstreamError(http.StatusUnauthorized), true, CodeForbidden},
		{"upstream 403", upstreamError(http.StatusForbidden), true, CodeForbidden},
		{"upstream 502 is transient", upstreamError(http.StatusBadGateway), false, 0},
		{"upstream 429 is transient", upstreamError(http.StatusTooManyRequests), false, 0},
		{"forbidden", NewEventsError(CodeForbidden, "no", nil), true, CodeForbidden},
		{"not found", NewEventsError(CodeNotFound, "gone", nil), true, CodeNotFound},
		{"unsupported", NewEventsError(CodeUnsupported, "no push", nil), true, CodeUnsupported},
		{"unauthorized caller token", &jsonrpc.Error{Code: CodeUnauthorized, Message: "token expired"}, true, CodeUnauthorized},
		{"resource exhausted is transient", NewEventsError(CodeResourceExhausted, "slow down", nil), false, 0},
		{"internal error is transient", &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "boom"}, false, 0},
		{"wrapped forbidden", fmt.Errorf("poll: %w", NewEventsError(CodeForbidden, "no", nil)), true, CodeForbidden},
		{"plain error is transient", errors.New("dial tcp: refused"), false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			detail, terminal := terminalStreamError(tt.err)
			if terminal != tt.terminal || detail.Code != tt.code {
				t.Fatalf("terminalStreamError = (%+v, %v), want code %d terminal %v", detail, terminal, tt.code, tt.terminal)
			}
			if terminal && detail.Message == "" {
				t.Fatalf("terminal detail has no message: %+v", detail)
			}
		})
	}
}

func TestPollBoundedDoesNotMutateSharedPollResult(t *testing.T) {
	mgr, cursor := changeEventBatchManager(t, 60, 0, "")
	params := &PollEventsParams{Name: EventChangeEventRecorded, Cursor: &cursor}
	marshal := func(result *PollEventsResult) string {
		t.Helper()
		body, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	shared, err := mgr.Poll(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	full := marshal(shared)

	// Hand PollBounded the very result a concurrent Poll caller would hold.
	done := make(chan struct{})
	close(done)
	key := pollFlightKey(pollFlightInput{name: params.Name, args: map[string]any{}, cursor: cursor})
	mgr.inflight[key] = &inflightPoll{done: done, result: shared}
	bounded, err := mgr.PollBounded(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	delete(mgr.inflight, key)
	if len(bounded.Events) >= len(shared.Events) || !bounded.Truncated {
		t.Fatalf("bounded events = %d of %d, truncated = %v", len(bounded.Events), len(shared.Events), bounded.Truncated)
	}
	if marshal(shared) != full {
		t.Fatal("PollBounded changed the shared Poll result")
	}

	again, err := mgr.Poll(context.Background(), params)
	if err != nil {
		t.Fatal(err)
	}
	if again.Truncated || len(again.Events) != 60 || marshal(again) != full {
		t.Fatalf("Poll after PollBounded: events = %d, truncated = %v", len(again.Events), again.Truncated)
	}
}

type failingTerminatedSender struct{ recordingSender }

func (s *failingTerminatedSender) SendNotification(ctx context.Context, method string, params any) error {
	if method == NotifyTerminated {
		return errors.New("connection closed")
	}
	return s.recordingSender.SendNotification(ctx, method, params)
}

func TestRunStreamReturnsTerminatedSendFailure(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) >= 2 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"timestamp": 1765965600, "window": 900, "alert_rules": []any{},
		})
	}))
	defer srv.Close()

	mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
	mgr.SetStreamTimingForTests(10, 1000)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	_, err := RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged}, &failingTerminatedSender{})
	if err == nil || !strings.Contains(err.Error(), "connection closed") {
		t.Fatalf("RunStream err = %v, want the terminated send failure", err)
	}
}

func TestCountLimitedPollThenStreamKeepsPendingEvents(t *testing.T) {
	for _, limit := range []int{0, 20} {
		t.Run(fmt.Sprintf("limit_%d", limit), func(t *testing.T) {
			now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			var gone atomic.Bool
			rules := make([]map[string]any, 60)
			state := map[string]string{}
			for i := range rules {
				id := fmt.Sprintf("rule-%03d", i)
				state[id] = "normal"
				rules[i] = map[string]any{"rule_id": id, "rule_name": id, "state": "firing", "alerts": []any{}}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				current := rules
				if gone.Load() {
					current = []map[string]any{}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"timestamp":   now.Unix(),
					"window":      900,
					"alert_rules": current,
				})
			}))
			defer srv.Close()

			mgr := NewManager(srv.Client(), testConfig(srv.URL), nil)
			mgr.SetClockForTests(func() time.Time { return now })
			mgr.SetStreamTimingForTests(1, 1)
			cursor, err := encodeCursor(cursorState{
				Event:   EventAlertStateChanged,
				SinceMs: now.Add(-time.Minute).UnixMilli(),
				State:   state,
			}, mgr.cursorKey)
			if err != nil {
				t.Fatal(err)
			}

			first, err := mgr.PollBounded(context.Background(), &PollEventsParams{Name: EventAlertStateChanged, Cursor: &cursor})
			if err != nil {
				t.Fatal(err)
			}
			if !first.Truncated || len(first.Events) == 0 || len(first.Events) >= 60 {
				t.Fatalf("fixture first=%d truncated=%v", len(first.Events), first.Truncated)
			}
			gone.Store(true)

			p := PollEventsParams{Name: EventAlertStateChanged, Cursor: first.Cursor}
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"maxEvents":%d}`, limit)), &p); err != nil {
				t.Fatal(err)
			}
			second, err := mgr.PollBounded(context.Background(), &p)
			if err != nil {
				t.Fatal(err)
			}

			// Verify draining via PollBounded terminates cleanly with HasMore=false.
			pollSeen := map[string]bool{}
			for _, batch := range [][]EventOccurrence{first.Events, second.Events} {
				for _, ev := range batch {
					pollSeen[ev.EventID] = true
				}
			}
			pollCursor := second.Cursor
			lastHasMore := second.HasMore
			for steps := 0; lastHasMore && steps < 20; steps++ {
				next, err := mgr.PollBounded(context.Background(), &PollEventsParams{
					Name:      EventAlertStateChanged,
					Cursor:    pollCursor,
					MaxEvents: p.MaxEvents,
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, ev := range next.Events {
					pollSeen[ev.EventID] = true
				}
				pollCursor = next.Cursor
				lastHasMore = next.HasMore
			}
			if lastHasMore {
				t.Fatalf("HasMore stayed true after draining (got %d unique events)", len(pollSeen))
			}
			if len(pollSeen) != 60 {
				t.Fatalf("polled %d unique pending transitions; want 60", len(pollSeen))
			}

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			recorder := &recordingSender{}
			remaining := 60 - len(first.Events) - len(second.Events)
			_, err = RunStream(ctx, mgr, &StreamEventsParams{Name: EventAlertStateChanged, Cursor: second.Cursor}, &cancelAfterEventsSender{sender: recorder, cancel: cancel, count: remaining})
			if err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			for _, batch := range [][]EventOccurrence{first.Events, second.Events} {
				for _, ev := range batch {
					seen[ev.EventID] = true
				}
			}
			recorder.mu.Lock()
			for i, method := range recorder.events {
				if method == NotifyEvent {
					seen[recorder.params[i].(EventOccurrence).EventID] = true
				}
			}
			recorder.mu.Unlock()
			if len(seen) != 60 {
				t.Fatalf("delivered %d unique pending transitions; want 60", len(seen))
			}
		})
	}
}
