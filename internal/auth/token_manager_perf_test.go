package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// burstTarget is the client and URL a connection-reuse burst exercises.
type burstTarget struct {
	client *http.Client
	url    string
}

// runConcurrentBurst returns how many requests dialed instead of reusing a
// pooled connection. It waits for PutIdleConn because the transport parks
// connections asynchronously, and the next burst could dial before that.
func runConcurrentBurst(tb testing.TB, target burstTarget, concurrency int) (elapsed time.Duration, dialed int64) {
	tb.Helper()
	startGate := make(chan struct{})
	idled := make(chan error, concurrency)
	var dials atomic.Int64
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if !info.Reused {
				dials.Add(1)
			}
		},
		PutIdleConn: func(err error) { idled <- err },
	})
	var wg sync.WaitGroup
	errCh := make(chan error, concurrency)
	wg.Add(concurrency)
	for range concurrency {
		go func() {
			defer wg.Done()
			<-startGate
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.url, nil)
			if err != nil {
				errCh <- err
				return
			}
			resp, err := target.client.Do(req)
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
	elapsed = time.Since(begin)
	close(errCh)
	for err := range errCh {
		tb.Fatalf("burst request failed: %v", err)
	}
	for range concurrency {
		select {
		case err := <-idled:
			if err != nil {
				tb.Fatalf("connection not returned to the idle pool: %v", err)
			}
		case <-time.After(5 * time.Second):
			tb.Fatal("connection was never returned to the idle pool")
		}
	}
	return elapsed, dials.Load()
}

// assertSecondBurstReuses allows a quarter of the second burst to dial: the
// transport occasionally dials while an idle conn is briefly unavailable, and
// Go's default two-per-host pool still dials concurrency-2 times, far above it.
func assertSecondBurstReuses(t *testing.T, target burstTarget, concurrency int) {
	t.Helper()
	wave1Elapsed, wave1Dials := runConcurrentBurst(t, target, concurrency)
	wave2Elapsed, wave2Dials := runConcurrentBurst(t, target, concurrency)
	t.Logf("c=%d: wave1=%v (dials=%d), wave2=%v (dials=%d)",
		concurrency, wave1Elapsed, wave1Dials, wave2Elapsed, wave2Dials)
	if maxDials := int64(concurrency / 4); wave2Dials > maxDials {
		t.Errorf("wave 2 (c=%d) dialed %d new connections, want at most %d", concurrency, wave2Dials, maxDials)
	}
}

func newHTTP11Server(t *testing.T, useTLS bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("want HTTP/1.x request, got %s", r.Proto)
		}
		time.Sleep(15 * time.Millisecond)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.EnableHTTP2 = false
	if useTLS {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv
}

func TestHTTPClient_HTTP11BurstConnReuse(t *testing.T) {
	for _, concurrency := range []int{12, 24} {
		t.Run(fmt.Sprintf("plain_c%d", concurrency), func(t *testing.T) {
			srv := newHTTP11Server(t, false)
			assertSecondBurstReuses(t, burstTarget{client: GetHTTPClient(), url: srv.URL}, concurrency)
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
			srv := newHTTP11Server(t, true)
			client := tlsBurstClient(t, srv, newHTTPTransport())
			assertSecondBurstReuses(t, burstTarget{client: client, url: srv.URL}, concurrency)
		})
	}
}

// newGatedOAuthServer holds every OAuth request until release is called, so
// tests can assert callers return while a refresh is provably in flight
// instead of comparing wall-clock latencies that vary by runner.
func newGatedOAuthServer(t *testing.T, respond http.HandlerFunc) (srv *httptest.Server, hits *atomic.Int32, release func()) {
	t.Helper()
	hits = &atomic.Int32{}
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		respond(w, r)
	}))
	// Cleanups run last-in first-out: release held handlers before Close waits on them.
	t.Cleanup(srv.Close)
	t.Cleanup(release)
	return srv, hits, release
}

// returnsWhileRefreshHeld fails if fn waits on the held refresh. A blocked
// caller would wait forever, so the timeout only bounds the failure report.
func returnsWhileRefreshHeld(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("caller blocked on the in-flight refresh while the token was still valid")
	}
}

func waitRefreshIdle(t *testing.T, tm *TokenManager) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tm.condMu.Lock()
		busy := tm.refreshing
		tm.condMu.Unlock()
		if !busy {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("background refresh did not finish")
}

func TestGetAccessToken_Failing503InRefreshBufferBackoffAndNoBlock(t *testing.T) {
	srv, hits, release := newGatedOAuthServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	callMany := func() {
		for range 10 {
			if got := tm.GetAccessToken(context.Background()); got != "still-valid" {
				t.Errorf("want still-valid token, got %q", got)
			}
		}
	}
	// While the refresh is held, every caller gets the cached token at once.
	returnsWhileRefreshHeld(t, callMany)
	release()
	waitRefreshIdle(t, tm)
	// After the 503 the backoff window is open, so no caller starts another POST.
	callMany()
	waitRefreshIdle(t, tm)
	if n := hits.Load(); n != 1 {
		t.Errorf("want 1 OAuth POST with failure backoff, got %d", n)
	}
}

func TestGetAccessToken_SlowRefreshInBufferDoesNotBlock(t *testing.T) {
	newAccessJWT := fakeJWT(t, map[string]interface{}{
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	srv, hits, release := newGatedOAuthServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": newAccessJWT})
	})
	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	returnsWhileRefreshHeld(t, func() {
		if got := tm.GetAccessToken(context.Background()); got != "still-valid" {
			t.Errorf("want immediate still-valid token during stale-while-revalidate, got %q", got)
		}
	})
	release()
	waitRefreshIdle(t, tm)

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
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte("ok"))
			}))
			srv.EnableHTTP2 = false
			srv.StartTLS()
			defer srv.Close()

			tr := newHTTPTransport().Clone()
			tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
			target := burstTarget{client: &http.Client{Transport: tr, Timeout: 10 * time.Second}, url: srv.URL}

			// Warm up one burst so b.N measures steady-state reuse vs churn.
			runConcurrentBurst(b, target, concurrency)
			var dials int64
			b.ResetTimer()
			for range b.N {
				_, n := runConcurrentBurst(b, target, concurrency)
				dials += n
			}
			b.StopTimer()
			b.ReportMetric(float64(dials)/float64(b.N), "new-conns/op")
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
	srv, hits, release := newGatedOAuthServer(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	refreshJWT := fakeJWT(t, map[string]interface{}{
		"aud": []string{srv.URL},
		"exp": float64(time.Now().Add(time.Hour).Unix()),
	})
	tm := newTestTokenManager(t, "still-valid", time.Now().Add(20*time.Minute), 30*time.Minute)
	tm.RefreshToken = refreshJWT

	returnsWhileRefreshHeld(t, func() {
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(20)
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
	})
	release()
	waitRefreshIdle(t, tm)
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
