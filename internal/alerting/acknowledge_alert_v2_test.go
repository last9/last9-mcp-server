package alerting

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/utils"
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
	var claimed, patched bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","severity":"breach","state":"firing","alerts":[{"label_hash":"pod-a","state":"normal"},{"label_hash":"pod-b","state":"firing"}]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/claim":
			claimed = true
			_, _ = w.Write([]byte(ackClaimJSON))
		case r.Method == http.MethodPatch:
			patched = true
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Severity: "breach", LabelHash: "pod-a", MuteDurationMinutes: 30,
	})
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "resolved") {
		t.Fatalf("expected resolved-instance refusal, got res=%v err=%v", res, err)
	}
	if claimed || patched {
		t.Fatalf("resolved instance must not be claimed or muted: claimed=%v patched=%v", claimed, patched)
	}
}

func TestAcknowledgeAlertV2MuteDurationAndNote(t *testing.T) {
	before := utils.Now().Unix()

	var calls []string
	var claimBody map[string]any
	var patchBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","severity":"breach","state":"firing","alerts":[{"label_hash":"pod-a","state":"firing"}]}]}`))
		case r.Method == http.MethodPatch:
			_ = json.Unmarshal(b, &patchBody)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/claim":
			_ = json.Unmarshal(b, &claimBody)
			_, _ = w.Write([]byte(`{"owner_user_id":"u1","owner_name":"A","claimed_by_user_id":"u1","claimed_at":1000,"muted_until":2800,"expires_at":2800,"note":"deploy rollback"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID:        "g",
		RuleID:              "r",
		RuleType:            "static",
		Severity:            "breach",
		LabelHash:           "pod-a",
		MuteDurationMinutes: 30,
		Note:                "deploy rollback",
	})
	after := utils.Now().Unix()
	if err != nil || res.IsError {
		t.Fatalf("unexpected error: res=%v err=%v", res, err)
	}
	if len(calls) != 3 || calls[1] != "POST /alert-episode-claims/claim" || !strings.HasPrefix(calls[2], "PATCH ") {
		t.Fatalf("expected monitor -> claim -> patch, got %v", calls)
	}
	gotMute, ok := patchBody["mute_until"].(float64)
	if !ok || int64(gotMute) < before+1800 || int64(gotMute) > after+1800 {
		t.Fatalf("expected patch mute_until in [%d,%d], got %v", before+1800, after+1800, patchBody)
	}
	if claimBody["severity"] != "breach" || claimBody["label_hash"] != "pod-a" || claimBody["note"] != "deploy rollback" || claimBody["mute_until"] != gotMute {
		t.Fatalf("unexpected claim body: %v", claimBody)
	}
}

func TestAcknowledgeAlertV2ClaimConflictDoesNotMute(t *testing.T) {
	var patched bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/alerts/monitor":
			_, _ = w.Write([]byte(`{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","state":"firing"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/claim":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"already claimed"}`))
		case r.Method == http.MethodPatch:
			patched = true
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", MuteDurationMinutes: 30,
	})
	if err != nil || !res.IsError || !strings.Contains(resultText(res), "already acknowledged") {
		t.Fatalf("expected ownership conflict, got res=%v err=%v", res, err)
	}
	if patched {
		t.Fatal("claim conflict must not mute the alert rule")
	}
}

func TestAcknowledgeAlertV2UnackUnmutesActiveAckMute(t *testing.T) {
	futureMute := utils.Now().Unix() + 1800
	var unmuted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/lookup":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"owner_user_id": "u1", "claimed_by_user_id": "u1", "claimed_at": futureMute - 1900, "muted_until": futureMute,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/unack":
			_, _ = w.Write([]byte(`{"released":true}`))
		case r.Method == http.MethodPatch:
			unmuted = true
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack", Severity: "breach", LabelHash: "pod-a",
	})
	if err != nil || res.IsError || !unmuted {
		t.Fatalf("expected unack+unmute, unmuted=%v res=%v err=%v", unmuted, res, err)
	}
}

func TestAcknowledgeAlertV2LookupFailureDoesNotRelease(t *testing.T) {
	var released bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/lookup":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"failed"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/unack":
			released = true
			_, _ = w.Write([]byte(`{"released":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack",
	})
	if err == nil || res != nil {
		t.Fatalf("expected lookup error, got res=%v err=%v", res, err)
	}
	if released {
		t.Fatal("lookup failure must not release the acknowledgement")
	}
}

func TestAcknowledgeAlertV2ReportsFailedUnmuteAfterRelease(t *testing.T) {
	futureMute := utils.Now().Unix() + 1800
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/lookup":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"owner_user_id": "u1", "claimed_by_user_id": "u1", "claimed_at": futureMute - 1900, "muted_until": futureMute,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/alert-episode-claims/unack":
			_, _ = w.Write([]byte(`{"released":true}`))
		case r.Method == http.MethodPatch:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"failed"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
		AlertGroupID: "g", RuleID: "r", RuleType: "static", Action: "unack",
	})
	if err != nil || !res.IsError {
		t.Fatalf("expected partial unack result, got res=%v err=%v", res, err)
	}
	text := resultText(res)
	if !strings.Contains(text, "released") || !strings.Contains(text, "still muted") {
		t.Fatalf("expected released-but-muted guidance, got %q", text)
	}
}
