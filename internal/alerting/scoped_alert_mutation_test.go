package alerting

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestScopedAlertMutationsValidateSeverityBeforeRequests(t *testing.T) {
	tests := []struct {
		name     string
		severity string
		valid    bool
	}{
		{name: "omitted", valid: true},
		{name: "whitespace only", severity: " \t ", valid: true},
		{name: "breach", severity: "breach", valid: true},
		{name: "threat", severity: "threat", valid: true},
		{name: "invalid", severity: "critical"},
	}

	for _, tt := range tests {
		t.Run("acknowledge/"+tt.name, func(t *testing.T) {
			requests := 0
			monitorSeverity := tt.severity
			if strings.TrimSpace(monitorSeverity) == "" {
				monitorSeverity = "breach"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				switch r.URL.Path {
				case "/alerts/monitor":
					_, _ = fmt.Fprintf(w, `{"alert_rules":[{"alert_group_id":"g","rule_id":"r","rule_type":"static","severity":%q,"state":"firing"}]}`, monitorSeverity)
				case "/alert-episode-claims/claim":
					_, _ = w.Write([]byte(ackClaimJSON))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			res, _, err := NewAcknowledgeAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, AcknowledgeAlertArgs{
				AlertGroupID: "g", RuleID: "r", RuleType: "static", Severity: tt.severity,
			})
			assertScopedMutationSeverityResult(t, res.IsError, err, requests, tt.valid, 2)
		})

		t.Run("reassign/"+tt.name, func(t *testing.T) {
			requests := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.URL.Path != "/alert-episode-claims/reassign" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(reassignClaimJSON))
			}))
			t.Cleanup(srv.Close)

			res, _, err := NewReassignAlertHandler(srv.Client(), testAlertMutationConfig(srv.URL))(context.Background(), nil, ReassignAlertArgs{
				AlertGroupID: "g", RuleID: "r", RuleType: "static", Severity: tt.severity, OwnerUserID: "u2",
			})
			assertScopedMutationSeverityResult(t, res.IsError, err, requests, tt.valid, 1)
		})
	}
}

func assertScopedMutationSeverityResult(t *testing.T, isError bool, err error, requests int, valid bool, validRequests int) {
	t.Helper()
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if valid {
		if isError || requests != validRequests {
			t.Fatalf("valid severity: isError=%v requests=%d, want false and %d", isError, requests, validRequests)
		}
		return
	}
	if !isError || requests != 0 {
		t.Fatalf("invalid severity: isError=%v requests=%d, want true and 0", isError, requests)
	}
}
