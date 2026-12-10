package loops

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"last9-mcp/internal/auth"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const createdLoopBody = `{"loop":{"id":"loop-1","name":"Investigate alerts","status":"draft","enabled":false,"actionMode":"simulated","webhookToken":"whk-secret","graph":{"nodes":[{"id":"n1","type":"slack","position":{"x":10,"y":20},"config":{"channel":"","token":"xoxb-secret"}}],"edges":[]}}}`

type createRecorder struct {
	mu     sync.Mutex
	method string
	path   string
	body   map[string]any
	auth   string
}

func newCreateServer(t *testing.T, status int, response string) (*httptest.Server, *createRecorder) {
	t.Helper()
	rec := &createRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.method, rec.path, rec.auth = r.Method, r.URL.Path, r.Header.Get("X-LAST9-API-TOKEN")
		if err := json.Unmarshal(raw, &rec.body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		rec.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func callCreateLoop(t *testing.T, srv *httptest.Server, args CreateLoopArgs) (*mcp.CallToolResult, error) {
	t.Helper()
	result, _, err := NewCreateLoopHandler(srv.Client(), testCfg(srv.URL+orgPrefix))(context.Background(), nil, args)
	return result, err
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		t.Fatalf("empty result: %#v", result)
	}
	return result.Content[0].(*mcp.TextContent).Text
}

func TestCreateLoop_FromTemplateForwardsInputsWithSafeDefaults(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{
		TemplateSlug:    " investigate-last9-alert ",
		Inputs:          map[string]any{"repository": "last9/checkout"},
		ClientRequestID: "req-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %s", resultText(t, result))
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.method != http.MethodPost || rec.path != orgPrefix+"/loops/loops" {
		t.Fatalf("request = %s %s, want POST %s", rec.method, rec.path, orgPrefix+"/loops/loops")
	}
	want := map[string]any{
		"templateSlug":    "investigate-last9-alert",
		"inputs":          map[string]any{"repository": "last9/checkout"},
		"clientRequestId": "req-1",
		"status":          "draft",
		"actionMode":      "simulated",
	}
	got, _ := json.Marshal(rec.body)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Fatalf("body = %s, want %s", got, wantJSON)
	}
}

func TestCreateLoop_NameOnlySendsNoTemplateFields(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, `{"loop":{"id":"loop-2","name":"Blank","status":"draft","enabled":false,"actionMode":"simulated","graph":{"nodes":[],"edges":[]}}}`)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{Name: "Blank"})
	if err != nil {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	got, _ := json.Marshal(rec.body)
	if string(got) != `{"actionMode":"simulated","name":"Blank","status":"draft"}` {
		t.Fatalf("body = %s", got)
	}
	if !strings.Contains(resultText(t, result), `"loop_id":"loop-2"`) {
		t.Fatalf("result = %s", resultText(t, result))
	}
}

func TestCreateLoop_RequiresTemplateOrNameBeforeCallingAPI(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{Name: "  ", Inputs: map[string]any{"repository": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(resultText(t, result), "list_loop_templates") {
		t.Fatalf("result = %#v", result)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.method != "" {
		t.Fatalf("API called: %s %s", rec.method, rec.path)
	}
}

func TestCreateLoop_ReturnsCompactSummaryWithoutSecrets(t *testing.T) {
	srv, _ := newCreateServer(t, http.StatusCreated, createdLoopBody)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{TemplateSlug: "investigate-last9-alert"})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	var got CreatedLoop
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	if got.LoopID != "loop-1" || got.Status != "draft" || got.Enabled || got.ActionMode != "simulated" {
		t.Fatalf("summary = %+v", got)
	}
	if len(got.SetupGaps) != 1 || got.SetupGaps[0] != "slack channel is unset" {
		t.Fatalf("setup_gaps = %v", got.SetupGaps)
	}
	if !strings.Contains(got.NextStep, "run_loop") || !strings.Contains(got.NextStep, "dry_run") {
		t.Fatalf("next_step = %q", got.NextStep)
	}
	for _, leaked := range []string{"whk-secret", "xoxb-secret", "position", "graph"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("result leaks %q: %s", leaked, text)
		}
	}
}

func TestCreateLoop_FlagsCreatedLoopThatIsNotSafe(t *testing.T) {
	srv, _ := newCreateServer(t, http.StatusCreated, `{"loop":{"id":"loop-3","name":"x","status":"published","enabled":true,"actionMode":"live","graph":{"nodes":[{"id":"a"}],"edges":[]}}}`)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(resultText(t, result), "loop-3") || !strings.Contains(resultText(t, result), "set_loop_lifecycle") {
		t.Fatalf("result = %s", resultText(t, result))
	}
}

func TestCreateLoop_UnusableResponseIsUnknownOutcome(t *testing.T) {
	srv, _ := newCreateServer(t, http.StatusCreated, `{"loop":{}}`)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{Name: "x"})
	if err == nil && (result == nil || !result.IsError) {
		t.Fatalf("want an error for a create response without an id, got %#v", result)
	}
}

// The Loops API records the bearer's user as the loop's acting user, so a hosted
// caller's token must be sent instead of the server's org token.
func TestCreateLoop_SendsCallerTokenOverOrgToken(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)

	ctx := auth.WithRequestToken(context.Background(), "caller-token")
	result, _, err := NewCreateLoopHandler(srv.Client(), testCfg(srv.URL+orgPrefix))(ctx, nil, CreateLoopArgs{TemplateSlug: "investigate-last9-alert"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %s", resultText(t, result))
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.auth != "Bearer caller-token" {
		t.Fatalf("X-LAST9-API-TOKEN = %q, want the caller's bearer token", rec.auth)
	}
}

func TestCreateLoop_MapsUpstreamErrorsToNextSteps(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   []string
		reject []string
	}{
		{"not enabled", http.StatusNotFound, `{"error":{"code":"LOOPS_NOT_ENABLED","message":"off"}}`, []string{"not enabled"}, nil},
		{"unknown input", http.StatusUnprocessableEntity, `{"error":{"code":"invalid_request","message":"Unknown template input \"repo\".","field":"inputs.repo"}}`, []string{"inputs.repo", "list_loop_templates", `Unknown template input`}, nil},
		{"starter unavailable", http.StatusConflict, `{"error":{"code":"starter_unavailable","message":"This starter can't run here: connect GitHub."}}`, []string{"connect GitHub", "list_loop_templates", "Connectors"}, nil},
		{"forbidden", http.StatusForbidden, `{"error":{"code":"LOOP_EXCEEDS_ROLE","message":"role too low"}}`, []string{"permission", "admin"}, nil},
		// A viewer token can be refused before the Loops API sees it, without its envelope.
		{"forbidden without envelope", http.StatusForbidden, `{"message":"Forbidden"}`, []string{"permission", "admin"}, []string{"loop: .", ":  "}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newCreateServer(t, tc.status, tc.body)
			result, err := callCreateLoop(t, srv, CreateLoopArgs{TemplateSlug: "investigate-last9-alert"})
			if err != nil {
				t.Fatalf("want an isError result, got error %v", err)
			}
			text := resultText(t, result)
			if !result.IsError {
				t.Fatalf("not isError: %s", text)
			}
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Fatalf("result %q missing %q", text, w)
				}
			}
			for _, r := range tc.reject {
				if strings.Contains(text, r) {
					t.Fatalf("result %q contains %q", text, r)
				}
			}
		})
	}
}
