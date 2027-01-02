package loops

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	apiloops "last9-mcp/internal/last9api/loops"
)

const runResponse = `{"run":{"id":"run-9","status":"completed","dryRun":true,"steps":[` +
	`{"nodeId":"trigger","label":"Alert fired","status":"ok"},` +
	`{"nodeId":"notify-1","label":"Post to Slack","status":"skipped","warning":"recipient is not verified"}]}}`

func TestRunLoop_DefaultsToDryRun(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{"POST /loops/loops/loop-1/runs": {body: runResponse}})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatal(err)
	}
	if body := api.seen()[0].Body; body["dryRun"] != true {
		t.Fatalf("body = %+v", body)
	}
	if _, ok := api.seen()[0].Body["dry_run"]; ok {
		t.Fatalf("must not send snake_case dry_run: %+v", api.seen()[0].Body)
	}
	var run apiloops.RunLoopResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &run); err != nil {
		t.Fatal(err)
	}
	if run.RunID != "run-9" || !run.DryRun || len(run.Steps) != 2 || run.Steps[1].Warning != "recipient is not verified" {
		t.Fatalf("run = %+v", run)
	}
	if run.Steps[1].NodeID != "notify-1" {
		t.Fatalf("steps = %+v", run.Steps)
	}
}

func TestRunLoop_ExplicitLiveRunAndEventAreForwarded(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{"POST /loops/loops/loop-1/runs": {body: `{"run":{"id":"run-10","status":"running","dryRun":false}}`}})
	event := map[string]any{"alert": map[string]any{"name": "checkout errors"}}
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1", DryRun: boolPtr(false), Event: event})
	if err != nil {
		t.Fatal(err)
	}
	body := api.seen()[0].Body
	if body["dryRun"] != false {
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

func TestRunLoop_MissingLoopReportsNotFound(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"POST /loops/loops/loop-1/runs": {status: http.StatusNotFound, body: `{"error":{"code":"not_found","message":"missing"}}`},
	})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatalf("err = %v, want not-found tool result", err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, `loop "loop-1" not found`) {
		t.Fatalf("result = %s", text)
	}
}

func TestRunLoop_NotEnabledReturnsSoftError(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"POST /loops/loops/loop-1/runs": {status: http.StatusNotFound, body: `{"error":{"code":"LOOPS_NOT_ENABLED","message":"disabled"}}`},
	})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatalf("err = %v, want soft tool error", err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, "Loops is not enabled") {
		t.Fatalf("result = %s", text)
	}
}

func TestRunLoop_AcceptsMixedCasingAndSanitizesStepMessages(t *testing.T) {
	const mixed = `{"run":{"runId":"run-11","status":"failed","dry_run":true,"steps":[` +
		`{"node_id":"http-1","label":"Webhook","status":"error","error":"Bearer super-secret-token failed","warning":"retry\nlater at https://internal.example/hook"}]}}`
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"POST /loops/loops/loop-1/runs": {body: mixed},
	})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatal(err)
	}
	var run apiloops.RunLoopResponse
	if err := json.Unmarshal([]byte(resultText(t, result)), &run); err != nil {
		t.Fatal(err)
	}
	if run.RunID != "run-11" || !run.DryRun || len(run.Steps) != 1 || run.Steps[0].NodeID != "http-1" {
		t.Fatalf("run = %+v", run)
	}
	if strings.Contains(run.Steps[0].Error, "super-secret-token") {
		t.Fatalf("step error leaked bearer token: %q", run.Steps[0].Error)
	}
	if want := "retry later at [redacted-url]"; run.Steps[0].Warning != want {
		t.Fatalf("step warning = %q, want %q", run.Steps[0].Warning, want)
	}
}

func TestRunLoop_RedactsBareTokensInStepMessages(t *testing.T) {
	const (
		skSecret  = "sk-proj-AbCdEfGhIjKlMnOpQrSt"
		ghpSecret = "ghp_1234567890AbCdEfGhIj"
		jwtSecret = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	)
	const body = `{"run":{"id":"run-12","status":"failed","dryRun":true,"steps":[` +
		`{"nodeId":"n1","status":"error","error":"bad ` + skSecret + ` and ` + ghpSecret + `","warning":"jwt ` + jwtSecret + `"}]}}`
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"POST /loops/loops/loop-1/runs": {body: body},
	})
	result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	for _, secret := range []string{skSecret, ghpSecret, jwtSecret} {
		if strings.Contains(text, secret) {
			t.Fatalf("run_loop leaked bare secret %q: %s", secret, text)
		}
	}
}

func TestRunLoop_ConflictSaysWhyNothingRan(t *testing.T) {
	cases := []struct {
		name, body    string
		want, notWant []string
	}{
		{"draft", `{"error":{"code":"draft","message":"\"checkout\" is a draft. Publish it before it can be triggered."}}`,
			[]string{"Not run", `loop "loop-1" is a draft`, "set_loop_lifecycle", "status=published", "dry_run=true"}, nil},
		{"other reason", `{"error":{"code":"paused","message":"Runs are paused here."}}`, []string{"Not run", "Runs are paused here."}, nil},
		{"no envelope", ``, []string{"Not run", "Conflict"}, nil},
		{"reason with secrets", `{"error":{"code":"paused","message":"Retry at https://internal.example/x or ` +
			`https:\/\/escaped.example\/y with \u0042earer abc123def456ghi789"}}`,
			[]string{"Not run", "Retry at"}, []string{"internal.example", "escaped.example", "abc123def456ghi789"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
				"POST /loops/loops/loop-1/runs": {status: http.StatusConflict, body: tc.body},
			})
			result, _, err := NewRunLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, RunLoopArgs{LoopID: "loop-1", DryRun: boolPtr(false)})
			if err != nil {
				t.Fatalf("err = %v, want an isError result", err)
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
			for _, leak := range tc.notWant {
				if strings.Contains(text, leak) {
					t.Fatalf("result %q leaked %q", text, leak)
				}
			}
			if n := len(api.seen()); n != 1 {
				t.Fatalf("sent %d requests, want exactly 1", n)
			}
		})
	}
}
