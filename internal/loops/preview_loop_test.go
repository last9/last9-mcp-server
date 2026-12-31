package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func previewText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("expected non-empty tool result content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestPreviewLoopTemplateAndOutputPreview(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"run": map[string]any{
				"id":     "run_preview_1",
				"status": "completed",
				"dryRun": true,
			},
			"steps": []map[string]any{
				{
					"nodeId": "email",
					"label":  "Send email",
					"status": "simulated",
					"output": map[string]any{
						"params": map[string]any{
							"to":   "prathamesh@last9.io, sahil@last9.io",
							"body": strings.Repeat("x", 1500),
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{
		TemplateSlug: "daily-last9-metrics-report",
		Inputs:       map[string]any{"recipient": "prathamesh@last9.io, sahil@last9.io"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	if !strings.HasSuffix(gotPath, "/loops/loops/test") {
		t.Fatalf("expected path ending in /loops/loops/test, got %q", gotPath)
	}
	if gotBody["templateSlug"] != "daily-last9-metrics-report" {
		t.Fatalf("expected templateSlug in request body, got %+v", gotBody)
	}
	raw := previewText(t, res)
	var out struct {
		RunID  string `json:"run_id"`
		DryRun bool   `json:"dry_run"`
		Steps  []struct {
			NodeID        string `json:"node_id"`
			OutputPreview string `json:"output_preview"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("failed to parse result JSON: %v (%s)", err, raw)
	}
	if out.RunID != "run_preview_1" || !out.DryRun {
		t.Fatalf("unexpected run summary: %+v", out)
	}
	if len(out.Steps) != 1 || out.Steps[0].NodeID != "email" {
		t.Fatalf("unexpected steps: %+v", out.Steps)
	}
	if len(out.Steps[0].OutputPreview) == 0 || len(out.Steps[0].OutputPreview) >= 1500 {
		t.Fatalf("expected bounded output_preview, got len=%d", len(out.Steps[0].OutputPreview))
	}
}

func TestPreviewLoopGraphRedactsOutputPreview(t *testing.T) {
	const secret = "ghp_abcdefghijklmnop1234"
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"run": map[string]any{"id": "run_preview_2", "status": "completed", "dryRun": true},
			"steps": []map[string]any{{
				"nodeId": "fetch",
				"status": "simulated",
				"output": map[string]any{"headers": map[string]any{"x-github": secret}},
			}},
		})
	}))
	defer srv.Close()

	graph := map[string]any{"nodes": []any{map[string]any{"id": "fetch"}}}
	res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{Graph: graph})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	if _, ok := gotBody["graph"]; !ok {
		t.Fatalf("expected graph in request body, got %+v", gotBody)
	}
	if _, ok := gotBody["templateSlug"]; ok {
		t.Fatalf("expected no templateSlug in graph preview request, got %+v", gotBody)
	}
	raw := previewText(t, res)
	if strings.Contains(raw, secret) {
		t.Fatalf("output_preview leaked the token: %s", raw)
	}
	if !strings.Contains(raw, "[redacted-credential]") {
		t.Fatalf("expected redaction marker in output_preview, got %s", raw)
	}
}

// JSON escapes are valid in any string of a structured output, so redaction has to see
// decoded values: `ghp_a…` must not survive as text the model can decode back.
func TestPreviewLoopStructuredOutputRedactsJSONEscapedSecret(t *testing.T) {
	const token = "ghp_abcdefghijklmnop1234"
	const escapedToken = `ghp_\u0061bcdefghijklmnop1234`
	const url = "https://hooks.example.com/services/T0/B0/secret"
	const escapedURL = `https:\/\/hooks.example.com\/services\/T0\/B0\/secret`
	cases := []struct {
		name, output, leak, marker string
	}{
		{"scalar token", `"` + token + `"`, token, "[redacted-credential]"},
		{"scalar escaped token", `"` + escapedToken + `"`, token, "[redacted-credential]"},
		{"nested token", `{"a":{"b":"` + token + `"}}`, token, "[redacted-credential]"},
		{"nested escaped token", `{"a":{"b":"` + escapedToken + `"}}`, token, "[redacted-credential]"},
		{"array token", `[1,["` + token + `"]]`, token, "[redacted-credential]"},
		{"array escaped token", `[1,["` + escapedToken + `"]]`, token, "[redacted-credential]"},
		{"escaped token in key", `{"` + escapedToken + `":1}`, token, "[redacted-credential]"},
		{"nested url", `{"a":{"hook":"` + url + `"}}`, "hooks.example.com", "[redacted-url]"},
		{"nested escaped url", `{"a":{"hook":"` + escapedURL + `"}}`, "hooks.example.com", "[redacted-url]"},
		{"array escaped url", `["` + escapedURL + `"]`, "hooks.example.com", "[redacted-url]"},
		{"string holding escaped JSON", `"{\"a\":\"ghp_\\u0061bcdefghijklmnop1234\"}"`, token, "[redacted-credential]"},
		{"leaf holding escaped JSON", `{"body":"[\"https:\\/\\/hooks.example.com\"]"}`, "hooks.example.com", "[redacted-url]"},
		{"credential key", `{"auth":{"password":"hunter2"}}`, "hunter2", "[redacted]"},
		{"header name/value pair", `{"headers":[{"name":"Authorization","value":"opaque-v4lue"}]}`, "opaque-v4lue", "[redacted]"},
		// A string can hold a serialized JSON string, whose own escapes survive one decode.
		{"string holding JSON string token", jsonString(`"` + token + `"`), token, "[redacted-credential]"},
		{"string holding escaped JSON string token", jsonString(`"` + escapedToken + `"`), token, "[redacted-credential]"},
		{"leaf holding JSON string token", `{"a":` + jsonString(`"`+token+`"`) + `}`, token, "[redacted-credential]"},
		{"leaf holding escaped JSON string token", `{"a":` + jsonString(`"`+escapedToken+`"`) + `}`, token, "[redacted-credential]"},
		{"array item holding escaped JSON string token", `[` + jsonString(`"`+escapedToken+`"`) + `]`, token, "[redacted-credential]"},
		{"string holding escaped JSON string url", jsonString(`"` + escapedURL + `"`), "hooks.example.com", "[redacted-url]"},
		{"leaf holding escaped JSON string url", `{"a":` + jsonString(`"`+escapedURL+`"`) + `}`, "hooks.example.com", "[redacted-url]"},
		{"two string layers", `{"a":` + jsonString(jsonString(`"`+escapedToken+`"`)) + `}`, token, "[redacted-credential]"},
		{"string layers past the depth bound", nestJSONStrings(`"`+escapedToken+`"`, 10), token, "[redacted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				fmt.Fprintf(w, `{"run":{"id":"run_preview_esc","status":"completed","dryRun":true},`+
					`"steps":[{"nodeId":"fetch","status":"simulated","output":%s}]}`, tc.output)
			}))
			defer srv.Close()

			graph := map[string]any{"nodes": []any{map[string]any{"id": "fetch"}}}
			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{Graph: graph})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %+v", res.Content)
			}
			var out struct {
				Steps []struct {
					OutputPreview string `json:"output_preview"`
				} `json:"steps"`
			}
			if err := json.Unmarshal([]byte(previewText(t, res)), &out); err != nil || len(out.Steps) != 1 {
				t.Fatalf("unexpected result (%v): %s", err, previewText(t, res))
			}
			preview := out.Steps[0].OutputPreview
			// Decode every JSON layer the way a model could, to catch escapes that rebuild the secret.
			if decoded := decodeJSONLayers(preview, 0); strings.Contains(decoded, tc.leak) {
				t.Fatalf("output_preview leaked %q: %s", tc.leak, preview)
			}
			if !strings.Contains(preview, tc.marker) {
				t.Fatalf("expected %s in output_preview, got %s", tc.marker, preview)
			}
		})
	}
}

// jsonString encodes s as a JSON string literal.
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// nestJSONStrings wraps s in n layers of JSON string encoding.
func nestJSONStrings(s string, n int) string {
	for range n {
		s = jsonString(s)
	}
	return s
}

// decodeJSONLayers returns s followed by every string and key reachable by decoding s as
// JSON, recursively, so a secret rebuilt by any number of decodes shows up in the result.
func decodeJSONLayers(s string, depth int) string {
	var v any
	if depth > 64 || json.Unmarshal([]byte(strings.TrimSpace(s)), &v) != nil {
		return s
	}
	var b strings.Builder
	b.WriteString(s)
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			b.WriteString("\n" + decodeJSONLayers(t, depth+1))
		case []any:
			for _, item := range t {
				walk(item)
			}
		case map[string]any:
			for k, item := range t {
				b.WriteString("\n" + decodeJSONLayers(k, depth+1))
				walk(item)
			}
		}
	}
	walk(v)
	return b.String()
}

// The preview contract is dry-run only, so a response that does not affirm it (false
// in either casing, or no flag at all) fails closed instead of being labelled a preview.
func TestPreviewLoopRejectsNonDryRunResponse(t *testing.T) {
	cases := map[string]map[string]any{
		"dryRun false":  {"id": "run_live_1", "status": "completed", "dryRun": false},
		"dry_run false": {"id": "run_live_1", "status": "completed", "dry_run": false},
		"flag missing":  {"id": "run_live_1", "status": "completed"},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run":   run,
					"steps": []map[string]any{{"nodeId": "email", "status": "completed"}},
				})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "daily-last9-metrics-report"})
			if err == nil {
				t.Fatalf("expected an error for a non-dry-run response, got result %q", previewText(t, res))
			}
			if !strings.Contains(err.Error(), "did not confirm run run_live_1 was a dry run") {
				t.Fatalf("expected fail-closed error naming the run, got %v", err)
			}
		})
	}
}

// The documented bound is 1000 runes including the truncation marker, so it must not
// be pre-empted by the shorter error-body cap; a string output is shown as text, not
// as a JSON-quoted literal.
func TestPreviewLoopOutputPreviewCap(t *testing.T) {
	const maxRunes = 1000
	cases := []struct {
		name  string
		runes int
		want  string
	}{
		{"limit-1", maxRunes - 1, strings.Repeat("é", maxRunes-1)},
		{"limit", maxRunes, strings.Repeat("é", maxRunes)},
		{"limit+1", maxRunes + 1, strings.Repeat("é", maxRunes-1) + "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run":   map[string]any{"id": "run_cap", "status": "completed", "dryRun": true},
					"steps": []map[string]any{{"nodeId": "llm", "status": "simulated", "output": strings.Repeat("é", tc.runes)}},
				})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "cap"})
			if err != nil || res.IsError {
				t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
			}
			var out struct {
				Steps []struct {
					OutputPreview string `json:"output_preview"`
				} `json:"steps"`
			}
			if err := json.Unmarshal([]byte(previewText(t, res)), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Steps) != 1 || out.Steps[0].OutputPreview != tc.want {
				t.Fatalf("output_preview = %q (%d runes), want %d runes", out.Steps[0].OutputPreview, len([]rune(out.Steps[0].OutputPreview)), len([]rune(tc.want)))
			}
		})
	}
}

// The per-step cap alone leaves the result unbounded in step count, so all output
// previews share one byte budget (marker included) and the result flags the cut.
func TestPreviewLoopOutputPreviewTotalBudget(t *testing.T) {
	const budget = 16 << 10
	full := strings.Repeat("x", 1000)
	cases := []struct {
		name          string
		lastBytes     int
		wantLast      string
		wantTruncated bool
	}{
		{"limit-1", budget - 16*1000 - 1, strings.Repeat("x", budget-16*1000-1), false},
		{"limit", budget - 16*1000, strings.Repeat("x", budget-16*1000), false},
		{"limit+1", budget - 16*1000 + 1, strings.Repeat("x", budget-16*1000-len("…")) + "…", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([]map[string]any, 0, 18)
			for i := 0; i < 16; i++ {
				steps = append(steps, map[string]any{"nodeId": "n", "status": "simulated", "output": full})
			}
			steps = append(steps,
				map[string]any{"nodeId": "last", "status": "simulated", "output": strings.Repeat("x", tc.lastBytes)},
				map[string]any{"nodeId": "after", "status": "simulated", "output": "later"},
			)
			if !tc.wantTruncated {
				steps = steps[:len(steps)-1]
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run":   map[string]any{"id": "run_budget", "status": "completed", "dryRun": true},
					"steps": steps,
				})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "budget"})
			if err != nil || res.IsError {
				t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
			}
			var out struct {
				Truncated bool `json:"output_previews_truncated"`
				Steps     []struct {
					NodeID        string `json:"node_id"`
					OutputPreview string `json:"output_preview"`
				} `json:"steps"`
			}
			if err := json.Unmarshal([]byte(previewText(t, res)), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Steps) != len(steps) {
				t.Fatalf("got %d steps, want %d: every step stays listed", len(out.Steps), len(steps))
			}
			total := 0
			for _, s := range out.Steps {
				total += len(s.OutputPreview)
			}
			if total > budget {
				t.Fatalf("output previews total %d bytes, over the %d-byte budget", total, budget)
			}
			if got := out.Steps[16].OutputPreview; got != tc.wantLast {
				t.Fatalf("last in-budget preview is %d bytes, want %d", len(got), len(tc.wantLast))
			}
			if tc.wantTruncated && out.Steps[17].OutputPreview != "" {
				t.Fatalf("step after the budget kept preview %q", out.Steps[17].OutputPreview)
			}
			if out.Truncated != tc.wantTruncated {
				t.Fatalf("output_previews_truncated = %v, want %v", out.Truncated, tc.wantTruncated)
			}
		})
	}
}

// JSON escaping can grow a preview several-fold (`"` → `\"`, `<` → `<`), so the
// budget is charged by each preview's encoded size and the tool text stays readable.
func TestPreviewLoopOutputPreviewBudgetCountsEncodedBytes(t *testing.T) {
	const (
		budget        = 16 << 10
		maxToolOutput = 32 << 10
	)
	cases := map[string]string{
		"plain":       "x",
		"quotes":      `"`,
		"backslashes": `\`,
		"html":        "<&>",
		"multibyte":   "é漢",
	}
	for name, unit := range cases {
		t.Run(name, func(t *testing.T) {
			output := strings.Repeat(unit, 1000/utf8.RuneCountInString(unit))
			steps := make([]map[string]any, 60)
			for i := range steps {
				steps[i] = map[string]any{"nodeId": "n", "status": "simulated", "output": output}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run":   map[string]any{"id": "run_escape", "status": "completed", "dryRun": true},
					"steps": steps,
				})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "escape"})
			if err != nil || res.IsError {
				t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
			}
			text := previewText(t, res)
			if len(text) > maxToolOutput {
				t.Fatalf("tool text is %d bytes, over %d", len(text), maxToolOutput)
			}
			var out struct {
				Truncated bool `json:"output_previews_truncated"`
				Steps     []struct {
					OutputPreview string `json:"output_preview"`
				} `json:"steps"`
			}
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Steps) != len(steps) || !out.Truncated {
				t.Fatalf("got %d steps, truncated=%v; want %d steps, truncated", len(out.Steps), out.Truncated, len(steps))
			}
			encoded := 0
			for _, s := range out.Steps {
				b, _ := json.Marshal(s.OutputPreview)
				encoded += len(b) - len(`""`)
			}
			if encoded > budget || encoded < budget-16 {
				t.Fatalf("output previews encode to %d bytes, want just under the %d-byte budget", encoded, budget)
			}
		})
	}
}

func TestPreviewLoopUnknownTemplateNamesSlug(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"template not found"}}`))
	}))
	defer srv.Close()

	res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "no-such-template"})
	if err != nil {
		t.Fatalf("err = %v, want an isError result", err)
	}
	text := previewText(t, res)
	if !res.IsError || !strings.Contains(text, `"no-such-template"`) || !strings.Contains(text, "list_loop_templates") {
		t.Fatalf("expected an error naming the slug and list_loop_templates, got %q", text)
	}
}

func TestPreviewLoopGraphNotFoundSaysNothingPreviewed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"integration int-9 not found"}}`))
	}))
	defer srv.Close()

	res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{Graph: map[string]any{"nodes": []any{}}})
	if err != nil {
		t.Fatalf("err = %v, want an isError result", err)
	}
	text := previewText(t, res)
	for _, want := range []string{"integration int-9 not found", "nothing was previewed", "create_loop"} {
		if !res.IsError || !strings.Contains(text, want) {
			t.Fatalf("expected an isError result containing %q, got %q", want, text)
		}
	}
	if strings.Contains(text, "capability may be unavailable") {
		t.Fatalf("expected a preview-specific message, got the generic one: %q", text)
	}
}

func TestPreviewLoopRouteUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer srv.Close()
	handler := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))

	for name, args := range map[string]PreviewLoopArgs{
		"template": {TemplateSlug: "some-template"},
		"graph":    {Graph: map[string]any{"nodes": []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, args)
			if err != nil {
				t.Fatalf("err = %v, want an isError result", err)
			}
			text := previewText(t, res)
			if !res.IsError || !strings.Contains(text, "not available") || strings.Contains(text, "tool arguments") {
				t.Fatalf("expected a backend-unavailable error that does not blame the arguments, got %q", text)
			}
		})
	}
}

// TestPreviewLoopForwardsRequestContract pins the exact body each preview mode sends, so
// dropping or renaming any advertised argument fails here.
func TestPreviewLoopForwardsRequestContract(t *testing.T) {
	event := map[string]any{"alert": map[string]any{"name": "HighErrorRate"}}
	graph := map[string]any{"nodes": []any{map[string]any{"id": "trigger"}}}
	cases := []struct {
		name string
		args PreviewLoopArgs
		want map[string]any
	}{
		{
			name: "template with inputs, event and name",
			args: PreviewLoopArgs{
				TemplateSlug: " daily-last9-metrics-report ",
				Inputs:       map[string]any{"recipient": "oncall@example.com"},
				Event:        event,
				Name:         " Daily report ",
			},
			want: map[string]any{
				"templateSlug": "daily-last9-metrics-report",
				"inputs":       map[string]any{"recipient": "oncall@example.com"},
				"event":        event,
				"name":         "Daily report",
			},
		},
		{
			name: "graph with event and name",
			args: PreviewLoopArgs{Graph: graph, Event: event, Name: "Draft"},
			want: map[string]any{"graph": graph, "event": event, "name": "Draft"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"run":{"id":"run_preview_1","status":"completed","dryRun":true},"steps":[]}`))
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.IsError {
				t.Fatalf("unexpected tool error: %s", previewText(t, res))
			}
			if !reflect.DeepEqual(gotBody, tc.want) {
				t.Fatalf("request body mismatch\n got: %v\nwant: %v", gotBody, tc.want)
			}
		})
	}
}

func TestPreviewLoopValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		args PreviewLoopArgs
		want string
	}{
		{"neither", PreviewLoopArgs{}, "template_slug or graph is required"},
		{"both", PreviewLoopArgs{TemplateSlug: "foo", Graph: map[string]any{"nodes": []any{}}}, "not both"},
		{"inputs without slug", PreviewLoopArgs{Graph: map[string]any{"nodes": []any{}}, Inputs: map[string]any{"a": 1}}, "inputs requires template_slug"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var upstreamCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamCalls.Add(1)
				t.Errorf("handler should not call upstream for invalid args: %s", r.URL.Path)
				http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError || !strings.Contains(previewText(t, res), tc.want) {
				t.Fatalf("expected error containing %q, got %q", tc.want, previewText(t, res))
			}
			if n := upstreamCalls.Load(); n != 0 {
				t.Fatalf("invalid args reached upstream %d time(s)", n)
			}
		})
	}
}

// Agents choose arguments from the description, so every schema argument must be named there.
func TestPreviewLoopDescriptionNamesEveryArgument(t *testing.T) {
	args := reflect.TypeOf(PreviewLoopArgs{})
	for i := range args.NumField() {
		name, _, _ := strings.Cut(args.Field(i).Tag.Get("json"), ",")
		if !strings.Contains(prompts.PreviewLoopDescription, "`"+name+"`") {
			t.Errorf("preview_loop description does not document argument %q", name)
		}
	}
}

// Step metadata (node ids, labels, errors, warnings) sits outside the output-preview
// budget, so the whole result needs its own bound; steps that do not fit are counted.
func TestPreviewLoopResultBoundsStepMetadata(t *testing.T) {
	const maxToolOutput = 32 << 10
	cases := map[string]struct {
		steps       int
		label       string
		wantOmitted bool
	}{
		"small graph lists every step": {steps: 5, label: "Fetch alerts"},
		"metadata-heavy graph":         {steps: 60, label: strings.Repeat(`"<&>\`, 400), wantOmitted: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			steps := make([]map[string]any, tc.steps)
			for i := range steps {
				steps[i] = map[string]any{
					"nodeId":  fmt.Sprintf("node_%02d_%s", i, strings.Repeat("n", 200)),
					"label":   tc.label,
					"status":  "failed",
					"error":   strings.Repeat(`"`, 600),
					"warning": strings.Repeat("<", 600),
					"output":  "ok",
				}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"run":   map[string]any{"id": "run_meta", "status": "failed", "dryRun": true},
					"steps": steps,
				})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "meta"})
			if err != nil || res.IsError {
				t.Fatalf("unexpected failure: err=%v res=%+v", err, res)
			}
			text := previewText(t, res)
			if len(text) > maxToolOutput {
				t.Fatalf("tool text is %d bytes, over %d", len(text), maxToolOutput)
			}
			var out struct {
				StepsOmitted *int `json:"steps_omitted"`
				Steps        []struct {
					NodeID string `json:"node_id"`
				} `json:"steps"`
			}
			if err := json.Unmarshal([]byte(text), &out); err != nil {
				t.Fatal(err)
			}
			for i, s := range out.Steps {
				if !strings.HasPrefix(s.NodeID, fmt.Sprintf("node_%02d_", i)) {
					t.Fatalf("step %d is %q; listed steps must be the leading ones, in order", i, s.NodeID)
				}
			}
			if !tc.wantOmitted {
				if out.StepsOmitted != nil || len(out.Steps) != tc.steps {
					t.Fatalf("got %d steps, steps_omitted=%v; want all %d and no steps_omitted", len(out.Steps), out.StepsOmitted, tc.steps)
				}
				return
			}
			if len(out.Steps) == 0 || out.StepsOmitted == nil || len(out.Steps)+*out.StepsOmitted != tc.steps {
				t.Fatalf("got %d steps, steps_omitted=%v; want the leading steps listed and the rest counted, %d in all", len(out.Steps), out.StepsOmitted, tc.steps)
			}
		})
	}
}

// run_id and status sit outside the step fitter, so oversized values fail closed instead
// of pushing the tool text past its cap; the error must not echo them either.
func TestPreviewLoopRejectsOversizedRunFields(t *testing.T) {
	huge := strings.Repeat(`"<&>\`, 8<<10)
	cases := map[string]map[string]any{
		"run id":      {"id": huge, "status": "completed", "dryRun": true},
		"status":      {"id": "run_big_status", "status": huge, "dryRun": true},
		"not dry run": {"id": huge, "status": "completed", "dryRun": false},
	}
	for name, run := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]any{"run": run, "steps": []map[string]any{}})
			}))
			defer srv.Close()

			res, _, err := NewPreviewLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, PreviewLoopArgs{TemplateSlug: "meta"})
			if err == nil {
				t.Fatalf("expected an error for an oversized run field, got %d bytes of tool text", len(previewText(t, res)))
			}
			if len(err.Error()) > 512 || strings.Contains(err.Error(), `"<&>\`) {
				t.Fatalf("error must name the problem without echoing the field, got %d bytes: %.200s", len(err.Error()), err.Error())
			}
		})
	}
}
