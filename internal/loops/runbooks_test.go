package loops

import (
	"context"
	"encoding/json"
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

func TestInvokeLoopRunbook_DryRunHappyPath(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops":                {body: fakeRunbooksListBody},
		"POST /loops/loops/loop-dry/runs": {body: `{"run":{"id":"run-rb-1","status":"completed","dryRun":true}}`},
	})
	result, _, err := NewInvokeLoopRunbookHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, InvokeLoopRunbookArgs{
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

func TestInvokeLoopRunbook_ValidatesInputsAndGovernance(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops":                 {body: fakeRunbooksListBody},
		"POST /loops/loops/loop-live/runs": {body: `{"run":{"id":"run-rb-2","status":"running","dryRun":false}}`},
	})
	handler := NewInvokeLoopRunbookHandler(srv.Client(), testCfg(srv.URL))

	// Unknown runbook
	res, _, _ := handler(context.Background(), nil, InvokeLoopRunbookArgs{Runbook: "missing"})
	if !res.IsError || !strings.Contains(resultText(t, res), "not found") {
		t.Fatalf("expected not found, got: %s", resultText(t, res))
	}

	// Missing required input
	res, _, _ = handler(context.Background(), nil, InvokeLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{}})
	if !res.IsError || !strings.Contains(resultText(t, res), "missing required input \"service\"") {
		t.Fatalf("expected missing required input, got: %s", resultText(t, res))
	}

	// Wrong input type
	res, _, _ = handler(context.Background(), nil, InvokeLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api", "window_minutes": "15"}})
	if !res.IsError || !strings.Contains(resultText(t, res), "must be a number") {
		t.Fatalf("expected type error, got: %s", resultText(t, res))
	}

	// Live run refused when allowLiveRun=false
	res, _, _ = handler(context.Background(), nil, InvokeLoopRunbookArgs{Runbook: "triage-latency", Inputs: map[string]any{"service": "api"}, DryRun: boolPtr(false)})
	if !res.IsError || !strings.Contains(resultText(t, res), "allowLiveRun=false") {
		t.Fatalf("expected live run refusal, got: %s", resultText(t, res))
	}

	// Live run allowed when allowLiveRun=true
	res, _, err := handler(context.Background(), nil, InvokeLoopRunbookArgs{Runbook: "restart-pod", Inputs: map[string]any{"service": "api", "force": true}, DryRun: boolPtr(false)})
	if err != nil || res.IsError {
		t.Fatalf("expected live run success, got err=%v res=%s", err, resultText(t, res))
	}
}
