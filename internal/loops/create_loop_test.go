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
			if _, hasEnabled := rec.body["enabled"]; hasEnabled || rec.body["status"] != "draft" || rec.body["actionMode"] != "simulated" {
				t.Fatalf("defaults = %v", rec.body)
			}
		})
	}
}

func TestCreateDashboardReportLoop_RejectsMissingOrInvalidDashboardBeforeCreate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		key    string
		status int
		body   string
	}{
		{name: "not found", key: "dashboardId", status: http.StatusNotFound, body: `{"error":"not found"}`},
		{name: "invalid id", key: "dashboardId", status: http.StatusBadRequest, body: `{"error":"invalid dashboard id","status":400}`},
		{name: "snake_case key", key: "dashboard_id", status: http.StatusNotFound, body: `{"error":"not found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var postCount int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == orgPrefix+"/dashboards/missing-dash":
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				case r.Method == http.MethodPost && r.URL.Path == orgPrefix+"/loops/loops":
					postCount++
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(createdLoopBody))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			cfg := testCfg(srv.URL + orgPrefix)
			cfg.Region = "us-east-1"
			result, _, err := NewCreateDashboardReportLoopHandler(srv.Client(), cfg)(context.Background(), nil, CreateDashboardReportLoopArgs{
				Params: map[string]any{tc.key: " missing-dash ", "email": "ops@acme.io"},
			})
			if err != nil {
				t.Fatal(err)
			}
			text := resultText(t, result)
			if !result.IsError || !strings.Contains(text, `dashboard "missing-dash" not found or invalid`) || !strings.Contains(text, "list_dashboards") {
				t.Fatalf("unexpected result: %s", text)
			}
			if postCount != 0 {
				t.Fatalf("expected 0 POST /loops/loops calls, got %d", postCount)
			}
		})
	}
}

// The preflight only blocks on a definitive "no such dashboard" answer; other
// read failures leave validation to the Loops API rather than blocking a create.
func TestCreateDashboardReportLoop_CreatesUnlessDashboardDefinitelyMissing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "existing dashboard", status: http.StatusOK, body: `{"dashboard":{"id":"dash-1"}}`},
		{name: "forbidden read", status: http.StatusForbidden, body: `{"error":"forbidden"}`},
		{name: "server error", status: http.StatusInternalServerError, body: `{"error":"boom"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var postCount int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == orgPrefix+"/dashboards/dash-1":
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				case r.Method == http.MethodPost && r.URL.Path == orgPrefix+"/loops/loops":
					postCount++
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(createdLoopBody))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)

			cfg := testCfg(srv.URL + orgPrefix)
			cfg.Region = "us-east-1"
			result, _, err := NewCreateDashboardReportLoopHandler(srv.Client(), cfg)(context.Background(), nil, CreateDashboardReportLoopArgs{
				Params: map[string]any{"dashboardId": "dash-1", "email": "ops@acme.io"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("unexpected error: %s", resultText(t, result))
			}
			if postCount != 1 {
				t.Fatalf("expected 1 POST /loops/loops call, got %d", postCount)
			}
		})
	}
}
