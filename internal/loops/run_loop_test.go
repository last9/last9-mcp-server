package loops

import (
	"context"
	"encoding/json"
	"testing"

	apiloops "last9-mcp/internal/last9api/loops"
)

const runResponse = `{"run_id":"run-9","status":"completed","dry_run":true,"steps":[` +
	`{"node_id":"trigger","label":"Alert fired","status":"ok"},` +
	`{"node_id":"notify-1","label":"Post to Slack","status":"skipped","warning":"recipient is not verified"}]}`

func TestRunLoop_DefaultsToDryRun(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{"POST /loops/loop-1/runs": {body: runResponse}})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatal(err)
	}
	if body := api.seen()[0].Body; body["dry_run"] != true {
		t.Fatalf("body = %+v", body)
	}
	var run apiloops.RunLoopResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &run); err != nil {
		t.Fatal(err)
	}
	if run.RunID != "run-9" || !run.DryRun || len(run.Steps) != 2 || run.Steps[1].Warning != "recipient is not verified" {
		t.Fatalf("run = %+v", run)
	}
}

func TestRunLoop_ExplicitLiveRunAndEventAreForwarded(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{"POST /loops/loop-1/runs": {body: `{"id":"run-10","status":"running","dry_run":false}`}})
	event := map[string]any{"alert": map[string]any{"name": "checkout errors"}}
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1", DryRun: boolPtr(false), Event: event})
	if err != nil {
		t.Fatal(err)
	}
	body := api.seen()[0].Body
	if body["dry_run"] != false {
		t.Fatalf("body = %+v", body)
	}
	if alert, _ := body["event"].(map[string]any)["alert"].(map[string]any); alert["name"] != "checkout errors" {
		t.Fatalf("event = %+v", body["event"])
	}
	var run apiloops.RunLoopResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &run); err != nil {
		t.Fatal(err)
	}
	if run.RunID != "run-10" || run.DryRun || run.Steps == nil {
		t.Fatalf("run = %+v", run)
	}
}
