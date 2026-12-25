package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runConcurrentBurst(tb testing.TB, client *http.Client, url string, concurrency int) time.Duration {
	tb.Helper()
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)
	wg.Add(concurrency)
	for range concurrency {
		go func() {
			defer wg.Done()
			<-startGate
			resp, err := client.Get(url)
			if err != nil {
				errCh <- err
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}()
	}
	begin := time.Now()
	close(startGate)
	wg.Wait()
	elapsed := time.Since(begin)
	close(errCh)
	for err := range errCh {
		tb.Fatalf("burst request failed: %v", err)
	}
	return elapsed
}

func TestHTTPClient_HTTP11BurstConnReuse(t *testing.T) {
	for _, concurrency := range []int{12, 24} {
		t.Run(fmt.Sprintf("plain_c%d", concurrency), func(t *testing.T) {
			var stateNew atomic.Int64
			var http1Hits atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor == 1 {
					http1Hits.Add(1)
				}
				time.Sleep(15 * time.Millisecond)
				_, _ = w.Write([]byte("ok"))
			}))
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					stateNew.Add(1)
				}
			}
			srv.Start()
			defer srv.Close()

			client := GetHTTPClient()
			wave1Elapsed := runConcurrentBurst(t, client, srv.URL, concurrency)
			wave1New := stateNew.Load()
			stateNew.Store(0)
			wave2Elapsed := runConcurrentBurst(t, client, srv.URL, concurrency)
			wave2New := stateNew.Load()
			t.Logf("plain HTTP/1.1 c=%d: wave1=%v (new=%d), wave2=%v (new=%d), http1=%d/%d",
				concurrency, wave1Elapsed, wave1New, wave2Elapsed, wave2New, http1Hits.Load(), concurrency*2)
			if wave2New != 0 {
				t.Errorf("want 0 new TCP connections on wave 2 (c=%d), got %d", concurrency, wave2New)
			}
		})
	}
}

// tlsBurstClient returns the transport configured for GetHTTPClient() with
// only the test server's TLS trust config layered on a clone.
func tlsBurstClient(t *testing.T, srv *httptest.Server, tr *http.Transport) *http.Client {
	t.Helper()
	cloned := tr.Clone()
	cloned.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	return &http.Client{Transport: cloned, Timeout: 10 * time.Second}
}

func TestHTTPTransport_TLSHTTP11BurstConnReuse(t *testing.T) {
	for _, concurrency := range []int{12, 24} {
		t.Run(fmt.Sprintf("tls_c%d", concurrency), func(t *testing.T) {
			var stateNew atomic.Int64
			var http1Hits atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ProtoMajor == 1 {
					http1Hits.Add(1)
				}
				time.Sleep(15 * time.Millisecond)
				_, _ = w.Write([]byte("ok"))
			}))
			srv.EnableHTTP2 = false
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					stateNew.Add(1)
				}
			}
			srv.StartTLS()
			defer srv.Close()

			client := tlsBurstClient(t, srv, newHTTPTransport().(*http.Transport))
			wave1Elapsed := runConcurrentBurst(t, client, srv.URL, concurrency)
			wave1New := stateNew.Load()
			stateNew.Store(0)
			wave2Elapsed := runConcurrentBurst(t, client, srv.URL, concurrency)
			wave2New := stateNew.Load()
			t.Logf("TLS HTTP/1.1 c=%d: wave1=%v (new=%d), wave2=%v (new=%d), http1=%d/%d",
				concurrency, wave1Elapsed, wave1New, wave2Elapsed, wave2New, http1Hits.Load(), concurrency*2)
			if wave2New != 0 {
				t.Errorf("want 0 new TCP+TLS handshakes on wave 2 (c=%d), got %d", concurrency, wave2New)
			}
		})
	}
}

func TestGetAccessToken_Failing503InRefreshBufferBackoffAndNoBlock(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(30 * time.Millisecond)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	start := time.Now()
	for range 20 {
		if got := tm.GetAccessToken(context.Background()); got != "still-valid" {
			t.Fatalf("want still-valid token, got %q", got)
		}
		time.Sleep(40 * time.Millisecond)
	}
	elapsed := time.Since(start)
	// Wait briefly for any in-flight background refresh to finish.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tm.condMu.Lock()
		busy := tm.refreshing
		tm.condMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Logf("503 storm (20 seq calls in refresh buffer): oauth_posts=%d, elapsed=%v", hits.Load(), elapsed)
	if n := hits.Load(); n != 1 {
		t.Errorf("want 1 OAuth POST with failure backoff, got %d", n)
	}
	if elapsed > 950*time.Millisecond {
		t.Errorf("expected non-blocking returns across 20 calls (20*40ms=800ms), got %v", elapsed)
	}
}

func TestGetAccessToken_SlowRefreshInBufferDoesNotBlock(t *testing.T) {
	newAccessJWT := fakeJWT(t, map[string]interface{}{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(200 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccessJWT})
	}))
	defer srv.Close()

	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	start := time.Now()
	got := tm.GetAccessToken(context.Background())
	elapsed := time.Since(start)
	t.Logf("slow unexpired refresh (200ms OAuth): caller_latency=%v, returned=%q", elapsed, got)
	if got != "still-valid" {
		t.Errorf("want immediate still-valid token during stale-while-revalidate, got %q", got)
	}
	if elapsed > 50*time.Millisecond {
		t.Errorf("caller blocked for %v while token still valid for 20m", elapsed)
	}

	// Confirm the background refresh completes and updates the cached token.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tm.mu.RLock()
		tok := tm.AccessToken
		tm.mu.RUnlock()
		if tok == newAccessJWT {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	tm.mu.RLock()
	finalTok := tm.AccessToken
	tm.mu.RUnlock()
	if finalTok != newAccessJWT {
		t.Fatalf("background refresh did not update token; got %q", finalTok)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("want 1 background OAuth POST, got %d", n)
	}
}

func TestGetAccessToken_ExpiredTokenStillBlocksForRefresh(t *testing.T) {
	newAccessJWT := fakeJWT(t, map[string]interface{}{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccessJWT})
	}))
	defer srv.Close()

	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "expired", time.Now().Add(-time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	start := time.Now()
	got := tm.GetAccessToken(context.Background())
	elapsed := time.Since(start)
	t.Logf("expired token refresh (100ms OAuth): caller_latency=%v, refreshed=%v", elapsed, got == newAccessJWT)
	if got != newAccessJWT {
		t.Fatalf("want refreshed token for expired cached token, got %q", got)
	}
	if elapsed < 80*time.Millisecond {
		t.Fatalf("expected caller to block for expired token refresh, took %v", elapsed)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("want 1 OAuth POST, got %d", n)
	}
}

func BenchmarkHTTPTransport_TLSHTTP11Burst(b *testing.B) {
	for _, concurrency := range []int{12, 24} {
		b.Run(fmt.Sprintf("c%d", concurrency), func(b *testing.B) {
			var stateNew atomic.Int64
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("ok"))
			}))
			srv.EnableHTTP2 = false
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					stateNew.Add(1)
				}
			}
			srv.StartTLS()
			defer srv.Close()

			tr := newHTTPTransport().(*http.Transport).Clone()
			tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			client := &http.Client{Transport: tr, Timeout: 10 * time.Second}

			// Warm up one burst so b.N measures steady-state reuse vs churn.
			runConcurrentBurst(b, client, srv.URL, concurrency)
			stateNew.Store(0)
			b.ResetTimer()
			for range b.N {
				runConcurrentBurst(b, client, srv.URL, concurrency)
			}
			b.StopTimer()
			b.ReportMetric(float64(stateNew.Load())/float64(b.N), "new-conns/op")
		})
	}
}

func TestRefreshBackoff(t *testing.T) {
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{0, 0},
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{4, 40 * time.Second},
		{5, 60 * time.Second},
		{6, 60 * time.Second},
		{100, 60 * time.Second},
	}
	for _, tc := range cases {
		if got := refreshBackoff(tc.failures); got != tc.want {
			t.Errorf("refreshBackoff(%d) = %v, want %v", tc.failures, got, tc.want)
		}
	}
}

func TestGetAccessToken_Concurrent503InRefreshBufferSinglePost(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(50 * time.Millisecond)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(20)
	begin := time.Now()
	for range 20 {
		go func() {
			defer wg.Done()
			<-start
			if got := tm.GetAccessToken(context.Background()); got != "still-valid" {
				t.Errorf("want still-valid, got %q", got)
			}
		}()
	}
	close(start)
	wg.Wait()
	elapsed := time.Since(begin)
	if elapsed > 30*time.Millisecond {
		t.Errorf("concurrent callers blocked %v while token still valid for 20m", elapsed)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		tm.condMu.Lock()
		busy := tm.refreshing
		tm.condMu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("want 1 OAuth POST across 20 concurrent callers, got %d", n)
	}
}

func TestGetAccessToken_ExpiredTokenBackoffPreventsStormAndResetsOnSuccess(t *testing.T) {
	newAccessJWT := fakeJWT(t, map[string]interface{}{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	var hits atomic.Int32
	var succeed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if !succeed.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccessJWT})
	}))
	defer srv.Close()

	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "expired", time.Now().Add(-time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	for range 10 {
		if got := tm.GetAccessToken(context.Background()); got != "expired" {
			t.Fatalf("want expired token during outage, got %q", got)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("want 1 OAuth POST during backoff, got %d", n)
	}
	tm.condMu.Lock()
	failures := tm.refreshFailures
	next := tm.nextRefreshAt
	tm.nextRefreshAt = time.Now().Add(-time.Second)
	tm.condMu.Unlock()
	if failures != 1 || next.IsZero() {
		t.Fatalf("want refreshFailures=1 and nextRefreshAt set, got %d, %v", failures, next)
	}

	succeed.Store(true)
	if got := tm.GetAccessToken(context.Background()); got != newAccessJWT {
		t.Fatalf("want refreshed token after backoff elapses, got %q", got)
	}
	tm.condMu.Lock()
	failures = tm.refreshFailures
	next = tm.nextRefreshAt
	tm.condMu.Unlock()
	if failures != 0 || !next.IsZero() {
		t.Fatalf("want backoff reset after success, got failures=%d next=%v", failures, next)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("want 2 OAuth POSTs total, got %d", n)
	}
}
