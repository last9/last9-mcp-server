package loops

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func testLoopConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL:   baseURL,
		OrgSlug:      "acme",
		TokenManager: &auth.TokenManager{AccessToken: "org-token", ExpiresAt: time.Now().Add(time.Hour)},
	}
}

func TestUpdateLoopValidationNoUpstreamCalls(t *testing.T) {
	api, srv := newFakeLoopsAPI(t, nil)
	handler := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))
	blank := "   "
	neg := int64(-1)

	cases := []struct {
		name string
		args UpdateLoopArgs
		want string
	}{
		{"missing loop_id", UpdateLoopArgs{}, "loop_id is required"},
		{"negative version", UpdateLoopArgs{LoopID: "loop-1", Version: &neg}, "not valid"},
		{"blank name", UpdateLoopArgs{LoopID: "loop-1", Name: &blank}, "cannot be blank"},
		{"throttle conflict", UpdateLoopArgs{LoopID: "loop-1", Throttle: &ThrottleArg{Key: "k", WindowMinutes: 5}, ClearThrottle: true}, "both throttle and clear_throttle"},
		{"bad window", UpdateLoopArgs{LoopID: "loop-1", Throttle: &ThrottleArg{Key: "k", WindowMinutes: 0}}, "between 1 and 525600"},
		{"lifecycle param", UpdateLoopArgs{LoopID: "loop-1", Params: map[string]any{"action_mode": "live"}}, "set_loop_lifecycle"},
		{"nothing to change", UpdateLoopArgs{LoopID: "loop-1"}, "nothing to change"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError || !strings.Contains(resultText(t, res), tc.want) {
				t.Fatalf("got IsError=%v text=%q, want %q", res.IsError, resultText(t, res), tc.want)
			}
		})
	}
	if got := api.seen(); len(got) != 0 {
		t.Fatalf("expected 0 upstream calls, got %+v", got)
	}
}

func TestUpdateLoopSuccessAndCallerToken(t *testing.T) {
	const path = "/loops/loops/loop-1"
	var sawAuth string
	var patchBody map[string]any
	gets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("X-LAST9-API-TOKEN")
		if r.URL.Path != path {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet:
			gets++
			if gets == 1 {
				_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","name":"Old","status":"draft","enabled":false,"actionMode":"simulated","version":2,"graph":{"config":{"slack_channel":"#old"},"nodes":[{"id":"n1","kind":"connector","connector":"slack","params":{"channel":"#old"}}],"edges":[]}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","name":"New","status":"draft","enabled":false,"actionMode":"simulated","version":3,"throttle":{"key":"{{ event.service }}","windowMinutes":15}}}`))
		case http.MethodPatch:
			if err := json.NewDecoder(r.Body).Decode(&patchBody); err != nil {
				t.Errorf("decode patch body: %v", err)
			}
			_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","version":3}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	handler := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))
	name := "New"
	ctx := auth.WithRequestToken(context.Background(), "caller-user-jwt")
	res, _, err := handler(ctx, nil, UpdateLoopArgs{
		LoopID:   "loop-1",
		Name:     &name,
		Params:   map[string]any{"channel": "#sre-alerts"},
		Throttle: &ThrottleArg{Key: "{{ event.service }}", WindowMinutes: 15},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	if sawAuth != "Bearer caller-user-jwt" {
		t.Fatalf("expected caller token forwarding, got X-LAST9-API-TOKEN=%q", sawAuth)
	}
	if patchBody["expectedVersion"] != float64(2) || patchBody["name"] != "New" {
		t.Fatalf("unexpected patch body: %+v", patchBody)
	}
	for _, forbidden := range []string{"status", "enabled", "actionMode", "action_mode"} {
		if _, ok := patchBody[forbidden]; ok {
			t.Fatalf("lifecycle key %q leaked into patch body", forbidden)
		}
	}
}

func TestUpdateLoopErrors(t *testing.T) {
	const path = "/loops/loops/loop-1"
	getOK := fakeResponse{body: `{"loop":{"id":"loop-1","name":"T","status":"draft","enabled":false,"actionMode":"simulated","version":3,"graph":{"nodes":[],"edges":[]}}}`}
	name := "Renamed"

	t.Run("409 conflict", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path:   getOK,
			"PATCH " + path: {status: http.StatusConflict, body: `{"error":{"code":"conflict"}}`},
		})
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "get_loop") {
			t.Fatalf("got err=%v res=%v text=%q", err, res, resultText(t, res))
		}
	})

	t.Run("422 redacted validation", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path:   getOK,
			"PATCH " + path: {status: http.StatusUnprocessableEntity, body: `{"error":{"issues":[{"nodeId":"n1","field":"api_key","message":"bad-secret-value"}]}}`},
		})
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		txt := resultText(t, res)
		if err != nil || !res.IsError || strings.Contains(txt, "bad-secret-value") || !strings.Contains(txt, "redacted") {
			t.Fatalf("expected redacted 422, got err=%v text=%q", err, txt)
		}
	})

	t.Run("404 not found", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path: {status: http.StatusNotFound, body: `{"error":"not found"}`},
		})
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "not found") {
			t.Fatalf("got err=%v text=%q", err, resultText(t, res))
		}
	})

	t.Run("403 forbidden", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path:   getOK,
			"PATCH " + path: {status: http.StatusForbidden, body: `{"error":"forbidden"}`},
		})
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "permission") {
			t.Fatalf("got err=%v text=%q", err, resultText(t, res))
		}
	})

	t.Run("LOOPS_NOT_ENABLED", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path: {status: http.StatusUnprocessableEntity, body: `{"code":"LOOPS_NOT_ENABLED"}`},
		})
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "not enabled") {
			t.Fatalf("got err=%v text=%q", err, resultText(t, res))
		}
	})

	t.Run("unknown write outcome propagates", func(t *testing.T) {
		_, srv := newFakeLoopsAPI(t, map[string]fakeResponse{
			"GET " + path:   getOK,
			"PATCH " + path: {body: `{}`},
		})
		_, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		var unknown *utils.WriteOutcomeUnknownError
		if !errors.As(err, &unknown) {
			t.Fatalf("expected WriteOutcomeUnknownError, got %v", err)
		}
	})

	t.Run("post-write lifecycle drift warns", func(t *testing.T) {
		gets := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","version":4}}`))
				return
			}
			gets++
			if gets == 1 {
				_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","name":"T","status":"draft","enabled":false,"actionMode":"simulated","version":3,"graph":{"nodes":[],"edges":[]}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","name":"Renamed","status":"draft","enabled":true,"actionMode":"live","version":4}}`))
		}))
		defer srv.Close()
		res, _, err := NewUpdateLoopHandler(srv.Client(), testLoopConfig(srv.URL))(context.Background(), nil, UpdateLoopArgs{LoopID: "loop-1", Name: &name})
		if err != nil || !res.IsError || !strings.Contains(resultText(t, res), "unexpectedly changed") {
			t.Fatalf("expected lifecycle drift warning, got err=%v text=%q", err, resultText(t, res))
		}
	})
}
