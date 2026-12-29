package loops

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
)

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

// A missing list endpoint (backend without runbook support, wrong path) must
// surface as an error, never as an empty runbook list.
func TestListLoopRunbooks_ListNotFoundIsAnError(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loops": {status: http.StatusNotFound, body: `{"error":"not found"}`},
	})
	res, _, err := NewListLoopRunbooksHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, ListLoopRunbooksArgs{})
	if err == nil && !res.IsError {
		t.Fatalf("404 surfaced as a result: %s", resultText(t, res))
	}
}
