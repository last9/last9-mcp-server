package loops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

const fakeRunbooksListBody = `{"loops":[
	{"id":"loop-dry","name":"Triage Latency","status":"published","enabled":true,"action_mode":"simulated","runbook":{"enabled":true,"slug":"triage-latency","summary":"Checks p95 latency","allowLiveRun":false,"inputs":[{"name":"service","required":true,"type":"string"},{"name":"window_minutes","required":false,"type":"number"}]}},
	{"id":"loop-live","name":"Restart Pod","status":"published","enabled":true,"action_mode":"live","runbook":{"enabled":true,"slug":"restart-pod","summary":"Restarts a deployment","allowLiveRun":true,"inputs":[{"name":"service","required":true,"type":"string"},{"name":"force","required":false,"type":"boolean"}]}}
]}`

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
