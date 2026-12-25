package apm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type staticPromRoundTripper struct {
	bodies map[string][]byte
}

func (rt staticPromRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	var body struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	payload := rt.bodies[classifyOpsSummaryQuery(body.Query)]
	if payload == nil {
		payload = []byte("[]")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(payload)),
		Request:    req,
	}, nil
}

func newDelayedPromServer(t testing.TB, delay time.Duration, body string, newConns *atomic.Int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, body+"\n")
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew && newConns != nil {
			newConns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

func newTransportClient(maxIdlePerHost int) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = max(tr.MaxIdleConns, maxIdlePerHost)
	tr.MaxIdleConnsPerHost = maxIdlePerHost
	return &http.Client{Transport: tr}
}

func opsSummaryArgs() ServiceOperationsSummaryArgs {
	return ServiceOperationsSummaryArgs{
		ServiceName:  "checkout",
		StartTimeISO: "2026-08-13T11:20:00Z",
		EndTimeISO:   "2026-08-13T11:35:00Z",
		Env:          "prod",
	}
}

func depGraphArgs() ServiceDependencyGraphArgs {
	return ServiceDependencyGraphArgs{
		ServiceName:  "checkout",
		StartTimeISO: "2026-08-13T11:20:00Z",
		EndTimeISO:   "2026-08-13T11:35:00Z",
		Env:          "prod",
	}
}

func BenchmarkServiceOperationsSummary_SlowNetwork(b *testing.B) {
	for _, tc := range []struct {
		name           string
		maxIdlePerHost int
	}{
		{name: "default_idle2", maxIdlePerHost: 2},
		{name: "tuned_idle16", maxIdlePerHost: 16},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var newConns atomic.Int64
			srv := newDelayedPromServer(b, 50*time.Millisecond, "[]", &newConns)
			client := newTransportClient(tc.maxIdlePerHost)
			defer client.CloseIdleConnections()
			handler := NewServiceOperationsSummaryHandler(client, testSummaryConfig(srv.URL))
			args := opsSummaryArgs()

			if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
				b.Fatalf("warmup failed: %v", err)
			}
			newConns.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
					b.Fatalf("handler failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(newConns.Load())/float64(b.N), "new_conns/op")
		})
	}
}

func BenchmarkServiceDependencyGraph_SlowNetwork(b *testing.B) {
	for _, tc := range []struct {
		name           string
		maxIdlePerHost int
	}{
		{name: "default_idle2", maxIdlePerHost: 2},
		{name: "tuned_idle16", maxIdlePerHost: 16},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var newConns atomic.Int64
			srv := newDelayedPromServer(b, 50*time.Millisecond, "[]", &newConns)
			client := newTransportClient(tc.maxIdlePerHost)
			defer client.CloseIdleConnections()
			handler := NewServiceDependencyGraphHandler(client, testSummaryConfig(srv.URL))
			args := depGraphArgs()

			if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
				b.Fatalf("warmup failed: %v", err)
			}
			newConns.Store(0)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
					b.Fatalf("handler failed: %v", err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(newConns.Load())/float64(b.N), "new_conns/op")
		})
	}
}

func buildLargeOpsSummaryBodies(totalOps int) map[string][]byte {
	quantiles := []string{"p50", "p90", "p95", "avg", "max"}
	perCat := max(1, totalOps/4)
	cats := []struct {
		prefix string
		labels func(i int) map[string]string
	}{
		{
			prefix: "server",
			labels: func(i int) map[string]string {
				return map[string]string{"span_name": fmt.Sprintf("GET /ep/%d", i), "span_kind": "SPAN_KIND_SERVER"}
			},
		},
		{
			prefix: "db",
			labels: func(i int) map[string]string {
				return map[string]string{
					"span_name":     fmt.Sprintf("SELECT tbl_%d", i),
					"db_system":     "postgres",
					"net_peer_name": fmt.Sprintf("db-%d.internal", i%4),
					"span_kind":     "SPAN_KIND_CLIENT",
				}
			},
		},
		{
			prefix: "http",
			labels: func(i int) map[string]string {
				return map[string]string{
					"span_name":     fmt.Sprintf("POST /downstream/%d", i),
					"net_peer_name": fmt.Sprintf("svc-%d.internal", i%8),
					"rpc_system":    "http",
					"span_kind":     "SPAN_KIND_CLIENT",
				}
			},
		},
		{
			prefix: "messaging",
			labels: func(i int) map[string]string {
				return map[string]string{
					"span_name":        fmt.Sprintf("publish topic-%d", i),
					"messaging_system": "kafka",
					"net_peer_name":    fmt.Sprintf("broker-%d.internal", i%3),
					"rpc_system":       "messaging",
					"span_kind":        "SPAN_KIND_PRODUCER",
				}
			},
		},
	}

	bodies := make(map[string][]byte, 12)
	for _, cat := range cats {
		tp := make([]string, 0, perCat)
		rt := make([]string, 0, perCat*len(quantiles))
		er := make([]string, 0, perCat)
		for i := 0; i < perCat; i++ {
			base := cat.labels(i)
			tp = append(tp, opsSumRow(base, fmt.Sprintf("%d", i+1)))
			er = append(er, opsSumRow(base, fmt.Sprintf("%.2f", float64(i%10)*0.5)))
			for qi, q := range quantiles {
				m := make(map[string]string, len(base)+1)
				for k, v := range base {
					m[k] = v
				}
				m["quantile"] = q
				rt = append(rt, opsSumRow(m, fmt.Sprintf("%.2f", float64(i+qi*10))))
			}
		}
		bodies[cat.prefix+"_throughput"] = []byte(opsSumRows(tp...))
		bodies[cat.prefix+"_respTime"] = []byte(opsSumRows(rt...))
		bodies[cat.prefix+"_errorRate"] = []byte(opsSumRows(er...))
	}
	return bodies
}

func BenchmarkServiceOperationsSummary_JoinCPU(b *testing.B) {
	for _, n := range []int{100, 1000, 5000} {
		b.Run(fmt.Sprintf("N=%d", n), func(b *testing.B) {
			client := &http.Client{Transport: staticPromRoundTripper{bodies: buildLargeOpsSummaryBodies(n)}}
			handler := NewServiceOperationsSummaryHandler(client, testSummaryConfig("http://bench.invalid"))
			args := opsSummaryArgs()

			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, args); err != nil {
					b.Fatalf("handler failed: %v", err)
				}
			}
		})
	}
}

func TestFanoutLatencyAndKeepAlive(t *testing.T) {
	for _, handlerName := range []string{"ops_summary", "dep_graph"} {
		for _, maxIdle := range []int{2, 16} {
			t.Run(fmt.Sprintf("%s/idle%d", handlerName, maxIdle), func(t *testing.T) {
				var newConns atomic.Int64
				srv := newDelayedPromServer(t, 50*time.Millisecond, "[]", &newConns)
				client := newTransportClient(maxIdle)
				defer client.CloseIdleConnections()
				cfg := testSummaryConfig(srv.URL)

				call := func() {
					t.Helper()
					var err error
					if handlerName == "ops_summary" {
						_, _, err = NewServiceOperationsSummaryHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, opsSummaryArgs())
					} else {
						_, _, err = NewServiceDependencyGraphHandler(client, cfg)(context.Background(), &mcp.CallToolRequest{}, depGraphArgs())
					}
					if err != nil {
						t.Fatalf("handler error: %v", err)
					}
				}

				call()
				coldConns := newConns.Load()
				newConns.Store(0)
				start := time.Now()
				call()
				warmDur := time.Since(start)
				warmConns := newConns.Load()
				t.Logf("%s idle=%d cold_new_conns=%d warm_duration=%v warm_new_conns=%d",
					handlerName, maxIdle, coldConns, warmDur, warmConns)
			})
		}
	}
}

func runErrorAndCancelSuite(
	t *testing.T,
	name string,
	call func(ctx context.Context, client *http.Client, url string) error,
	failMatch func(query string) bool,
) {
	t.Helper()

	t.Run(name+"/http_500", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if failMatch(body.Query) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, "boom")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "[]")
		}))
		defer srv.Close()

		start := time.Now()
		err := call(context.Background(), srv.Client(), srv.URL)
		if err == nil {
			t.Fatal("expected error when upstream returns 500")
		}
		t.Logf("%s http_500: calls=%d elapsed=%v err=%v", name, calls.Load(), time.Since(start), err)
	})

	t.Run(name+"/dropped_connection", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			var body struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if failMatch(body.Query) {
				hj, ok := w.(http.Hijacker)
				if !ok {
					t.Error("response writer does not support hijacking")
					http.Error(w, "no hijack", http.StatusInternalServerError)
					return
				}
				conn, _, err := hj.Hijack()
				if err != nil {
					t.Errorf("hijack failed: %v", err)
					return
				}
				_ = conn.Close()
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "[]")
		}))
		defer srv.Close()

		err := call(context.Background(), srv.Client(), srv.URL)
		if err == nil {
			t.Fatal("expected error when upstream drops connection")
		}
		t.Logf("%s dropped_connection: calls=%d err=%v", name, calls.Load(), err)
	})

	t.Run(name+"/invalid_json", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct{ Query string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.Header().Set("Content-Type", "application/json")
			if failMatch(body.Query) {
				_, _ = io.WriteString(w, "{bad json")
				return
			}
			_, _ = io.WriteString(w, "[]")
		}))
		defer srv.Close()

		err := call(context.Background(), srv.Client(), srv.URL)
		if err == nil || !strings.Contains(err.Error(), "failed to decode Prometheus response") {
			t.Fatalf("expected decode error, got %v", err)
		}
	})

	t.Run(name+"/cancelled_ctx", func(t *testing.T) {
		started := make(chan struct{}, 32)
		var (
			mu       sync.Mutex
			canceled int
			wg       sync.WaitGroup
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wg.Add(1)
			defer wg.Done()
			_, _ = io.Copy(io.Discard, r.Body)
			started <- struct{}{}
			<-r.Context().Done()
			mu.Lock()
			canceled++
			mu.Unlock()
		}))
		defer srv.CloseClientConnections()
		defer srv.Close()

		client := newTransportClient(16)
		defer client.CloseIdleConnections()
		baseGoroutines := runtime.NumGoroutine()

		ctx, cancel := context.WithCancel(context.Background())
		errCh := make(chan error, 1)
		go func() {
			errCh <- call(ctx, client, srv.URL)
		}()

		select {
		case <-started:
			cancel()
		case err := <-errCh:
			cancel()
			t.Fatalf("handler returned before reaching server: %v", err)
		case <-time.After(2 * time.Second):
			cancel()
			t.Fatal("timed out waiting for first request")
		}

		select {
		case err := <-errCh:
			if err == nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("handler did not return promptly after context cancel")
		}

		wg.Wait()
		client.CloseIdleConnections()
		deadline := time.Now().Add(500 * time.Millisecond)
		for runtime.NumGoroutine() > baseGoroutines+4 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		mu.Lock()
		gotCanceled := canceled
		mu.Unlock()
		t.Logf("%s cancelled_ctx: server_canceled=%d goroutines_before=%d goroutines_after=%d",
			name, gotCanceled, baseGoroutines, runtime.NumGoroutine())
		if gotCanceled == 0 {
			t.Fatal("expected at least one server handler to observe cancellation")
		}
		if after := runtime.NumGoroutine(); after > baseGoroutines+4 {
			t.Fatalf("possible goroutine leak: before=%d after=%d", baseGoroutines, after)
		}
	})
}

func TestAPMHandlers_ErrorAndCancelSemantics(t *testing.T) {
	runErrorAndCancelSuite(
		t,
		"ops_summary",
		func(ctx context.Context, client *http.Client, url string) error {
			_, _, err := NewServiceOperationsSummaryHandler(client, testSummaryConfig(url))(
				ctx, &mcp.CallToolRequest{}, opsSummaryArgs(),
			)
			return err
		},
		func(q string) bool { return strings.Contains(q, "SPAN_KIND_PRODUCER") && strings.Contains(q, "quantile_over_time") },
	)

	runErrorAndCancelSuite(
		t,
		"dep_graph",
		func(ctx context.Context, client *http.Client, url string) error {
			_, _, err := NewServiceDependencyGraphHandler(client, testSummaryConfig(url))(
				ctx, &mcp.CallToolRequest{}, depGraphArgs(),
			)
			return err
		},
		func(q string) bool { return strings.Contains(q, "trace_internal_call_graph_duration") },
	)
}

func TestServiceOperationsSummary_JoinEquivalenceEdgeCases(t *testing.T) {
	responses := map[string]string{
		"server_throughput": opsSumRows(
			opsSumRow(map[string]string{"span_name": "dup-op"}, "10"),
			opsSumRow(map[string]string{"span_name": "dup-op"}, "20"),
			opsSumRow(map[string]string{"span_name": "empty-rt"}, "5"),
		),
		"server_respTime": opsSumRows(
			opsSumRow(map[string]string{"span_name": "dup-op", "quantile": "p95"}, "111"),
			opsSumRow(map[string]string{"span_name": "dup-op", "quantile": "p95"}, "222"),
			opsSumRow(map[string]string{"span_name": "dup-op", "quantile": "p95"}, "not-a-number"),
			opsSumRow(map[string]string{"span_name": "dup-op"}, "999"),
			opsSumRow(map[string]string{"span_name": "dup-op", "quantile": "p50"}, "50"),
		),
		"server_errorRate": opsSumRows(
			opsSumRow(map[string]string{"span_name": "dup-op"}, "1.5"),
			opsSumRow(map[string]string{"span_name": "dup-op"}, "3.5"),
			opsSumRow(map[string]string{"span_name": "dup-op"}, "bad"),
		),
		"db_throughput": opsSumRows(
			opsSumRow(map[string]string{"span_name": "SELECT", "db_system": "postgres", "net_peer_name": "a", "rpc_system": "ignored1"}, "10"),
			opsSumRow(map[string]string{"span_name": "SELECT", "db_system": "mysql", "net_peer_name": "a"}, "20"),
		),
		"db_respTime": opsSumRows(
			opsSumRow(map[string]string{"span_name": "SELECT", "db_system": "postgres", "net_peer_name": "a", "rpc_system": "ignored2", "quantile": "p95"}, "12"),
			opsSumRow(map[string]string{"span_name": "SELECT", "db_system": "mysql", "net_peer_name": "a", "quantile": "p95"}, "34"),
		),
		"db_errorRate": opsSumRows(
			opsSumRow(map[string]string{"span_name": "SELECT", "db_system": "postgres", "net_peer_name": "a", "rpc_system": "ignored3"}, "4"),
		),
		"http_throughput": opsSumRows(
			opsSumRow(map[string]string{"span_name": "GET /x", "net_peer_name": "p1", "rpc_system": "http", "db_system": "ignored"}, "7"),
			opsSumRow(map[string]string{"span_name": "GET /x", "net_peer_name": "p2", "rpc_system": "grpc"}, "8"),
		),
		"http_respTime": opsSumRows(
			opsSumRow(map[string]string{"span_name": "GET /x", "net_peer_name": "p1", "rpc_system": "http", "quantile": "p90"}, "45"),
			opsSumRow(map[string]string{"span_name": "GET /x", "net_peer_name": "p2", "rpc_system": "grpc", "quantile": "p90"}, "67"),
		),
		"http_errorRate": opsSumRows(
			opsSumRow(map[string]string{"span_name": "GET /x", "net_peer_name": "p2", "rpc_system": "grpc"}, "9"),
		),
		"messaging_throughput": opsSumRows(
			opsSumRow(map[string]string{"span_name": "send", "messaging_system": "kafka", "net_peer_name": "b1", "rpc_system": "messaging"}, "3"),
			opsSumRow(map[string]string{"span_name": "send", "messaging_system": "sqs", "net_peer_name": "b1", "rpc_system": "messaging"}, "4"),
		),
		"messaging_respTime": opsSumRows(
			opsSumRow(map[string]string{"span_name": "send", "messaging_system": "kafka", "net_peer_name": "b1", "rpc_system": "messaging", "quantile": "max"}, "88"),
		),
		"messaging_errorRate": opsSumRows(
			opsSumRow(map[string]string{"span_name": "send", "messaging_system": "sqs", "net_peer_name": "b1", "rpc_system": "messaging"}, "6"),
		),
	}

	got := callOpsSummaryHandler(t, responses, "prod")
	want := []ServiceOperationSummary{
		{
			Name: "dup-op", ServiceName: "checkout", Env: "prod", Throughput: 10, ErrorRate: 3.5, ErrorPercent: 3.5,
			ResponseTime: map[string]float64{"p95": 222, "p90": 0, "p50": 50, "avg": 0, "max": 0},
		},
		{
			Name: "dup-op", ServiceName: "checkout", Env: "prod", Throughput: 20, ErrorRate: 3.5, ErrorPercent: 3.5,
			ResponseTime: map[string]float64{"p95": 222, "p90": 0, "p50": 50, "avg": 0, "max": 0},
		},
		{
			Name: "empty-rt", ServiceName: "checkout", Env: "prod", Throughput: 5,
			ResponseTime: map[string]float64{"p95": 0, "p90": 0, "p50": 0, "avg": 0, "max": 0},
		},
		{
			Name: "SELECT", ServiceName: "checkout", Env: "prod", DBSystem: "postgres", NetPeerName: "a", Throughput: 10, ErrorRate: 4, ErrorPercent: 4,
			ResponseTime: map[string]float64{"p95": 12, "p90": 0, "p50": 0, "avg": 0, "max": 0},
		},
		{
			Name: "SELECT", ServiceName: "checkout", Env: "prod", DBSystem: "mysql", NetPeerName: "a", Throughput: 20,
			ResponseTime: map[string]float64{"p95": 34, "p90": 0, "p50": 0, "avg": 0, "max": 0},
		},
		{
			Name: "GET /x", ServiceName: "checkout", Env: "prod", NetPeerName: "p1", RPCSystem: "http", Throughput: 7,
			ResponseTime: map[string]float64{"p95": 0, "p90": 45, "p50": 0, "avg": 0, "max": 0},
		},
		{
			Name: "GET /x", ServiceName: "checkout", Env: "prod", NetPeerName: "p2", RPCSystem: "grpc", Throughput: 8, ErrorRate: 9, ErrorPercent: 9,
			ResponseTime: map[string]float64{"p95": 0, "p90": 67, "p50": 0, "avg": 0, "max": 0},
		},
		{
			Name: "send", ServiceName: "checkout", Env: "prod", MessagingSystem: "kafka", NetPeerName: "b1", RPCSystem: "messaging", Throughput: 3,
			ResponseTime: map[string]float64{"p95": 0, "p90": 0, "p50": 0, "avg": 0, "max": 88},
		},
		{
			Name: "send", ServiceName: "checkout", Env: "prod", MessagingSystem: "sqs", NetPeerName: "b1", RPCSystem: "messaging", Throughput: 4, ErrorRate: 6, ErrorPercent: 6,
			ResponseTime: map[string]float64{"p95": 0, "p90": 0, "p50": 0, "avg": 0, "max": 0},
		},
	}

	if !reflect.DeepEqual(got.Operations, want) {
		t.Fatalf("operations mismatch\ngot:  %+v\nwant: %+v", got.Operations, want)
	}
}
