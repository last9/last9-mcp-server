package apm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
)

// Name resolution may only replace a metric after the lookup proves it empty
// over the window discovery searches: the automatic four-day retry when the
// caller left the window unset.
func TestLabelLookupResolvesOnlyAfterVerifiedWideEmptiness(t *testing.T) {
	for _, tt := range []struct {
		name, label string
		status      int
		wide        string
		resolves    bool
	}{
		{"labels wide 503", "", 503, `{"error":"unavailable"}`, false},
		{"labels wide null", "", 200, `{"labels":null}`, false},
		{"labels wide partial", "", 200, `{"labels":[],"isPartial":true}`, false},
		{"labels wide empty", "", 200, `{"labels":[]}`, true},
		{"values wide 503", "env", 503, `{"error":"unavailable"}`, false},
		{"values wide null", "env", 200, `null`, false},
		{"values wide empty", "env", 200, `[]`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var discoveries, replacements int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				selector, _ := body["metric"].(string)
				if matches, ok := body["matches"].([]any); ok && len(matches) > 0 {
					selector, _ = matches[0].(string)
				}
				switch {
				case body["label"] == "__name__":
					discoveries++
					if body["window"] != float64(sparseLookbackMinutes*60) {
						t.Errorf("discovery window=%v", body["window"])
					}
					_, _ = io.WriteString(w, `["checkout_requests"]`)
				case strings.HasPrefix(selector, "checkout_requests"):
					replacements++
					if r.URL.Path == "/apm/labels" {
						_, _ = io.WriteString(w, `{"labels":["env"]}`)
					} else {
						_, _ = io.WriteString(w, `["prod"]`)
					}
				case body["window"] == float64(3600):
					if r.URL.Path == "/apm/labels" {
						_, _ = io.WriteString(w, `{"labels":[]}`)
					} else {
						_, _ = io.WriteString(w, `[]`)
					}
				default:
					w.WriteHeader(tt.status)
					_, _ = io.WriteString(w, tt.wide)
				}
			}))
			defer srv.Close()
			cfg := models.Config{APIBaseURL: srv.URL, PrometheusReadURL: "https://selected.example", TokenManager: &auth.TokenManager{AccessToken: "test", ExpiresAt: time.Now().Add(time.Hour)}}
			var texts []string
			if tt.label == "" {
				result, _, err := NewPromqlLabelsHandler(srv.Client(), cfg)(context.Background(), nil, PromqlLabelsArgs{MatchQuery: "checkuot_requests"})
				if err != nil {
					t.Fatal(err)
				}
				texts = resultTexts(result)
			} else {
				result, _, err := NewPromqlLabelValuesHandler(srv.Client(), cfg)(context.Background(), nil, PromqlLabelValuesArgs{MatchQuery: "checkuot_requests", Label: tt.label})
				if err != nil {
					t.Fatal(err)
				}
				texts = resultTexts(result)
			}
			joined := strings.Join(texts, "\n")
			if tt.resolves {
				if discoveries != 1 || replacements == 0 || !strings.Contains(joined, "closest match") {
					t.Fatalf("discoveries=%d replacements=%d result=%v", discoveries, replacements, texts)
				}
				return
			}
			if discoveries != 0 || replacements != 0 || strings.Contains(joined, "closest match") {
				t.Fatalf("resolved an unverified absence: discoveries=%d replacements=%d result=%v", discoveries, replacements, texts)
			}
			if tt.status == 503 && !strings.Contains(joined, "failed") {
				t.Fatalf("failure diagnostics dropped: %v", texts)
			}
		})
	}
}
