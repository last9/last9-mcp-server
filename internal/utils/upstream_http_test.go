package utils

import (
	"errors"
	"io"
	"net/http"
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
	err := NewUpstreamHTTPError(resp, "logs query", LogsPipelineSchemaHint)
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
