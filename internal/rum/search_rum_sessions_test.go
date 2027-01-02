package rum

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchRUMSessionsIdentityMergeAndTruncation(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"views"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "first": 1700000000.0, "last": 1700000120.0, "views": 4},
				{"session": "s2", "first": 1700000010.0, "last": 1700000090.0, "views": 2},
			}))
		case strings.Contains(body, `"user_id"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "user_id": "", "email": "", "browser": "Chrome", "os": "macOS", "country": "IN", "version": "1.0", "n": 50},
				{"session": "s1", "user_id": "u-42", "email": "a@example.com", "browser": "Chrome", "os": "macOS", "country": "IN", "version": "1.0", "n": 10},
			}))
		case strings.Contains(body, `"errors"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"session": "s1", "errors": 1}}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "last": 1700000120.0},
				{"session": "s2", "last": 1700000090.0},
			}))
		}
	})

	res, _, err := NewSearchRUMSessionsHandler(client, cfg)(context.Background(), nil, SearchRUMSessionsArgs{
		App: "web-app", MinDurationSeconds: 10, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Count        int          `json:"count"`
		MoreSessions bool         `json:"more_sessions"`
		Sessions     []sessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || !out.MoreSessions || len(out.Sessions) != 1 {
		t.Fatalf("unexpected pagination output: %+v", out)
	}
	if out.Sessions[0].UserID != "u-42" || out.Sessions[0].UserEmail != "a@example.com" {
		t.Fatalf("expected identified user merged over anonymous majority, got %+v", out.Sessions[0])
	}
}

func TestSearchRUMSessionsFindsMobileErrorSessions(t *testing.T) {
	errorSpans := []rumSpan{
		mobileErrorSpan("ANR detected", "", "ANR"),
		mobileErrorSpan("crash", "NSInvalidArgumentException", ""),
		rumWebErrorSpan(),
	}

	candidates, errorCount := searchRUMSessionFilters(t, SearchRUMSessionsArgs{App: rumTestMobileApp, HasError: true})
	for name, filter := range map[string]any{"has_error": candidates, "errors": errorCount} {
		for _, span := range errorSpans {
			if !spanMatches(t, filter, span) {
				t.Errorf("%s filter skips error span %v", name, span)
			}
		}
		for kind, span := range rumNonErrorSpans() {
			if spanMatches(t, filter, span) {
				t.Errorf("%s filter counts %s %v", name, kind, span)
			}
		}
	}
}

func TestSearchRUMSessionsFiltersByMobileErrorIssue(t *testing.T) {
	mobile := []rumSpan{
		mobileErrorSpan("ANR detected", "", "ANR"),
		mobileErrorSpan("crash", "NSInvalidArgumentException", "crash"),
		mobileErrorSpan("crash", "", "NSInvalidArgumentException"),
		mobileErrorSpan("crash", "EXC_BAD_ACCESS", ""),
		mobileErrorSpan("exception", "", ""),
		mobileErrorSpan("crash", "DecodingError:keyNotFound", ""),
		mobileErrorSpan("sync: upload failed", "", "Timeout"),
	}
	fingerprints := make([]string, len(mobile))
	for i, span := range mobile {
		fingerprints[i] = mobileIssueFingerprint(t, span)
	}
	others := rumNonErrorSpans()
	others["web error"] = rumWebErrorSpan()

	for _, fp := range fingerprints {
		filter, _ := searchRUMSessionFilters(t, SearchRUMSessionsArgs{App: rumTestMobileApp, ErrorFingerprint: fp})
		for j, span := range mobile {
			if want := fingerprints[j] == fp; spanMatches(t, filter, span) != want {
				t.Errorf("error_fingerprint %q: match of %v = %t, want %t", fp, span, !want, want)
			}
		}
		for kind, span := range others {
			if spanMatches(t, filter, span) {
				t.Errorf("error_fingerprint %q matches %s %v", fp, kind, span)
			}
		}
	}

	filter, _ := searchRUMSessionFilters(t, SearchRUMSessionsArgs{App: rumTestMobileApp, ErrorFingerprint: "fp-web"})
	if !spanMatches(t, filter, rumWebErrorSpan()) {
		t.Error("web error_fingerprint no longer matches its own span")
	}
	for _, span := range mobile {
		if spanMatches(t, filter, span) {
			t.Errorf("web error_fingerprint matches mobile span %v", span)
		}
	}
}

func TestSearchRUMSessionsCapsMobileFingerprintSplits(t *testing.T) {
	for _, colons := range []int{maxMobileFingerprintColons, maxMobileFingerprintColons + 1} {
		span := mobileErrorSpan("crash", strings.Repeat("ns:", colons-1)+"Error", "")
		fp := mobileIssueFingerprint(t, span)
		web := rumWebErrorSpan()
		web["attributes['l9.error.fingerprint']"] = fp
		filter, _ := searchRUMSessionFilters(t, SearchRUMSessionsArgs{App: rumTestMobileApp, ErrorFingerprint: fp})
		split := colons <= maxMobileFingerprintColons
		if got := spanMatches(t, filter, span); got != split {
			t.Errorf("fingerprint with %d colons: match of its mobile span = %t, want %t", colons, got, split)
		}
		if !spanMatches(t, filter, web) {
			t.Errorf("fingerprint with %d colons: web span carrying exact fingerprint was not matched", colons)
		}
		if spanMatches(t, filter, rumWebErrorSpan()) {
			t.Errorf("fingerprint with %d colons: unrelated web span matched", colons)
		}
	}
}

const rumTestMobileApp = "shop-ios"

// rumSpan holds one span's fields under the names RUM pipelines filter on. An
// absent field reads as "", as the RUM filters assume for missing attributes.
type rumSpan map[string]string

func mobileErrorSpan(name, excType, errType string) rumSpan {
	return rumSpan{
		"ServiceName": rumTestMobileApp, "attributes['session.id']": "s-1",
		"SpanName": name, "SpanKind": "SPAN_KIND_INTERNAL", "StatusCode": "STATUS_CODE_ERROR",
		"attributes['exception.type']": excType, "attributes['error.type']": errType,
	}
}

// rumWebErrorSpan shares a mobile issue's span name and type, so only its
// fingerprint tells the two apart.
func rumWebErrorSpan() rumSpan {
	span := mobileErrorSpan("crash", "NSInvalidArgumentException", "")
	span["attributes['l9.error.fingerprint']"] = "fp-web"
	return span
}

func rumNonErrorSpans() map[string]rumSpan {
	failedRequest := mobileErrorSpan("crash", "NSInvalidArgumentException", "")
	failedRequest["SpanKind"] = "SPAN_KIND_CLIENT"
	healthy := mobileErrorSpan("crash", "NSInvalidArgumentException", "")
	healthy["StatusCode"] = "STATUS_CODE_UNSET"
	return map[string]rumSpan{
		"failed request": failedRequest,
		"errored view":   mobileErrorSpan("View", "", ""),
		"healthy span":   healthy,
	}
}

// mobileIssueFingerprint returns the fingerprint get_rum_errors gives span's issue.
func mobileIssueFingerprint(t *testing.T, span rumSpan) string {
	t.Helper()
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var rows []map[string]any
		if body := string(raw); strings.Contains(body, `"mobile_name"`) && !strings.Contains(body, `"mobile_session"`) {
			rows = []map[string]any{{
				"mobile_name": span["SpanName"], "etype": span["attributes['error.type']"],
				"exc_type": span["attributes['exception.type']"], "n": 1,
			}}
		}
		_, _ = io.WriteString(w, traceResultJSON(t, rows))
	})
	res, _, err := NewGetRUMErrorsHandler(client, cfg)(context.Background(), nil, GetRUMErrorsArgs{App: rumTestMobileApp})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Issues []errorIssue `json:"issues"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Issues) != 1 {
		t.Fatalf("issues for %v = %+v, want one", span, out.Issues)
	}
	return out.Issues[0].Fingerprint
}

// searchRUMSessionFilters runs search_rum_sessions and returns the filter of
// its candidate-session query and of its per-session error count.
func searchRUMSessionFilters(t *testing.T, args SearchRUMSessionsArgs) (candidates, errorCount any) {
	t.Helper()
	var mu sync.Mutex
	filters := map[string]any{}
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Pipeline []map[string]any `json:"pipeline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Pipeline) == 0 {
			t.Errorf("decode pipeline: %v", err)
			http.Error(w, "invalid pipeline", http.StatusBadRequest)
			return
		}
		raw, _ := json.Marshal(payload.Pipeline)
		query, rows := "", []map[string]any(nil)
		switch body := string(raw); {
		case strings.Contains(body, `"select"`):
			query, rows = "candidates", []map[string]any{{"session": "s-1", "last": 1700000120.0}}
		case strings.Contains(body, `"errors"`):
			query, rows = "errors", []map[string]any{{"session": "s-1", "errors": 1}}
		case strings.Contains(body, `"views"`):
			rows = []map[string]any{{"session": "s-1", "first": 1700000000.0, "last": 1700000120.0, "views": 2}}
		}
		if query != "" {
			mu.Lock()
			filters[query] = payload.Pipeline[0]["query"]
			mu.Unlock()
		}
		_, _ = io.WriteString(w, traceResultJSON(t, rows))
	})
	if _, _, err := NewSearchRUMSessionsHandler(client, cfg)(context.Background(), nil, args); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	return filters["candidates"], filters["errors"]
}

// spanMatches evaluates a filter condition the RUM tools send against span.
func spanMatches(t *testing.T, condition any, span rumSpan) bool {
	t.Helper()
	c, ok := condition.(map[string]any)
	if !ok || len(c) != 1 {
		t.Fatalf("condition %v is not a single-operator object", condition)
	}
	for op, raw := range c {
		args, _ := raw.([]any)
		switch op {
		case "$and", "$or":
			for _, arg := range args {
				if spanMatches(t, arg, span) == (op == "$or") {
					return op == "$or"
				}
			}
			return op == "$and"
		case "$eq", "$neq", "$contains":
			if len(args) != 2 {
				t.Fatalf("%s takes a field and a value, got %v", op, args)
			}
			field, _ := args[0].(string)
			value, _ := args[1].(string)
			switch op {
			case "$eq":
				return span[field] == value
			case "$neq":
				return span[field] != value
			}
			return strings.Contains(span[field], value)
		}
		t.Fatalf("unsupported operator %q in %v", op, condition)
	}
	return false
}

func TestSearchRUMSessionsValidation(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {})
	h := NewSearchRUMSessionsHandler(client, cfg)
	if _, _, err := h(context.Background(), nil, SearchRUMSessionsArgs{App: "a", MinDurationSeconds: math.NaN()}); err == nil {
		t.Fatal("expected NaN error")
	}
	if _, _, err := h(context.Background(), nil, SearchRUMSessionsArgs{App: "a", MinDurationSeconds: -1}); err == nil {
		t.Fatal("expected negative duration error")
	}
}
