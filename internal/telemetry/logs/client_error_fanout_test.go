package logs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/utils"
)

// A 24-hour window plans 24 one-hour chunks, run at most
// utils.ParallelCallsLimit at a time.
const fanoutWindowMs = 24 * 60 * 60 * 1000

func clientErrorServer(t *testing.T, status func(start string) int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if code := status(r.URL.Query().Get("start")); code != http.StatusOK {
			http.Error(w, `{"error":"parse error: invalid JSON pipeline"}`, code)
			return
		}
		_, _ = w.Write([]byte(streamsAPIResponse(nil)))
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func always(code int) func(string) int { return func(string) int { return code } }

func TestGetLogsStopsLaunchingChunksAfterClientError(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		srv, requests := clientErrorServer(t, always(code))

		_, _, err := fetchLogJSONQuery(context.Background(), srv.Client(), testLogsConfig(srv.URL),
			[]map[string]interface{}{{"type": "filter"}}, 0, fanoutWindowMs, GetLogsArgs{})
		if err == nil {
			t.Fatalf("HTTP %d: expected error", code)
		}
		if n := requests.Load(); n > utils.ParallelCallsLimit {
			t.Fatalf("HTTP %d: %d upstream requests for 24 chunks, want at most %d", code, n, utils.ParallelCallsLimit)
		}
		assertCleanClientError(t, err, code)
	}
}

func TestGetServiceLogsStopsLaunchingChunksAfterClientError(t *testing.T) {
	srv, requests := clientErrorServer(t, always(http.StatusBadRequest))
	start := time.Unix(0, 0).UTC()

	_, err := fetchServiceLogs(context.Background(), srv.Client(), testLogsConfig(srv.URL), "api",
		start, start.Add(24*time.Hour), 10, buildServiceLogsQuery("api", nil, nil), "")
	if err == nil {
		t.Fatal("expected error")
	}
	if n := requests.Load(); n > utils.ParallelCallsLimit {
		t.Fatalf("%d upstream requests for 24 chunks, want at most %d", n, utils.ParallelCallsLimit)
	}
	assertCleanClientError(t, err, http.StatusBadRequest)
}

func TestGetLogsRunsEveryChunkAfterTransientError(t *testing.T) {
	withLogQueryRetryDelay(t, 0)
	var mu sync.Mutex
	starts := make(map[string]struct{})
	srv, requests := clientErrorServer(t, func(start string) int {
		mu.Lock()
		starts[start] = struct{}{}
		mu.Unlock()
		if start == "0" {
			return http.StatusBadGateway
		}
		return http.StatusOK
	})

	_, _, err := fetchLogJSONQuery(context.Background(), srv.Client(), testLogsConfig(srv.URL),
		[]map[string]interface{}{{"type": "filter"}}, 0, fanoutWindowMs, GetLogsArgs{})
	if err == nil || !strings.Contains(err.Error(), "chunk 24/24 failed") {
		t.Fatalf("expected the oldest chunk's 502 to fail the call, got %v", err)
	}
	mu.Lock()
	distinctChunks := len(starts)
	mu.Unlock()
	if distinctChunks != 24 {
		t.Fatalf("%d distinct chunks ran, want all 24", distinctChunks)
	}
	if n := requests.Load(); n != 25 {
		t.Fatalf("%d upstream requests, want 25 (23 OK chunks + 2 attempts on 502 chunk)", n)
	}
}

func assertCleanClientError(t *testing.T, err error, code int) {
	t.Helper()
	var upstream *utils.UpstreamHTTPError
	if !strings.Contains(err.Error(), "failed with HTTP") || !errors.As(err, &upstream) || upstream.StatusCode != code {
		t.Fatalf("expected the upstream HTTP %d error, got %v", code, err)
	}
	if strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("error reports a cancelled sibling instead of the client error: %v", err)
	}
}
