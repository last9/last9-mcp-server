package utils

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNewUpstreamHTTPErrorRelays400Body(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"error":"parse error: unexpected identifier","url":"https://internal.example/v1?token=SECRET"}`)),
	}
	err := NewUpstreamHTTPError(resp, "Prometheus range query")
	if err == nil {
		t.Fatal("expected error")
	}
	got := err.Error()
	if !strings.Contains(got, "parse error: unexpected identifier") {
		t.Fatalf("400 body missing from error: %s", got)
	}
	if !strings.Contains(got, "HTTP 400") {
		t.Fatalf("status missing from error: %s", got)
	}
	if !strings.Contains(got, "[redacted-url]") {
		t.Fatalf("expected URL redaction, got %s", got)
	}
	if strings.Contains(got, "https://") || strings.Contains(got, "SECRET") {
		t.Fatalf("400 body leaked internals: %s", got)
	}
}

func TestNewUpstreamHTTPErrorTruncatesAndHints(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"error":"` + strings.Repeat("x", 800) + `"}`)),
	}
	err := NewUpstreamHTTPErrorWithAdvice(resp, "logs query", UpstreamAdvice{SchemaHint: LogsPipelineSchemaHint})
	if err == nil {
		t.Fatal("expected error")
	}
	got := err.Error()
	if !strings.Contains(got, "… (truncated)") {
		t.Fatalf("expected truncation marker, got %s", got)
	}
	if !strings.Contains(got, "get_log_attributes_for_pipeline") {
		t.Fatalf("expected pipeline hint, got %s", got)
	}
}

func TestNewUpstreamHTTPErrorMapsTooManySamplesToActionableMetricsError(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Body: io.NopCloser(strings.NewReader(
			`{"error":"Too many samples queried. Please try selecting a smaller time range."}`,
		)),
	}
	err := NewUpstreamHTTPError(resp, "Prometheus range query")
	if err == nil {
		t.Fatal("expected error")
	}

	got := err.Error()
	for _, want := range []string{
		"HTTP 422",
		"METRICS_QUERY_TOO_MANY_SAMPLES",
		"narrower filters",
		"service",
		"environment",
		"operation",
		"label",
		"do not ask the user to edit PromQL",
		"split it into smaller subranges",
		"preserve the requested coverage",
		"Never average percentile values",
		"Ask the user to narrow the scope only when",
		"Do not retry the same query unchanged",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("custom metrics error %q missing %q", got, want)
		}
	}
	if strings.Contains(got, "Upstream response") {
		t.Fatalf("custom metrics error should replace the raw upstream response: %s", got)
	}
}

func TestNewUpstreamHTTPErrorDrains502Body(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusBadGateway,
		Body:       io.NopCloser(strings.NewReader(`{"error":"gateway SECRET https://internal.example/x"}`)),
	}
	err := NewUpstreamHTTPError(resp, "logs query")
	if err == nil {
		t.Fatal("expected error")
	}
	got := err.Error()
	if strings.Contains(got, "SECRET") || strings.Contains(got, "https://") {
		t.Fatalf("502 body leaked: %s", got)
	}
	if !strings.Contains(got, "HTTP 502") {
		t.Fatalf("status missing from error: %s", got)
	}
}

func TestUnknownFieldNextActionMatchesEachMarker(t *testing.T) {
	for _, body := range []string{
		`unknown field "bad_op"`,
		`{"error":"Unknown attribute attributes['user']"}`,
		`code: 47. DB::Exception: Unknown identifier: foo`,
		`Missing columns: 'foo' while processing query`,
		`unknown column foo`,
		`no such column: foo`,
	} {
		got := UnknownFieldNextAction(body, "get_log_attributes_for_pipeline")
		if !strings.Contains(got, "get_log_attributes_for_pipeline") {
			t.Errorf("body %q: next action = %q, want it to name the discovery tool", body, got)
		}
	}
}

func TestUnknownFieldNextActionIgnoresOtherErrors(t *testing.T) {
	for _, body := range []string{`parse error: unexpected identifier`, `invalid stage type`, ``} {
		if got := UnknownFieldNextAction(body, "get_log_attributes_for_pipeline"); got != "" {
			t.Errorf("body %q: next action = %q, want none", body, got)
		}
	}
	if got := UnknownFieldNextAction(`unknown field "x"`, ""); got != "" {
		t.Errorf("no discovery tool: next action = %q, want none", got)
	}
}

func TestNewUpstreamHTTPErrorWithAdviceLeadsWithDiscoveryTool(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"error":"unknown field attributes['usr']"}`)),
	}
	got := NewUpstreamHTTPErrorWithAdvice(resp, "logs query", UpstreamAdvice{
		SchemaHint:    "SCHEMA",
		DiscoveryTool: "get_log_attributes_for_pipeline",
	}).Error()
	next := strings.Index(got, "Next action: call get_log_attributes_for_pipeline")
	body := strings.Index(got, "Upstream response:")
	if next < 0 || body < 0 || next > body {
		t.Fatalf("want the next action before the upstream body, got %s", got)
	}
	if strings.Contains(got, "Review the tool arguments") {
		t.Fatalf("generic advice should give way to the next action: %s", got)
	}
	if !strings.HasSuffix(got, "SCHEMA") {
		t.Fatalf("schema hint missing: %s", got)
	}
}

func TestNewUpstreamHTTPErrorAuthNamesScopeAndRole(t *testing.T) {
	for status, want := range map[int][]string{
		http.StatusUnauthorized: {"HTTP 401", "rejected", "regenerate the refresh token", "API Access"},
		http.StatusForbidden:    {"HTTP 403", "scope", "role", "admin"},
	} {
		resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`denied`))}
		got := NewUpstreamHTTPError(resp, "logs query").Error()
		for _, fragment := range append(want, "Do not retry unchanged") {
			if !strings.Contains(got, fragment) {
				t.Errorf("HTTP %d error %q missing %q", status, got, fragment)
			}
		}
	}
}

func TestReadUpstreamConfigurationCodeAllowlistsMachineCodes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "configuration code", body: `{"error":"ERR_S3_CONFIG_MISSING"}`, want: "ERR_S3_CONFIG_MISSING"},
		{name: "free text", body: `{"error":"storage is missing"}`},
		{name: "lowercase", body: `{"error":"ERR_s3_CONFIG_MISSING"}`},
		{name: "too long", body: `{"error":"ERR_` + strings.Repeat("A", 49) + `"}`},
		{name: "html", body: `<html>internal.example</html>`},
		{name: "empty", body: ``},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := ReadUpstreamConfigurationCode(strings.NewReader(test.body)); got != test.want {
				t.Fatalf("code = %q, want %q", got, test.want)
			}
		})
	}
}

func TestNewUpstreamHTTPErrorDoesNotRecommendUnsupportedRegionArgument(t *testing.T) {
	err := NewUpstreamHTTPError(&http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(`{"error":"ERR_S3_CONFIG_MISSING"}`)),
	}, "alerts")
	got := err.Error()
	if !strings.Contains(got, "ERR_S3_CONFIG_MISSING") {
		t.Fatalf("configuration code missing from error: %s", got)
	}
	if strings.Contains(got, "region") {
		t.Fatalf("generic upstream error recommends an unsupported argument: %s", got)
	}
}

func TestNewUpstreamHTTPErrorTimeoutAndRateLimitGuideRetry(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   []string
	}{
		{name: "timeout", status: http.StatusRequestTimeout, want: []string{"narrowing the time range", "service filter"}},
		{name: "gateway timeout", status: http.StatusGatewayTimeout, want: []string{"narrowing the time range", "service filter"}},
		{name: "rate limited", status: http.StatusTooManyRequests, want: []string{"wait", "narrower time range"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := NewUpstreamHTTPError(&http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(""))}, "logs query")
			got := err.Error()
			for _, want := range tt.want {
				if !strings.Contains(got, want) {
					t.Fatalf("message %q missing %q", got, want)
				}
			}
		})
	}
}

func TestSanitizeUpstreamBodyRedactsAndBounds(t *testing.T) {
	raw := `{"error":"bad pipeline","upstream_url":"https://internal-gw.example.com/v1/traces?token=SECRET_abc123","authorization":"Bearer eyJhbGciOi"}`
	got := SanitizeUpstreamBody(raw)
	for _, banned := range []string{"SECRET_abc123", "https://", "eyJhbGciOi"} {
		if strings.Contains(got, banned) {
			t.Fatalf("SanitizeUpstreamBody leaked %q: %s", banned, got)
		}
	}
	if !strings.Contains(got, "bad pipeline") {
		t.Fatalf("SanitizeUpstreamBody dropped the actionable rejection text: %s", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("invalid utf8: %q", got)
	}
}

func TestSanitizeUpstreamBodyRedactsBareTokensAndPreservesProse(t *testing.T) {
	secrets := []string{
		"sk-proj-AbCdEfGhIjKlMnOpQrSt",
		"ghp_1234567890AbCdEfGhIj",
		"xoxb-1234567890-abcdef",
		"AKIAIOSFODNN7EXAMPLE",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
	}
	for _, secret := range secrets {
		got := SanitizeUpstreamBody("invalid value " + secret + " rejected")
		if strings.Contains(got, secret) {
			t.Errorf("SanitizeUpstreamBody leaked bare secret %q: %s", secret, got)
		}
		if !strings.Contains(got, "[redacted-credential]") {
			t.Errorf("SanitizeUpstreamBody did not replace %q with marker: %s", secret, got)
		}
	}
	for _, prose := range []string{"invalid token is required", "token expired"} {
		if got := SanitizeUpstreamBody(prose); got != prose {
			t.Errorf("SanitizeUpstreamBody(%q) = %q, want unchanged", prose, got)
		}
	}
}

func TestNewUpstreamHTTPErrorIsTyped(t *testing.T) {
	resp := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader("unknown chart key"))}
	var typed *UpstreamHTTPError
	if !errors.As(NewUpstreamHTTPError(resp, "op"), &typed) || typed.StatusCode != http.StatusBadRequest || typed.Body != "unknown chart key" {
		t.Fatalf("unexpected typed error: %+v", typed)
	}
	resp = &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("boom"))}
	if !errors.As(NewUpstreamHTTPError(resp, "op"), &typed) || typed.StatusCode != http.StatusBadGateway || typed.Body != "" {
		t.Fatalf("unexpected typed error: %+v", typed)
	}
}

func TestNewUpstreamHTTPErrorKeeps4xxBodyOutOfMessage(t *testing.T) {
	for _, tt := range []struct {
		status    int
		wantBody  string
		inMessage bool
	}{
		{http.StatusForbidden, "Not allowed for viewer role", false},
		{http.StatusConflict, "Not allowed for viewer role", false},
		{http.StatusBadRequest, "Not allowed for viewer role", true},
		{http.StatusUnprocessableEntity, "Not allowed for viewer role", true},
		{http.StatusBadGateway, "", false},
	} {
		resp := &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader("Not allowed for viewer role"))}
		err := NewUpstreamHTTPError(resp, "op")
		var typed *UpstreamHTTPError
		if !errors.As(err, &typed) || typed.Body != tt.wantBody {
			t.Fatalf("status %d: Body = %+v", tt.status, typed)
		}
		if got := strings.Contains(err.Error(), "viewer role"); got != tt.inMessage {
			t.Fatalf("status %d: body in Error() = %v: %s", tt.status, got, err)
		}
	}
}

func TestNewUpstreamHTTPError422ParsesRawErrorCodePastTruncation(t *testing.T) {
	body := `{"error":"rejected https://example.invalid/v1?token=SECRET ` + strings.Repeat("details ", 100) + `","error_details":{"code":"alerting_not_enabled"}}`
	err := NewUpstreamHTTPError(&http.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       io.NopCloser(strings.NewReader(body)),
	}, "alerts")
	msg, ok := ExpectedEmptyStateMessage(err)
	if !ok || msg != AlertingNotEnabledMessage {
		t.Fatalf("ExpectedEmptyStateMessage = (%q, %v), want (%q, true)", msg, ok, AlertingNotEnabledMessage)
	}
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("422 error leaked raw internals: %s", err.Error())
	}
}

func TestSearchLogs_ReusesHTTP1ConnectionAcrossLarge502Body(t *testing.T) {
	withLogSearchRetryDelay(t, 0)
	large502 := "<html>" + strings.Repeat("bad gateway ", 500) + "</html>"
	var remoteAddrs []string
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		remoteAddrs = append(remoteAddrs, r.RemoteAddr)
		calls++
		if calls == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(large502)))
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(large502))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(okLogSearchBody))
	}))
	defer srv.Close()

	if err := runSearchLogs(context.Background(), t, srv); err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if len(remoteAddrs) != 2 || remoteAddrs[0] != remoteAddrs[1] {
		t.Fatalf("remoteAddrs = %v, want reused HTTP/1.1 connection", remoteAddrs)
	}
}

type repeatByteReader struct{ b byte }

func (r repeatByteReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.b
	}
	return len(p), nil
}

func TestReadResponseBody(t *testing.T) {
	t.Run("within limit", func(t *testing.T) {
		got, err := ReadResponseBody(strings.NewReader("hello"), 5)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if string(got) != "hello" {
			t.Fatalf("got %q, want %q", got, "hello")
		}
	})

	t.Run("exceeds explicit limit", func(t *testing.T) {
		_, err := ReadResponseBody(strings.NewReader("hello!"), 5)
		if err == nil || !strings.Contains(err.Error(), "exceeds 5 bytes") {
			t.Fatalf("want size-exceeded error, got %v", err)
		}
	})

	t.Run("exceeds default 32 MiB limit", func(t *testing.T) {
		r := io.LimitReader(repeatByteReader{'a'}, DefaultMaxResponseBytes+1)
		_, err := ReadResponseBody(r, 0)
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("want default size-exceeded error, got %v", err)
		}
	})
}
