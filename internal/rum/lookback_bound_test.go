package rum

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every RUM tool resolves its window through resolveWindow, so an oversized lookback
// must name RUM's 7-day maximum, never the shared 366-day one RUM would also refuse.
func TestResolveWindowLookbackBoundIsSevenDays(t *testing.T) {
	cases := []struct {
		lookback float64
		wantErr  string
	}{
		{lookback: 10080},
		{lookback: 10080.9, wantErr: "lookback_minutes 10080.9 is out of range: use a value between 1 and 10080 (7 days)"},
		{lookback: 10081, wantErr: "lookback_minutes 10081 is out of range: use a value between 1 and 10080 (7 days)"},
		{lookback: 527041, wantErr: "lookback_minutes 527041 is out of range: use a value between 1 and 10080 (7 days)"},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.lookback), func(t *testing.T) {
			_, err := resolveWindow(windowArgs{lookbackMinutes: tc.lookback, defaultLookback: 60})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("lookback %v rejected: %v", tc.lookback, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestGetRUMErrorsRejectsOversizedLookbackWithoutUpstreamCall(t *testing.T) {
	var requests atomic.Int32
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
	})

	_, _, err := NewGetRUMErrorsHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{},
		GetRUMErrorsArgs{App: "web", LookbackMinutes: 527041})
	if err == nil || !strings.Contains(err.Error(), "between 1 and 10080 (7 days)") {
		t.Fatalf("err = %v, want the 7-day range", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("upstream requests = %d, want 0", requests.Load())
	}
}
