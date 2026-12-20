package alerting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAcknowledgeAlertV2RefusesResolvedAlert(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alerts/monitor" {
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","state":"normal"}]}`))
			return
		}
		t.Errorf("unexpected mutation request to %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static",
	})
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "resolved") {
		t.Fatalf("expected resolved refusal, got res=%v err=%v", res, err)
	}
}

func TestAcknowledgeAlertV2RefusesResolvedInstanceInFiringRule(t *testing.T) {
	var claimed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","severity":"breach","state":"firing","alerts":[{"label_hash":"pod-a","state":"normal"},{"label_hash":"pod-b","state":"firing"}]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/claim":
			claimed = true
			_, _ = w.Write([]byte(ackClaimJSON))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Severity: "breach", LabelHash: "pod-a",
	})
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "resolved") {
		t.Fatalf("expected resolved-instance refusal, got res=%v err=%v", res, err)
	}
	if claimed {
		t.Fatal("resolved instance must not be claimed")
	}
}

func TestAcknowledgeAlertV2ScopedClaimWithNoteAndMuteUntil(t *testing.T) {
	var calls []string
	var claimBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","severity":"breach","state":"firing","alerts":[{"label_hash":"pod-a","state":"firing"}]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/claim":
			_ = json.Unmarshal(b, &claimBody)
			_, _ = w.Write([]byte(`{"owner_user_id":"u1","owner_name":"A","claimed_by_user_id":"u1","claimed_at":1000,"muted_until":2800,"note":"deploy rollback"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g",
		RuleID:       "r",
		RuleType:     "static",
		Severity:     "breach",
		LabelHash:    "pod-a",
		MuteUntil:    2800,
		Note:         "deploy rollback",
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected error: res=%v err=%v", res, err)
	}
	if len(calls) != 2 || calls[0] != "GET /alerts/monitor" || calls[1] != "POST /alert-episode-claims/claim" {
		t.Fatalf("expected monitor -> claim with no rule patch, got %v", calls)
	}
	if claimBody["severity"] != "breach" || claimBody["label_hash"] != "pod-a" || claimBody["note"] != "deploy rollback" || claimBody["mute_until"] != float64(2800) {
		t.Fatalf("unexpected claim body: %v", claimBody)
	}
}

func TestAcknowledgeAlertV2ValidatesNoteCharacterLimitBeforeRequests(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch r.URL.Path {
		case "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","state":"firing"}]}`))
		case "/alert-episode-claims/claim":
			_, _ = w.Write([]byte(ackClaimJSON))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	handler := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))
	validNote := strings.Repeat("é", 500)
	res, _, err := handler(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Note: validNote,
	})
	if err != nil || res.IsError {
		t.Fatalf("expected 500-character note to be accepted, got res=%v err=%v", res, err)
	}
	if requests != 2 {
		t.Fatalf("expected monitor and claim requests, got %d", requests)
	}

	requests = 0
	res, _, err = handler(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Note: validNote + "é",
	})
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "note must not exceed 500 characters") {
		t.Fatalf("expected note length validation error, got res=%v err=%v", res, err)
	}
	if requests != 0 {
		t.Fatalf("oversized note made %d upstream requests", requests)
	}
}

func TestAcknowledgeAlertV2ScopedUnackDoesNotPatchRuleMute(t *testing.T) {
	var calls []string
	var unackBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/unack" {
			_ = json.Unmarshal(b, &unackBody)
			_, _ = w.Write([]byte(`{"released":true}`))
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack", Severity: "breach", LabelHash: "pod-a",
	})
	if err != nil || res.IsError {
		t.Fatalf("unexpected error: res=%v err=%v", res, err)
	}
	if len(calls) != 1 || calls[0] != "POST /alert-episode-claims/unack" {
		t.Fatalf("expected single unack call without lookup or patch, got %v", calls)
	}
	if unackBody["severity"] != "breach" || unackBody["label_hash"] != "pod-a" {
		t.Fatalf("unexpected unack body: %v", unackBody)
	}
	if resultText(res) != `{"released":true}` {
		t.Fatalf("unexpected result: %q", resultText(res))
	}
}

func TestAcknowledgeAlertV2RejectsAckOnlyFieldsOnUnack(t *testing.T) {
	handler := NewAcknowledgeAlertHandler(http.DefaultClient, testAlertMutationConfig("http://127.0.0.1:1"))
	for _, tc := range []struct {
		name string
		args AcknowledgeAlertArgs
	}{
		{name: "mute_until", args: AcknowledgeAlertArgs{AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack", MuteUntil: 2800}},
		{name: "note", args: AcknowledgeAlertArgs{AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack", Note: "handoff"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := handler(context.Background(), nil, tc.args)
			if err != nil || !res.IsError || !strings.Contains(resultText(res), "apply only to action ack") {
				t.Fatalf("expected ack-only validation error, got res=%v err=%v", res, err)
			}
		})
	}
}
