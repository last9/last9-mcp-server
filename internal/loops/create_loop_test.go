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

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const createdLoopBody = `{"loop":{"id":"loop-1","name":"Investigate alerts","status":"draft","enabled":false,"actionMode":"simulated","webhookToken":"whk-secret","graph":{"nodes":[{"id":"n1","type":"slack","position":{"x":10,"y":20},"config":{"channel":"","token":"xoxb-secret"}}],"edges":[]}}}`

type createRecorder struct {
	mu     sync.Mutex
	method string
	path   string
	body   map[string]any
}

func newCreateServer(t *testing.T, status int, response string) (*httptest.Server, *createRecorder) {
	t.Helper()
	rec := &createRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.method, rec.path = r.Method, r.URL.Path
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

func TestCreateLoop_FromTemplateMapsParamsToInputsWithSafeDefaults(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{
		TemplateSlug:    " investigate-last9-alert ",
		Params:          map[string]any{"repository": "last9/checkout"},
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
		t.Fatalf("request = %s %s, want POST %s/loops/loops", rec.method, rec.path, orgPrefix)
	}
	want := map[string]any{
		"templateSlug":    "investigate-last9-alert",
		"inputs":          map[string]any{"repository": "last9/checkout"},
		"clientRequestId": "req-1",
		"status":          "draft",
		"actionMode":      "simulated",
		"enabled":         false,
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
	if string(got) != `{"actionMode":"simulated","enabled":false,"name":"Blank","status":"draft"}` {
		t.Fatalf("body = %s", got)
	}
	if !strings.Contains(resultText(t, result), `"loop_id":"loop-2"`) {
		t.Fatalf("result = %s", resultText(t, result))
	}
}

func TestCreateLoop_RequiresTemplateOrNameBeforeCallingAPI(t *testing.T) {
	srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)

	result, err := callCreateLoop(t, srv, CreateLoopArgs{Name: "  ", Params: map[string]any{"repository": "x"}})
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
	if len(got.NextSteps) == 0 || !strings.Contains(strings.Join(got.NextSteps, " "), "get_loop") {
		t.Fatalf("next_steps = %v", got.NextSteps)
	}
	for _, leaked := range []string{"whk-secret", "xoxb-secret", "position", `"graph"`} {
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
	if !result.IsError || !strings.Contains(resultText(t, result), "loop-3") || !strings.Contains(resultText(t, result), "get_loop") {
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

func TestCreateLoop_MapsUpstreamErrorsToNextSteps(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   []string
	}{
		{"not enabled", http.StatusNotFound, `{"error":{"code":"LOOPS_NOT_ENABLED","message":"off"}}`, []string{"not enabled"}},
		{"unknown input", http.StatusUnprocessableEntity, `{"error":{"code":"invalid_request","message":"Unknown template input \"repo\".","field":"inputs.repo"}}`, []string{"inputs.repo", "list_loop_templates", `Unknown template input`}},
		{"client_request_id not accepted", http.StatusUnprocessableEntity, `{"error":{"code":"invalid_request","message":"clientRequestId: Unrecognized key: \"clientRequestId\"","field":"clientRequestId"}}`, []string{"Retry this create without client_request_id"}},
		{"top-level error body", http.StatusUnprocessableEntity, `{"code":"bad","message":"bad input"}`, []string{"bad input", "list_loop_templates"}},
		{"non-JSON error body", http.StatusBadRequest, `template catalog unavailable`, []string{"template catalog unavailable"}},
		{"starter unavailable", http.StatusConflict, `{"error":{"code":"starter_unavailable","message":"This starter can't run here: connect GitHub."}}`, []string{"connect GitHub", "list_loop_templates", "Connectors"}},
		{"forbidden", http.StatusForbidden, `{"error":{"code":"LOOP_EXCEEDS_ROLE","message":"role too low"}}`, []string{"permission", "admin"}},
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
		})
	}
}

func TestJobWrappers_PinTemplateSlugs(t *testing.T) {
	cases := []struct {
		name string
		call func(context.Context, *http.Client, models.Config, map[string]any) (*mcp.CallToolResult, error)
		slug string
	}{
		{
			name: "investigation",
			slug: alertInvestigationTemplate,
			call: func(ctx context.Context, client *http.Client, cfg models.Config, params map[string]any) (*mcp.CallToolResult, error) {
				result, _, err := NewCreateAlertInvestigationLoopHandler(client, cfg)(ctx, nil, CreateAlertInvestigationLoopArgs{Params: params})
				return result, err
			},
		},
		{
			name: "dashboard report",
			slug: dashboardReportTemplate,
			call: func(ctx context.Context, client *http.Client, cfg models.Config, params map[string]any) (*mcp.CallToolResult, error) {
				result, _, err := NewCreateDashboardReportLoopHandler(client, cfg)(ctx, nil, CreateDashboardReportLoopArgs{Params: params})
				return result, err
			},
		},
		{
			name: "alert health",
			slug: alertHealthTemplate,
			call: func(ctx context.Context, client *http.Client, cfg models.Config, params map[string]any) (*mcp.CallToolResult, error) {
				result, _, err := NewCreateAlertHealthLoopHandler(client, cfg)(ctx, nil, CreateAlertHealthLoopArgs{Params: params})
				return result, err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv, rec := newCreateServer(t, http.StatusCreated, createdLoopBody)
			result, err := tc.call(context.Background(), srv.Client(), testCfg(srv.URL+orgPrefix), map[string]any{"channel": "#ops"})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("unexpected error: %s", resultText(t, result))
			}
			rec.mu.Lock()
			defer rec.mu.Unlock()
			if rec.body["templateSlug"] != tc.slug {
				t.Fatalf("templateSlug = %v, want %s", rec.body["templateSlug"], tc.slug)
			}
			inputs, _ := rec.body["inputs"].(map[string]any)
			if inputs["channel"] != "#ops" {
				t.Fatalf("inputs = %v", rec.body["inputs"])
			}
			if rec.body["enabled"] != false || rec.body["status"] != "draft" || rec.body["actionMode"] != "simulated" {
				t.Fatalf("defaults = %v", rec.body)
			}
		})
	}
}
