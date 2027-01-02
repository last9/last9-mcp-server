package dashboards

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrepareGetDashboardArgumentsRequiresEitherIDSpelling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		wantID  string
		wantErr string
	}{
		{name: "id", raw: `{"id":"dash-1"}`, wantID: "dash-1"},
		{name: "dashboard_id", raw: `{"dashboard_id":"dash-1"}`, wantID: "dash-1"},
		{name: "matching aliases", raw: `{"id":"dash-1","dashboard_id":"dash-1"}`, wantID: "dash-1"},
		{name: "neither", raw: `{}`, wantErr: "id or dashboard_id is required"},
		{name: "empty id", raw: `{"id":""}`, wantErr: "id or dashboard_id is required"},
		{name: "empty dashboard_id", raw: `{"dashboard_id":""}`, wantErr: "id or dashboard_id is required"},
		{name: "id with empty dashboard_id", raw: `{"id":"dash-1","dashboard_id":""}`, wantErr: "conflicting id and dashboard_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prepared, err := PrepareGetDashboardArguments(json.RawMessage(tc.raw))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("PrepareGetDashboardArguments() error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var args GetDashboardArgs
			if err := json.Unmarshal(prepared, &args); err != nil {
				t.Fatal(err)
			}
			if args.ID != tc.wantID {
				t.Errorf("ID = %q, want %q", args.ID, tc.wantID)
			}
		})
	}
}
