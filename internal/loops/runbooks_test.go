package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const fakeRunbooksListBody = `{"loops":[
	{"id":"loop-dry","name":"Triage Latency","status":"published","enabled":true,"action_mode":"simulated","runbook":{"enabled":true,"slug":"triage-latency","summary":"Checks p95 latency","allowLiveRun":false,"inputs":[{"name":"service","required":true,"type":"string"},{"name":"window_minutes","required":false,"type":"number"}]}},
	{"id":"loop-live","name":"Restart Pod","status":"published","enabled":true,"action_mode":"live","runbook":{"enabled":true,"slug":"restart-pod","summary":"Restarts a deployment","allowLiveRun":true,"inputs":[{"name":"service","required":true,"type":"string"},{"name":"force","required":false,"type":"boolean"}]}}
]}`

func TestListLoopRunbooks_FiltersByQuery(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops": {body: fakeRunbooksListBody},
	})
	result, _, err := NewListLoopRunbooksHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, ListLoopRunbooksArgs{Query: "restart"})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Count    int `json:"count"`
		Runbooks []struct {
			ID string `json:"id"`
		} `json:"runbooks"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Runbooks[0].ID != "loop-live" {
		t.Fatalf("unexpected runbooks payload: %+v", payload)
	}
}

// The backend may ignore ?runbooks=true (older deployments), so the list must
// drop loops that have not opted in rather than present them as runbooks.
func TestListLoopRunbooks_DropsLoopsNotOptedIn(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops": {body: `{"loops":[
			{"id":"loop-plain","name":"Plain Loop","status":"published","enabled":true},
			{"id":"loop-off","name":"Disabled Runbook","status":"published","enabled":true,"runbook":{"enabled":false,"slug":"off"}},
			{"id":"loop-on","name":"Enabled Runbook","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"on"}}
		]}`},
	})
	result, _, err := NewListLoopRunbooksHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, ListLoopRunbooksArgs{})
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Count    int `json:"count"`
		Runbooks []struct {
			ID string `json:"id"`
		} `json:"runbooks"`
	}
	if err := json.Unmarshal([]byte(resultText(t, result)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || len(payload.Runbooks) != 1 || payload.Runbooks[0].ID != "loop-on" {
		t.Fatalf("want only loop-on, got %+v", payload)
	}
}

// Only a published, enabled Loop with runbook.enabled=true is a runbook, even
// when the backend ignores ?runbooks=true and returns every loop.
func TestRunbookEligibility_AllStateCombinations(t *testing.T) {
	for _, published := range []bool{false, true} {
		for _, enabled := range []bool{false, true} {
			for _, optedIn := range []bool{false, true} {
				status := "draft"
				if published {
					status = "published"
				}
				eligible := published && enabled && optedIn
				body := fmt.Sprintf(`{"loops":[{"id":"loop-x","name":"X","status":%q,"enabled":%t,"runbook":{"enabled":%t,"slug":"rb-x","allowLiveRun":true}}]}`, status, enabled, optedIn)
				t.Run(fmt.Sprintf("status=%s/enabled=%t/runbook.enabled=%t", status, enabled, optedIn), func(t *testing.T) {
					api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
						"GET /loops/loops":              {body: body},
						"POST /loops/loops/loop-x/runs": {body: `{"run":{"id":"run-x","status":"running","dryRun":false}}`},
					})
					cfg := testCfg(srv.URL)

					listRes, _, err := NewListLoopRunbooksHandler(srv.Client(), cfg)(context.Background(), nil, ListLoopRunbooksArgs{})
					if err != nil {
						t.Fatal(err)
					}
					var payload struct {
						Count int `json:"count"`
					}
					if err := json.Unmarshal([]byte(resultText(t, listRes)), &payload); err != nil {
						t.Fatal(err)
					}
					if listed := payload.Count == 1; listed != eligible {
						t.Fatalf("listed=%t, want %t", listed, eligible)
					}

					runRes, _, err := NewRunLoopRunbookHandler(srv.Client(), cfg)(context.Background(), nil, RunLoopRunbookArgs{Runbook: "rb-x", DryRun: boolPtr(false)})
					if err != nil {
						t.Fatal(err)
					}
					posted := false
					for _, req := range api.seen() {
						posted = posted || req.Method == http.MethodPost
					}
					if posted != eligible || runRes.IsError == eligible {
						t.Fatalf("posted=%t isError=%t, want posted=%t: %s", posted, runRes.IsError, eligible, resultText(t, runRes))
					}
				})
			}
		}
	}
}

func TestRunLoopRunbook_DryRunHappyPath(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops":                {body: fakeRunbooksListBody},
		"POST /loops/loops/loop-dry/runs": {body: `{"run":{"id":"run-rb-1","status":"completed","dryRun":true}}`},
	})
	result, _, err := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopRunbookArgs{
		Runbook: "triage-latency",
		Inputs:  map[string]any{"service": "payments", "window_minutes": float64(15)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %s", resultText(t, result))
	}
	reqs := api.seen()
	if len(reqs) != 2 || reqs[1].Body["dryRun"] != true {
		t.Fatalf("unexpected requests: %+v", reqs)
	}
}

// Slugs may look like loop IDs, so an exact ID must win over an earlier
// runbook whose slug happens to equal it; otherwise the wrong Loop runs.
func TestRunLoopRunbook_ExactIDWinsOverEarlierSlug(t *testing.T) {
	for _, tc := range []struct {
		name, target, wantPath string
		body                   string
	}{
		{
			name:     "slug collides with later loop id",
			target:   "loop-target",
			wantPath: "/loops/loops/loop-target/runs",
			body: `{"loops":[
				{"id":"loop-wrong","name":"Wrong","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"loop-target","allowLiveRun":true}},
				{"id":"loop-target","name":"Target","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"target","allowLiveRun":true}}
			]}`,
		},
		{
			name:     "unique slug still resolves",
			target:   "Target",
			wantPath: "/loops/loops/loop-target/runs",
			body: `{"loops":[
				{"id":"loop-wrong","name":"Wrong","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"wrong","allowLiveRun":true}},
				{"id":"loop-target","name":"Target","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"target","allowLiveRun":true}}
			]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
				"GET /loops/loops":                   {body: tc.body},
				"POST /loops/loops/loop-target/runs": {body: `{"run":{"id":"run-t","status":"running","dryRun":true}}`},
				"POST /loops/loops/loop-wrong/runs":  {body: `{"run":{"id":"run-w","status":"running","dryRun":true}}`},
			})
			result, _, err := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopRunbookArgs{Runbook: tc.target})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("unexpected error: %s", resultText(t, result))
			}
			reqs := api.seen()
			if len(reqs) != 2 || reqs[1].Path != tc.wantPath {
				t.Fatalf("want POST %s, got %+v", tc.wantPath, reqs)
			}
		})
	}
}

// The backend does not enforce unique slugs and list order shifts with edits,
// so a slug shared by several runbooks must be refused, never resolved to one.
func TestRunLoopRunbook_AmbiguousSlugDoesNotStartARun(t *testing.T) {
	for _, slugs := range [][2]string{{"triage", "triage"}, {"triage", "Triage"}} {
		t.Run(slugs[0]+"/"+slugs[1], func(t *testing.T) {
			api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
				"GET /loops/loops": {body: `{"loops":[
					{"id":"loop-first","name":"First","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"` + slugs[0] + `","allowLiveRun":true}},
					{"id":"loop-second","name":"Second","status":"published","enabled":true,"runbook":{"enabled":true,"slug":"` + slugs[1] + `","allowLiveRun":true}}
				]}`},
				"POST /loops/loops/loop-first/runs":  {body: `{"run":{"id":"run-1","status":"running","dryRun":true}}`},
				"POST /loops/loops/loop-second/runs": {body: `{"run":{"id":"run-2","status":"running","dryRun":true}}`},
			})
			result, _, err := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopRunbookArgs{Runbook: "triage"})
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Fatalf("want ambiguity error, got success: %s", resultText(t, result))
			}
			text := resultText(t, result)
			for _, want := range []string{"ambiguous", "loop-first", "loop-second"} {
				if !strings.Contains(text, want) {
					t.Errorf("error %q missing %q", text, want)
				}
			}
			if reqs := api.seen(); len(reqs) != 1 {
				t.Fatalf("want only the list request, got %+v", reqs)
			}
		})
	}
}

func TestRunLoopRunbook_ValidatesInputsAndGovernance(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops":                 {body: fakeRunbooksListBody},
		"POST /loops/loops/loop-live/runs": {body: `{"run":{"id":"run-rb-2","status":"running","dryRun":false}}`},
	})
	handler := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))

	// Unknown runbook
	res, _, _ := handler(context.Background(), nil, RunLoopRunbookArgs{Runbook: "missing"})
	if !res.IsError || !strings.Contains(resultText(t, res), "not found") {
		t.Fatalf("expected not found, got: %s", resultText(t, res))
	}

	// Missing required input
	res, _, _ = handler(context.Background(), nil, RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{}})
	if !res.IsError || !strings.Contains(resultText(t, res), "missing required input \"service\"") {
		t.Fatalf("expected missing required input, got: %s", resultText(t, res))
	}

	// Wrong input type
	res, _, _ = handler(context.Background(), nil, RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api", "window_minutes": "15"}})
	if !res.IsError || !strings.Contains(resultText(t, res), "must be a number") {
		t.Fatalf("expected type error, got: %s", resultText(t, res))
	}

	// Live run refused when allowLiveRun=false
	res, _, _ = handler(context.Background(), nil, RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api"}, DryRun: boolPtr(false)})
	if !res.IsError || !strings.Contains(resultText(t, res), "allowLiveRun=false") {
		t.Fatalf("expected live run refusal, got: %s", resultText(t, res))
	}

	// Live run allowed when allowLiveRun=true
	res, _, err := handler(context.Background(), nil, RunLoopRunbookArgs{Runbook: "restart-pod", Inputs: map[string]any{"service": "api", "force": true}, DryRun: boolPtr(false)})
	if err != nil || res.IsError {
		t.Fatalf("expected live run success, got err=%v res=%s", err, resultText(t, res))
	}
}

func TestRunLoopRunbook_RejectionsNeverStartARun(t *testing.T) {
	cases := []struct {
		name string
		args RunLoopRunbookArgs
		want string
	}{
		{"missing runbook", RunLoopRunbookArgs{}, "runbook is required"},
		{"unknown runbook", RunLoopRunbookArgs{Runbook: "missing"}, "not found"},
		{"missing required input", RunLoopRunbookArgs{Runbook: "triage-latency"}, `missing required input "service"`},
		{"string for number", RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api", "window_minutes": "5"}}, "must be a number"},
		{"number for boolean", RunLoopRunbookArgs{Runbook: "restart-pod", Inputs: map[string]any{"service": "api", "force": float64(1)}}, "must be a boolean"},
		{"undeclared input", RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api", "namespace": "prod"}}, `undeclared input "namespace"`},
		{"live without allowLiveRun", RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api"}, DryRun: boolPtr(false)}, "allowLiveRun=false"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
				"GET /loops/loops":                 {body: fakeRunbooksListBody},
				"POST /loops/loops/loop-dry/runs":  {body: `{"run":{"id":"run-x","status":"completed","dryRun":true}}`},
				"POST /loops/loops/loop-live/runs": {body: `{"run":{"id":"run-y","status":"completed","dryRun":true}}`},
			})
			res, _, err := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if !res.IsError || !strings.Contains(resultText(t, res), tc.want) {
				t.Fatalf("want error containing %q, got: %s", tc.want, resultText(t, res))
			}
			for _, req := range api.seen() {
				if req.Method != http.MethodGet {
					t.Fatalf("rejected call reached upstream: %+v", req)
				}
			}
		})
	}
}

// A missing list endpoint (backend without runbook support, wrong path) must
// surface as an error, never as an empty runbook list or a run request.
func TestRunbookTools_ListNotFoundIsAnError(t *testing.T) {
	routes := map[string]fakeResponse{
		"GET /loops/loops": {status: http.StatusNotFound, body: `{"error":"not found"}`},
	}
	t.Run("list_loop_runbooks", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, routes)
		res, _, err := NewListLoopRunbooksHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, ListLoopRunbooksArgs{})
		if err == nil && !res.IsError {
			t.Fatalf("404 surfaced as a result: %s", resultText(t, res))
		}
	})
	t.Run("run_loop_runbook", func(t *testing.T) {
		api, srv := newFakeLoopsAPI(t, routes)
		res, _, err := NewRunLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api"}})
		if err == nil && !res.IsError {
			t.Fatalf("404 surfaced as a result: %s", resultText(t, res))
		}
		for _, req := range api.seen() {
			if req.Method != http.MethodGet {
				t.Fatalf("list failure reached the run endpoint: %+v", req)
			}
		}
	})
}
