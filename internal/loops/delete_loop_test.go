package loops

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestDeleteLoop_RefusedWithoutConfirm(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, nil)
	result, _, err := NewDeleteLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, DeleteLoopArgs{LoopID: "loop-1"})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, result)
	if !result.IsError || !strings.Contains(text, `confirm=true`) || !strings.Contains(text, "permanently") {
		t.Fatalf("result = %s", text)
	}
	if n := len(api.seen()); n != 0 {
		t.Fatalf("refused delete sent %d requests", n)
	}
}

func TestDeleteLoop_DeletesWithConfirm(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{"DELETE /loops/loops/loop-1": {status: http.StatusNoContent}})
	result, _, err := NewDeleteLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, DeleteLoopArgs{LoopID: "loop-1", Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || resultText(t, result) != `{"id":"loop-1","deleted":true}` {
		t.Fatalf("result = %s", resultText(t, result))
	}
	if reqs := api.seen(); len(reqs) != 1 || reqs[0].Method != http.MethodDelete || reqs[0].Path != "/loops/loops/loop-1" {
		t.Fatalf("requests = %+v", reqs)
	}
}

func TestDeleteLoop_MissingLoopReportsNotFound(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"DELETE /loops/loops/loop-1": {status: http.StatusNotFound, body: `{"error":{"code":"not_found","message":"missing"}}`},
	})
	result, _, err := NewDeleteLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, DeleteLoopArgs{LoopID: "loop-1", Confirm: true})
	if err != nil {
		t.Fatalf("err = %v, want not-found tool result", err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, `loop "loop-1" not found`) {
		t.Fatalf("result = %s", text)
	}
}

func TestDeleteLoop_ForbiddenNamesDeleteScope(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"DELETE /loops/loops/loop-1": {status: http.StatusForbidden, body: `{"error":{"code":"forbidden","message":"insufficient scope"}}`},
	})
	result, _, err := NewDeleteLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, DeleteLoopArgs{LoopID: "loop-1", Confirm: true})
	if err != nil {
		t.Fatalf("err = %v, want scope tool error", err)
	}
	want := "deleting a loop requires a delete-scope token; a write-scope token cannot delete, and nothing was deleted"
	if text := resultText(t, result); !result.IsError || text != want {
		t.Fatalf("result = %s", text)
	}
	if n := len(api.seen()); n != 1 {
		t.Fatalf("forbidden delete sent %d requests, want 1", n)
	}
}

func TestDeleteLoop_NotEnabledReturnsSoftError(t *testing.T) {
	_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
		"DELETE /loops/loops/loop-1": {status: http.StatusNotFound, body: `{"error":{"code":"LOOPS_NOT_ENABLED","message":"disabled"}}`},
	})
	result, _, err := NewDeleteLoopHandler(srv.Client(), testCfg(srv.URL))(context.Background(), nil, DeleteLoopArgs{LoopID: "loop-1", Confirm: true})
	if err != nil {
		t.Fatalf("err = %v, want soft tool error", err)
	}
	if text := resultText(t, result); !result.IsError || !strings.Contains(text, "Loops is not enabled") {
		t.Fatalf("result = %s", text)
	}
}
