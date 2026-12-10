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
