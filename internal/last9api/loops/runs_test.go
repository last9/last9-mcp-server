package loops

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/last9api"
)

// stepBody is a drilldown response of exactly size bytes.
func stepBody(size int) string {
	const head, tail = `{"run":{"id":"run_1"},"step":{"nodeId":"agent_1","output":"`, `"}}`
	return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
}

func TestGetLoopRunResponseCap(t *testing.T) {
	const (
		serviceBudget = 3 << 20 // the service fits run responses under this
		wantCap       = 4 << 20 // nothing larger gets through upstream
	)
	cases := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{"small", 1 << 10, false},
		{"service budget", serviceBudget, false},
		{"cap", wantCap, false},
		{"cap plus one", wantCap + 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := stepBody(tc.size)
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			})
			detail, err := GetLoopRun(context.Background(), client, "run_1", "agent_1")
			if tc.wantErr {
				var tooLarge *last9api.ResponseTooLargeError
				if !errors.As(err, &tooLarge) {
					t.Fatalf("want *ResponseTooLargeError, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetLoopRun: %v", err)
			}
			if detail.Step == nil || detail.Step.NodeID != "agent_1" {
				t.Fatalf("unexpected step: %+v", detail.Step)
			}
		})
	}
}
