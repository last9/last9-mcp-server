package loops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func testTokenManager() *auth.TokenManager {
	return &auth.TokenManager{AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour)}
}

func TestUpdateLoopInputMarshalJSON(t *testing.T) {
	name := "Renamed"
	desc := "Updated desc"
	in := UpdateLoopInput{
		Name:            &name,
		Description:     &desc,
		HasThrottle:     true,
		Throttle:        &Throttle{Key: "{{ event.service }}", WindowMinutes: 15},
		ExpectedVersion: 4,
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"status", "enabled", "actionMode", "action_mode"} {
		if _, ok := got[forbidden]; ok {
			t.Fatalf("unexpected lifecycle key %q in payload: %s", forbidden, raw)
		}
	}
	if got["expectedVersion"] != float64(4) {
		t.Fatalf("expectedVersion = %v, want 4", got["expectedVersion"])
	}
	th, ok := got["throttle"].(map[string]any)
	if !ok || th["key"] != "{{ event.service }}" || th["windowMinutes"] != float64(15) {
		t.Fatalf("unexpected throttle: %s", raw)
	}

	clearIn := UpdateLoopInput{HasThrottle: true, Throttle: nil, ExpectedVersion: 5}
	clearRaw, err := json.Marshal(clearIn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(clearRaw), `"throttle":null`) {
		t.Fatalf("expected throttle:null, got %s", clearRaw)
	}

	omitIn := UpdateLoopInput{Name: &name, ExpectedVersion: 6}
	omitRaw, err := json.Marshal(omitIn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(omitRaw), `"throttle"`) {
		t.Fatalf("expected throttle omitted, got %s", omitRaw)
	}
}

func TestApplyGraphParams(t *testing.T) {
	baseGraph := json.RawMessage(`{
		"config": {
			"slack_channel": "#old-ops",
			"email_recipients": "old@example.org",
			"dashboard_id": "dash-old",
			"promql": "up"
		},
		"nodes": [
			{"id": "trig", "kind": "trigger", "params": {"cron": "0 8 * * *", "timezone": "UTC"}},
			{"id": "notify", "kind": "connector", "connector": "slack", "params": {"channel": "#old-ops", "text": "hi"}}
		],
		"edges": [["trig", "notify"]]
	}`)

	patched, paths, err := ApplyGraphParams(baseGraph, map[string]any{
		"channel":      "#sre-alerts",
		"cron":         "0 9 * * 1",
		"timezone":     "America/Los_Angeles",
		"dashboard_id": "dash-new",
		"email":        "sre@example.org",
		"promql":       "rate(http_requests_total[5m])",
		"notify.text":  "updated message",
	})
	if err != nil {
		t.Fatalf("ApplyGraphParams: %v", err)
	}
	if len(paths) == 0 {
		t.Fatal("expected updated paths")
	}
	var got struct {
		Config map[string]any   `json:"config"`
		Nodes  []map[string]any `json:"nodes"`
		Edges  [][]string       `json:"edges"`
	}
	if err := json.Unmarshal(patched, &got); err != nil {
		t.Fatal(err)
	}
	if got.Config["slack_channel"] != "#sre-alerts" {
		t.Fatalf("slack_channel = %v", got.Config["slack_channel"])
	}
	if got.Config["dashboard_id"] != "dash-new" {
		t.Fatalf("dashboard_id = %v", got.Config["dashboard_id"])
	}
	if got.Config["email_recipients"] != "sre@example.org" {
		t.Fatalf("email_recipients = %v", got.Config["email_recipients"])
	}
	if got.Config["promql"] != "rate(http_requests_total[5m])" {
		t.Fatalf("promql = %v", got.Config["promql"])
	}
	trigParams := got.Nodes[0]["params"].(map[string]any)
	if trigParams["cron"] != "0 9 * * 1" || trigParams["timezone"] != "America/Los_Angeles" {
		t.Fatalf("trigger params = %v", trigParams)
	}
	notifyParams := got.Nodes[1]["params"].(map[string]any)
	if notifyParams["channel"] != "#sre-alerts" || notifyParams["text"] != "updated message" {
		t.Fatalf("notify params = %v", notifyParams)
	}
	if len(got.Edges) != 1 {
		t.Fatalf("edges were not preserved: %v", got.Edges)
	}

	if _, _, err := ApplyGraphParams(baseGraph, map[string]any{"enabled": true}); err == nil {
		t.Fatal("expected lifecycle key rejection")
	}
	if _, _, err := ApplyGraphParams(baseGraph, map[string]any{"config.enabled": true}); err == nil {
		t.Fatal("expected config.enabled lifecycle key rejection")
	}
	if _, _, err := ApplyGraphParams(baseGraph, map[string]any{"nonexistent_field": "x"}); err == nil || !strings.Contains(err.Error(), "editable fields") {
		t.Fatalf("expected unknown key error listing editable fields, got %v", err)
	}
	// A misspelled node param must be refused, not added beside the real one.
	if _, _, err := ApplyGraphParams(baseGraph, map[string]any{"notify.chanel": "#ops"}); err == nil || !strings.Contains(err.Error(), "editable fields") {
		t.Fatalf("expected unknown node param error listing editable fields, got %v", err)
	}
}

func TestUpdateLoopRoundTripAndErrors(t *testing.T) {
	t.Run("success and reread", func(t *testing.T) {
		var patchBody string
		gets := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPatch:
				raw, _ := io.ReadAll(r.Body)
				patchBody = string(raw)
				_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","version":4}}`))
			case http.MethodGet:
				gets++
				_, _ = w.Write([]byte(`{"loop":{"id":"loop-1","name":"New Name","description":"desc","status":"draft","enabled":false,"actionMode":"simulated","throttle":{"key":"svc","windowMinutes":15},"version":4}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := last9api.NewClient(srv.Client(), models.Config{
			APIBaseURL:   srv.URL,
			OrgSlug:      "acme",
			TokenManager: testTokenManager(),
		})
		name := "New Name"
		detail, err := UpdateLoop(context.Background(), c, "loop-1", UpdateLoopInput{
			Name:            &name,
			ExpectedVersion: 3,
		})
		if err != nil {
			t.Fatalf("UpdateLoop: %v", err)
		}
		if gets != 1 {
			t.Fatalf("expected 1 re-read GET, got %d", gets)
		}
		if detail.Name != "New Name" || detail.Description != "desc" || detail.Throttle == nil || detail.Throttle.WindowMinutes != 15 {
			t.Fatalf("unexpected detail: %+v", detail)
		}
		if !strings.Contains(patchBody, `"expectedVersion":3`) {
			t.Fatalf("patch body missing expectedVersion: %s", patchBody)
		}
	})

	t.Run("422 structured issues", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":{"message":"invalid graph","issues":[{"nodeId":"notify","field":"channel","message":"channel required"}]}}`))
		}))
		defer srv.Close()

		c := last9api.NewClient(srv.Client(), models.Config{
			APIBaseURL:   srv.URL,
			OrgSlug:      "acme",
			TokenManager: testTokenManager(),
		})
		name := "Bad"
		_, err := UpdateLoop(context.Background(), c, "loop-1", UpdateLoopInput{Name: &name, ExpectedVersion: 1})
		var gv *GraphValidationError
		if !errors.As(err, &gv) || len(gv.Issues) != 1 || gv.Issues[0].NodeIDCamel != "notify" {
			t.Fatalf("expected GraphValidationError, got %v", err)
		}
	})

	t.Run("LOOPS_NOT_ENABLED", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"code":"LOOPS_NOT_ENABLED","message":"off"}`))
		}))
		defer srv.Close()

		c := last9api.NewClient(srv.Client(), models.Config{
			APIBaseURL:   srv.URL,
			OrgSlug:      "acme",
			TokenManager: testTokenManager(),
		})
		name := "Bad"
		_, err := UpdateLoop(context.Background(), c, "loop-1", UpdateLoopInput{Name: &name, ExpectedVersion: 1})
		if !IsNotEnabled(err) {
			t.Fatalf("expected NotEnabledError, got %v", err)
		}
	})

	t.Run("unusable write response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}))
		defer srv.Close()

		c := last9api.NewClient(srv.Client(), models.Config{
			APIBaseURL:   srv.URL,
			OrgSlug:      "acme",
			TokenManager: testTokenManager(),
		})
		name := "X"
		_, err := UpdateLoop(context.Background(), c, "loop-1", UpdateLoopInput{Name: &name, ExpectedVersion: 1})
		var unknown *utils.WriteOutcomeUnknownError
		if !errors.As(err, &unknown) {
			t.Fatalf("expected WriteOutcomeUnknownError, got %v", err)
		}
	})
}
