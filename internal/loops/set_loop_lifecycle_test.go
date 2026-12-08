package loops

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

const loopV3 = `{"id":"loop-1","name":"triage","status":"draft","enabled":false,"action_mode":"simulated","version":3}`

func boolPtr(b bool) *bool    { return &b }
func int64Ptr(v int64) *int64 { return &v }

func TestSetLoopLifecycle_PublishWithoutEnableSendsCurrentVersion(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loop-1":   {body: loopV3},
		"PATCH /loops/loop-1": {body: `{"id":"loop-1","name":"triage","status":"published","enabled":false,"action_mode":"simulated","version":4}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "published"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(resultText(t, result), `"status":"published"`) {
		t.Fatalf("result = %s", resultText(t, result))
	}
	reqs := api.seen()
	patch := reqs[len(reqs)-1]
	if patch.Method != http.MethodPatch || patch.Body["status"] != "published" || patch.Body["version"] != float64(3) {
		t.Fatalf("patch = %+v", patch)
	}
	if _, ok := patch.Body["enabled"]; ok {
		t.Fatalf("publish must not send enabled: %+v", patch.Body)
	}
}

func TestSetLoopLifecycle_ExplicitVersionSkipsRead(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"PATCH /loops/loop-1": {body: loopV3},
	})
	_, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Enabled: boolPtr(false), Version: int64Ptr(7)})
	if err != nil {
		t.Fatal(err)
	}
	reqs := api.seen()
	if len(reqs) != 1 || reqs[0].Body["version"] != float64(7) || reqs[0].Body["enabled"] != false {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestSetLoopLifecycle_NegativeVersionRefusedBeforeIO(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, nil)
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "draft", Version: int64Ptr(-1)})
	if err != nil {
		t.Fatal(err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, "version") {
		t.Fatalf("result = %s", text)
	}
	if n := len(api.seen()); n != 0 {
		t.Fatalf("refused call sent %d requests", n)
	}
}

func TestSetLoopLifecycle_EnableSurfacesGraphValidationNodes(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loop-1": {body: loopV3},
		"PATCH /loops/loop-1": {status: http.StatusUnprocessableEntity, body: `{"error_details":{"code":"GRAPH_INVALID","errors":[` +
			`{"node_id":"notify-1","field":"channel","message":"slack connector is not connected"}]}}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Enabled: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, "node notify-1 field channel: slack connector is not connected") {
		t.Fatalf("result = %s", text)
	}
}

func TestSetLoopLifecycle_LiveRefusedWithoutConfirmation(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, nil)
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", ActionMode: "live"})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, "confirm_live=true") || !strings.Contains(text, "real actions") {
		t.Fatalf("result = %s", text)
	}
	if n := len(api.seen()); n != 0 {
		t.Fatalf("refused call sent %d requests", n)
	}
}

func TestSetLoopLifecycle_LiveAllowedWithConfirmation(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"GET /loops/loop-1":   {body: loopV3},
		"PATCH /loops/loop-1": {body: `{"id":"loop-1","name":"triage","action_mode":"live","version":4}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", ActionMode: "Live", ConfirmLive: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result = %s", resultText(t, result))
	}
	reqs := api.seen()
	if patch := reqs[len(reqs)-1]; patch.Body["action_mode"] != "live" {
		t.Fatalf("patch = %+v", patch)
	}
}

func TestSetLoopLifecycle_VersionConflictTellsAgentToReread(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"PATCH /loops/loop-1": {status: http.StatusConflict, body: `{"error":"version mismatch"}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "draft", Version: int64Ptr(2)})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, "modified since the version you sent") || !strings.Contains(text, "get_loop") {
		t.Fatalf("result = %s", text)
	}
}

func TestSetLoopLifecycle_RejectsInvalidArgumentsBeforeCallingAPI(t *testing.T) {
	tests := map[string]SetLoopLifecycleArgs{
		"missing id":     {Status: "published"},
		"nothing to set": {LoopID: "loop-1"},
		"unknown status": {LoopID: "loop-1", Status: "archived"},
		"unknown mode":   {LoopID: "loop-1", ActionMode: "shadow"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			api, srv := newFakeLoopsAPI(t, nil)
			result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, args)
			if err != nil || !result.IsError {
				t.Fatalf("err=%v result=%+v", err, result)
			}
			if n := len(api.seen()); n != 0 {
				t.Fatalf("sent %d requests", n)
			}
		})
	}
}
