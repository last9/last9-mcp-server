package alerting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newAlertEvidenceTestConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(time.Hour),
		},
	}
}

func TestGetAlertEvidenceValidationRejectsBadArgsBeforeAPI(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tooManyLabels := make(map[string]string, maxEvidenceLabelsetKeys+1)
	for index := 0; index <= maxEvidenceLabelsetKeys; index++ {
		tooManyLabels[strings.Repeat("k", 1)+string(rune('a'+index%26))+string(rune('0'+index/26))] = "v"
	}

	handler := NewGetAlertEvidenceHandler(srv.Client(), newAlertEvidenceTestConfig(srv.URL))
	cases := []struct {
		name string
		args GetAlertEvidenceArgs
		want string
	}{
		{
			name: "missing entity_id",
			args: GetAlertEvidenceArgs{RuleID: "r1", Labelset: map[string]string{}, From: 100, To: 200},
			want: "entity_id is required",
		},
		{
			name: "missing rule_id",
			args: GetAlertEvidenceArgs{EntityID: "e1", Labelset: map[string]string{}, From: 100, To: 200},
			want: "rule_id is required",
		},
		{
			name: "nil labelset",
			args: GetAlertEvidenceArgs{EntityID: "e1", RuleID: "r1", From: 100, To: 200},
			want: "labelset is required",
		},
		{
			name: "labelset too large",
			args: GetAlertEvidenceArgs{EntityID: "e1", RuleID: "r1", Labelset: tooManyLabels, From: 100, To: 200},
			want: "exceeds maximum",
		},
		{
			name: "non-positive window",
			args: GetAlertEvidenceArgs{EntityID: "e1", RuleID: "r1", Labelset: map[string]string{}, From: 200, To: 200},
			want: "to must be after from",
		},
		{
			name: "window exceeds 7 days",
			args: GetAlertEvidenceArgs{EntityID: "e1", RuleID: "r1", Labelset: map[string]string{}, From: 100, To: 100 + maxEvidenceWindowSeconds + 1},
			want: "7-day maximum",
		},
		{
			name: "window duration overflows int64",
			args: GetAlertEvidenceArgs{EntityID: "e1", RuleID: "r1", Labelset: map[string]string{}, From: -1 << 63, To: 1<<63 - 1},
			want: "7-day maximum",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected IsError=true")
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.want) {
				t.Fatalf("got %q, want %q", text, tc.want)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 upstream requests, got %d", hits.Load())
	}
}

func TestGetAlertEvidenceSuccessAndMapMiss(t *testing.T) {
	cases := []struct {
		name     string
		response string
		wantText string
	}{
		{
			name:     "ranked findings returned verbatim",
			response: `{"evidence":{"dimensions":[{"label":"span_name","unit":"ms","findings":[{"value":"POST /pay","magnitude":240,"rank_score":180,"volume_share":0.75}]}]},"related_searches":{"service":"checkout","searches":[{"signal":"logs"}]}}`,
			wantText: `"POST /pay"`,
		},
		{
			name:     "dimension map miss keeps related searches",
			response: `{"evidence":{"reason":"dimension_map_miss"},"related_searches":{"service":"checkout","searches":[{"signal":"logs"},{"signal":"traces"}]}}`,
			wantText: `"dimension_map_miss"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/alert_intelligence" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				gotBody, _ = io.ReadAll(r.Body)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer srv.Close()

			handler := NewGetAlertEvidenceHandler(srv.Client(), newAlertEvidenceTestConfig(srv.URL))
			res, _, err := handler(context.Background(), nil, GetAlertEvidenceArgs{
				EntityID: "ent-1",
				RuleID:   "rule-1",
				Labelset: map[string]string{"service_name": "checkout", "env": "prod"},
				From:     1000,
				To:       1300,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
			}
			var decoded map[string]any
			if err := json.Unmarshal(gotBody, &decoded); err != nil {
				t.Fatalf("request not valid JSON: %v", err)
			}
			if decoded["operation"] != "resolve_episode" || decoded["entity_id"] != "ent-1" || decoded["rule_id"] != "rule-1" {
				t.Fatalf("unexpected request body: %s", gotBody)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.wantText) {
				t.Fatalf("response %s missing %s", text, tc.wantText)
			}
		})
	}
}

func TestGetAlertEvidencePreservesLabelset(t *testing.T) {
	cases := []struct {
		name     string
		labelset map[string]string
	}{
		{name: "empty", labelset: map[string]string{}},
		{name: "populated", labelset: map[string]string{"service_name": "checkout"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]json.RawMessage
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
					t.Errorf("decode request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(`{"evidence":{"dimensions":[]}}`))
			}))
			defer srv.Close()

			handler := NewGetAlertEvidenceHandler(srv.Client(), newAlertEvidenceTestConfig(srv.URL))
			res, _, err := handler(context.Background(), nil, GetAlertEvidenceArgs{
				EntityID: "ent-1",
				RuleID:   "rule-1",
				Labelset: tc.labelset,
				From:     1000,
				To:       1300,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", res.Content[0].(*mcp.TextContent).Text)
			}
			var gotLabelset map[string]string
			raw, ok := gotBody["labelset"]
			if !ok {
				t.Fatalf("request omitted labelset: %v", gotBody)
			}
			if err := json.Unmarshal(raw, &gotLabelset); err != nil {
				t.Fatalf("decode labelset: %v", err)
			}
			if len(gotLabelset) != len(tc.labelset) {
				t.Fatalf("labelset = %v, want %v", gotLabelset, tc.labelset)
			}
			for key, want := range tc.labelset {
				if gotLabelset[key] != want {
					t.Fatalf("labelset[%q] = %q, want %q", key, gotLabelset[key], want)
				}
			}
		})
	}
}

func TestGetAlertEvidenceUpstreamErrorsSanitized(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantText   string
		absentText string
	}{
		{
			name:       "bad request",
			status:     http.StatusBadRequest,
			body:       `{"error":"entity_id is required"}`,
			wantText:   "invalid_request",
			absentText: "<!DOCTYPE",
		},
		{
			name:     "forbidden",
			status:   http.StatusForbidden,
			body:     `{"error":"forbidden"}`,
			wantText: "permissions",
		},
		{
			name:     "not found",
			status:   http.StatusNotFound,
			body:     `{"error":"alert rule not found"}`,
			wantText: "not_found",
		},
		{
			name:       "html 502 sanitized",
			status:     http.StatusBadGateway,
			body:       "<html><body>bad gateway</body></html>",
			wantText:   "upstream",
			absentText: "<html>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			handler := NewGetAlertEvidenceHandler(srv.Client(), newAlertEvidenceTestConfig(srv.URL))
			res, _, err := handler(context.Background(), nil, GetAlertEvidenceArgs{
				EntityID: "ent-1",
				RuleID:   "rule-1",
				Labelset: map[string]string{"service_name": "checkout"},
				From:     1000,
				To:       1300,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError {
				t.Fatalf("expected tool error")
			}
			text := res.Content[0].(*mcp.TextContent).Text
			if !strings.Contains(text, tc.wantText) {
				t.Fatalf("got %q, want %q", text, tc.wantText)
			}
			if tc.absentText != "" && strings.Contains(text, tc.absentText) {
				t.Fatalf("got unsanitized %q in %q", tc.absentText, text)
			}
		})
	}
}

func TestGetAlertEvidenceMalformedSuccessDoesNotExposeBody(t *testing.T) {
	const secret = "private-upstream-content"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`"` + secret + `"`))
	}))
	defer srv.Close()

	handler := NewGetAlertEvidenceHandler(srv.Client(), newAlertEvidenceTestConfig(srv.URL))
	res, _, err := handler(context.Background(), nil, GetAlertEvidenceArgs{
		EntityID: "ent-1",
		RuleID:   "rule-1",
		Labelset: map[string]string{},
		From:     1000,
		To:       1300,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("expected tool error")
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if strings.Contains(text, secret) {
		t.Fatalf("tool error exposed upstream body: %q", text)
	}
}
