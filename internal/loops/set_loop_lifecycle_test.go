package loops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"last9-mcp/internal/utils"
)

const loopV3 = `{"id":"loop-1","name":"triage","status":"draft","enabled":false,"action_mode":"simulated","version":3}`

func boolPtr(b bool) *bool    { return &b }
func int64Ptr(v int64) *int64 { return &v }

func TestSetLoopLifecycle_PublishWithoutEnableSendsCurrentVersion(t *testing.T) {
	var (
		mu   sync.Mutex
		reqs []recordedRequest
		gets int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := recordedRequest{Method: r.Method, Path: r.URL.Path}
		if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
			if err := json.Unmarshal(raw, &rec.Body); err != nil {
				t.Errorf("body: %s", raw)
			}
		}
		mu.Lock()
		reqs = append(reqs, rec)
		mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /loops/loops/loop-1":
			mu.Lock()
			gets++
			n := gets
			mu.Unlock()
			if n == 1 {
				_, _ = io.WriteString(w, loopV3)
				return
			}
			_, _ = io.WriteString(w, `{"id":"loop-1","name":"triage","status":"published","enabled":false,"action_mode":"simulated","version":4}`)
		case "PATCH /loops/loops/loop-1":
			_, _ = io.WriteString(w, `{"loop":{"id":"loop-1","version":4}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "published"})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || !strings.Contains(resultText(t, result), `"status":"published"`) {
		t.Fatalf("result = %s", resultText(t, result))
	}
	mu.Lock()
	defer mu.Unlock()
	var patch *recordedRequest
	for i := range reqs {
		if reqs[i].Method == http.MethodPatch {
			patch = &reqs[i]
		}
	}
	if patch == nil || patch.Body["status"] != "published" || patch.Body["expectedVersion"] != float64(3) {
		t.Fatalf("patch = %+v; requests = %+v", patch, reqs)
	}
	if _, ok := patch.Body["enabled"]; ok {
		t.Fatalf("publish must not send enabled: %+v", patch.Body)
	}
	if _, ok := patch.Body["actionMode"]; ok {
		t.Fatalf("publish must not send actionMode: %+v", patch.Body)
	}
}

func TestSetLoopLifecycle_ExplicitVersionSkipsReadBeforePatch(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"PATCH /loops/loops/loop-1": {body: `{"loop":{"id":"loop-1","version":8}}`},
		"GET /loops/loops/loop-1":   {body: loopV3},
	})
	_, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Enabled: boolPtr(false), Version: int64Ptr(7)})
	if err != nil {
		t.Fatal(err)
	}
	reqs := api.seen()
	if len(reqs) < 1 || reqs[0].Method != http.MethodPatch || reqs[0].Body["expectedVersion"] != float64(7) || reqs[0].Body["enabled"] != false {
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
		"GET /loops/loops/loop-1": {body: loopV3},
		"PATCH /loops/loops/loop-1": {status: http.StatusUnprocessableEntity, body: `{"error":{"code":"invalid_request","message":"Fix this loop before enabling","issues":[` +
			`{"node":"notify-1","field":"channel","message":"slack connector is not connected"},` +
			`{"nodeId":"trigger-2","field":"query","message":"missing filter"}]}}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Enabled: boolPtr(true)})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, "node notify-1 field channel: slack connector is not connected") {
		t.Fatalf("result = %s", text)
	}
	if !strings.Contains(text, "node trigger-2 field query: missing filter") {
		t.Fatalf("missing camelCase nodeId issue: %s", text)
	}
	if strings.Contains(text, "- Fix this loop before enabling") {
		t.Fatalf("unexpected duplicate error.message bullet when issues are present: %s", text)
	}
}

func TestSetLoopLifecycle_PostPatchGetFailureMarksOutcomeUnknown(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"PATCH /loops/loops/loop-1": {body: `{"loop":{"id":"loop-1","version":4}}`},
		"GET /loops/loops/loop-1":   {status: http.StatusInternalServerError, body: `{"error":"boom"}`},
	})
	_, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", Status: "published", Version: int64Ptr(3)})
	var unknown *utils.WriteOutcomeUnknownError
	if !errors.As(err, &unknown) {
		t.Fatalf("err = %v, want *utils.WriteOutcomeUnknownError", err)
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
		"GET /loops/loops/loop-1":   {body: loopV3},
		"PATCH /loops/loops/loop-1": {body: `{"loop":{"id":"loop-1","version":4}}`},
	})
	result, _, err := NewSetLoopLifecycleHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, SetLoopLifecycleArgs{LoopID: "loop-1", ActionMode: "Live", ConfirmLive: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("result = %s", resultText(t, result))
	}
	reqs := api.seen()
	var patch *recordedRequest
	for i := range reqs {
		if reqs[i].Method == http.MethodPatch {
			patch = &reqs[i]
		}
	}
	if patch == nil || patch.Body["actionMode"] != "live" {
		t.Fatalf("patch = %+v; requests = %+v", patch, reqs)
	}
}

func TestSetLoopLifecycle_VersionConflictTellsAgentToReread(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"PATCH /loops/loops/loop-1": {status: http.StatusConflict, body: `{"error":{"code":"conflict","message":"version mismatch"}}`},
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
