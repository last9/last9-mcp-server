package auth

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/constants"
)

type stubRoundTripper struct{}

func (stubRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, nil
}

func TestNewHTTPTransport_PoolSettings(t *testing.T) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("expected http.DefaultTransport to be *http.Transport, got %T", http.DefaultTransport)
	}
	origMaxIdlePerHost := base.MaxIdleConnsPerHost

	tr := newHTTPTransport()
	if tr == base {
		t.Fatal("newHTTPTransport must clone http.DefaultTransport, not return it directly")
	}
	if tr.MaxIdleConns != 100 {
		t.Fatalf("MaxIdleConns = %d, want 100", tr.MaxIdleConns)
	}
	if tr.MaxIdleConnsPerHost != 32 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 32", tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
	if base.MaxIdleConnsPerHost != origMaxIdlePerHost {
		t.Fatalf("http.DefaultTransport.MaxIdleConnsPerHost mutated: got %d, want %d", base.MaxIdleConnsPerHost, origMaxIdlePerHost)
	}
}

func TestNewHTTPTransport_NonTransportDefaultFallback(t *testing.T) {
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })

	http.DefaultTransport = stubRoundTripper{}

	tr := newHTTPTransport()
	if tr.MaxIdleConns != 100 {
		t.Fatalf("MaxIdleConns = %d, want 100", tr.MaxIdleConns)
	}
	if tr.MaxIdleConnsPerHost != 32 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want 32", tr.MaxIdleConnsPerHost)
	}
	if tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("IdleConnTimeout = %v, want 90s", tr.IdleConnTimeout)
	}
}

func TestGetHTTPClient_SingletonAndTimeout(t *testing.T) {
	c1 := GetHTTPClient()
	c2 := GetHTTPClient()
	if c1 == nil {
		t.Fatal("GetHTTPClient returned nil")
	}
	if c1 != c2 {
		t.Fatal("GetHTTPClient did not return singleton instance")
	}
	if c1.Timeout != constants.DefaultHTTPTimeout {
		t.Fatalf("Timeout = %v, want %v", c1.Timeout, constants.DefaultHTTPTimeout)
	}
	if c1.Transport == nil {
		t.Fatal("GetHTTPClient().Transport is nil")
	}
}

func runConcurrentWaves(tb testing.TB, tr *http.Transport, waves, concurrency int) int64 {
	tb.Helper()

	var waveArrived atomic.Int32
	var releaseMu sync.Mutex
	releaseCh := make(chan struct{})

	var newConns atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		releaseMu.Lock()
		ch := releaseCh
		releaseMu.Unlock()

		if waveArrived.Add(1) == int32(concurrency) {
			close(ch)
		}
		select {
		case <-ch:
		case <-r.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	srv.StartTLS()
	defer srv.Close()

	srvTLS := srv.Client().Transport.(*http.Transport).TLSClientConfig
	tr.TLSClientConfig = srvTLS.Clone()
	defer tr.CloseIdleConnections()

	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}

	for range waves {
		waveArrived.Store(0)
		releaseMu.Lock()
		releaseCh = make(chan struct{})
		releaseMu.Unlock()

		var wg sync.WaitGroup
		wg.Add(concurrency)
		for range concurrency {
			go func() {
				defer wg.Done()
				resp, err := client.Get(srv.URL)
				if err != nil {
					tb.Errorf("GET failed: %v", err)
					return
				}
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}()
		}
		wg.Wait()
	}

	return newConns.Load()
}

func TestHTTPTransport_ConnectionReuseAcrossWaves(t *testing.T) {
	const (
		waves       = 5
		concurrency = 10
	)

	defaultTr := http.DefaultTransport.(*http.Transport).Clone()
	defaultConns := runConcurrentWaves(t, defaultTr, waves, concurrency)

	tunedTr := newHTTPTransport()
	tunedConns := runConcurrentWaves(t, tunedTr, waves, concurrency)

	t.Logf("new TLS connections across %d waves x %d concurrent requests: default=%d, tuned=%d",
		waves, concurrency, defaultConns, tunedConns)

	if tunedConns > int64(concurrency) {
		t.Fatalf("tuned transport opened %d connections for concurrency %d, expected <= %d",
			tunedConns, concurrency, concurrency)
	}
	if defaultConns <= tunedConns {
		t.Fatalf("expected default transport (%d conns) to open more connections than tuned transport (%d conns)",
			defaultConns, tunedConns)
	}
}

func BenchmarkHTTPTransport_ConcurrentWaves(b *testing.B) {
	const (
		waves       = 5
		concurrency = 10
	)

	cases := []struct {
		name      string
		transport func() *http.Transport
	}{
		{
			name: "DefaultPool",
			transport: func() *http.Transport {
				return http.DefaultTransport.(*http.Transport).Clone()
			},
		},
		{
			name:      "TunedPool",
			transport: newHTTPTransport,
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			var totalConns int64
			b.ResetTimer()
			for range b.N {
				totalConns += runConcurrentWaves(b, tc.transport(), waves, concurrency)
			}
			b.StopTimer()
			b.ReportMetric(float64(totalConns)/float64(b.N), "conns/op")
		})
	}
}
