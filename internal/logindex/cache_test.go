package logindex

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestCacheDeduplicatesConsecutiveCalls(t *testing.T) {
	const (
		physUUID  = "22222222-3333-4444-5555-666666666666"
		rehydUUID = "11111111-2222-3333-4444-555555555555"
	)

	var physCalls, rehydCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/logs_settings/physical_indexes":
			physCalls.Add(1)
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`))
		case "/logs_settings/rehydration":
			rehydCalls.Add(1)
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := testLogIndexConfig(server.URL)
	for i := 0; i < 10; i++ {
		got, err := Resolve(context.Background(), server.Client(), cfg, "physical_index:"+physUUID)
		if err != nil {
			t.Fatalf("call %d physical Resolve() error = %v", i, err)
		}
		if got.QueryParam != "physical_index:payments" {
			t.Fatalf("call %d physical QueryParam = %q, want physical_index:payments", i, got.QueryParam)
		}

		gotRehyd, err := Resolve(context.Background(), server.Client(), cfg, "rehydration_index:"+rehydUUID)
		if err != nil {
			t.Fatalf("call %d rehydration Resolve() error = %v", i, err)
		}
		if gotRehyd.QueryParam != "rehydration_index:oct_rehyd" {
			t.Fatalf("call %d rehydration QueryParam = %q, want rehydration_index:oct_rehyd", i, gotRehyd.QueryParam)
		}
	}

	if got := physCalls.Load(); got != 1 {
		t.Fatalf("physical upstream calls = %d, want 1", got)
	}
	if got := rehydCalls.Load(); got != 1 {
		t.Fatalf("rehydration upstream calls = %d, want 1", got)
	}

	dashParam, err := ResolveDashboardParam(context.Background(), server.Client(), cfg, "physical_index:payments")
	if err != nil {
		t.Fatalf("ResolveDashboardParam() error = %v", err)
	}
	if dashParam != "physical:"+physUUID {
		t.Fatalf("ResolveDashboardParam() = %q, want physical:%s", dashParam, physUUID)
	}
	if got := physCalls.Load(); got != 1 {
		t.Fatalf("physical upstream calls after ResolveDashboardParam = %d, want 1", got)
	}
}

func TestCacheIsolatesTenantsByTokenAndRegion(t *testing.T) {
	const physUUID = "33333333-4444-5555-6666-777777777777"

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		token := r.Header.Get("X-LAST9-API-TOKEN")
		region := r.URL.Query().Get("region")
		switch {
		case token == "Bearer token-tenant-a" && region == "us-east-1":
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"tenant-a-east"}]}`))
		case token == "Bearer token-tenant-b" && region == "us-east-1":
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"tenant-b-east"}]}`))
		case token == "Bearer token-tenant-a" && region == "eu-west-1":
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"tenant-a-eu"}]}`))
		default:
			t.Errorf("unexpected token=%q region=%q", token, region)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer server.Close()

	cfgEast := testLogIndexConfig(server.URL)
	ctxA := auth.WithRequestToken(context.Background(), "token-tenant-a")
	ctxB := auth.WithRequestToken(context.Background(), "token-tenant-b")

	gotA, err := Resolve(ctxA, server.Client(), cfgEast, "physical_index:"+physUUID)
	if err != nil {
		t.Fatalf("tenant A Resolve() error = %v", err)
	}
	if gotA.QueryParam != "physical_index:tenant-a-east" {
		t.Fatalf("tenant A QueryParam = %q, want physical_index:tenant-a-east", gotA.QueryParam)
	}

	gotB, err := Resolve(ctxB, server.Client(), cfgEast, "physical_index:"+physUUID)
	if err != nil {
		t.Fatalf("tenant B Resolve() error = %v", err)
	}
	if gotB.QueryParam != "physical_index:tenant-b-east" {
		t.Fatalf("tenant B QueryParam = %q, want physical_index:tenant-b-east", gotB.QueryParam)
	}

	cfgEU := testLogIndexConfig(server.URL)
	cfgEU.Region = "eu-west-1"
	gotAEU, err := Resolve(ctxA, server.Client(), cfgEU, "physical_index:"+physUUID)
	if err != nil {
		t.Fatalf("tenant A EU Resolve() error = %v", err)
	}
	if gotAEU.QueryParam != "physical_index:tenant-a-eu" {
		t.Fatalf("tenant A EU QueryParam = %q, want physical_index:tenant-a-eu", gotAEU.QueryParam)
	}

	if got := calls.Load(); got != 3 {
		t.Fatalf("upstream calls = %d, want 3 (one per tenant/region)", got)
	}

	// Repeated calls for each tenant/region must hit their own isolated cache entries.
	gotA2, err := Resolve(ctxA, server.Client(), cfgEast, "physical_index:"+physUUID)
	if err != nil || gotA2.QueryParam != "physical_index:tenant-a-east" {
		t.Fatalf("tenant A cached Resolve() = %+v, %v", gotA2, err)
	}
	gotB2, err := Resolve(ctxB, server.Client(), cfgEast, "physical_index:"+physUUID)
	if err != nil || gotB2.QueryParam != "physical_index:tenant-b-east" {
		t.Fatalf("tenant B cached Resolve() = %+v, %v", gotB2, err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("upstream calls after cached hits = %d, want 3", got)
	}
}

func TestCacheDoesNotStickNonSuccessRehydrationStatus(t *testing.T) {
	const rehydUUID = "44444444-5555-6666-7777-888888888888"

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		status := "pending"
		if n >= 2 {
			status = "success"
		}
		_, _ = w.Write([]byte(`{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"` + status + `"}]}`))
	}))
	defer server.Close()

	cfg := testLogIndexConfig(server.URL)

	_, err := Resolve(context.Background(), server.Client(), cfg, "rehydration_index:"+rehydUUID)
	if err == nil || !strings.Contains(err.Error(), "status: pending") {
		t.Fatalf("first Resolve() error = %v, want status: pending", err)
	}

	got, err := Resolve(context.Background(), server.Client(), cfg, "rehydration_index:"+rehydUUID)
	if err != nil {
		t.Fatalf("second Resolve() error = %v", err)
	}
	if got.QueryParam != "rehydration_index:oct_rehyd" {
		t.Fatalf("second Resolve() QueryParam = %q, want rehydration_index:oct_rehyd", got.QueryParam)
	}
	if gotCalls := calls.Load(); gotCalls != 2 {
		t.Fatalf("upstream calls after transition = %d, want 2", gotCalls)
	}

	// Once status is success, subsequent calls are served from cache.
	got2, err := Resolve(context.Background(), server.Client(), cfg, "rehydration_index:"+rehydUUID)
	if err != nil || got2.QueryParam != "rehydration_index:oct_rehyd" {
		t.Fatalf("third Resolve() = %+v, %v", got2, err)
	}
	if gotCalls := calls.Load(); gotCalls != 2 {
		t.Fatalf("upstream calls after success cache hit = %d, want 2", gotCalls)
	}
}

// Each lookup site must refetch when the cached list lacks the requested
// index, so an index created within the TTL resolves on its first request.
func TestCacheRefreshesWhenCachedListMissesIndex(t *testing.T) {
	const (
		cachedPhysUUID  = "aaaaaaaa-1111-2222-3333-444444444444"
		newPhysUUID     = "bbbbbbbb-1111-2222-3333-444444444444"
		cachedRehydUUID = "cccccccc-1111-2222-3333-444444444444"
		newRehydUUID    = "dddddddd-1111-2222-3333-444444444444"
	)
	physCached := `{"id":"` + cachedPhysUUID + `","name":"payments"}`
	physNew := `{"id":"` + newPhysUUID + `","name":"orders"}`
	rehydCached := `{"id":"` + cachedRehydUUID + `","block_name":"sep_rehyd","status":"success"}`
	rehydNew := `{"id":"` + newRehydUUID + `","block_name":"oct_rehyd","status":"success"}`

	tests := []struct {
		name    string
		path    string
		first   string
		second  string
		warm    func(context.Context, *http.Client, models.Config) error
		lookup  func(context.Context, *http.Client, models.Config) (string, error)
		wantGot string
	}{
		{
			name:   "resolvePhysical",
			path:   "/logs_settings/physical_indexes",
			first:  physCached,
			second: physCached + "," + physNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				_, err := Resolve(ctx, c, cfg, "physical_index:"+cachedPhysUUID)
				return err
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				got, err := Resolve(ctx, c, cfg, "physical_index:"+newPhysUUID)
				return got.QueryParam, err
			},
			wantGot: "physical_index:orders",
		},
		{
			name:   "physicalIndexID",
			path:   "/logs_settings/physical_indexes",
			first:  physCached,
			second: physCached + "," + physNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				_, err := ResolveDashboardParam(ctx, c, cfg, "physical_index:payments")
				return err
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				return ResolveDashboardParam(ctx, c, cfg, "physical_index:orders")
			},
			wantGot: "physical:" + newPhysUUID,
		},
		{
			name:   "resolveRehydration",
			path:   "/logs_settings/rehydration",
			first:  rehydCached,
			second: rehydCached + "," + rehydNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				_, err := Resolve(ctx, c, cfg, "rehydration_index:"+cachedRehydUUID)
				return err
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				got, err := Resolve(ctx, c, cfg, "rehydration_index:"+newRehydUUID)
				return got.QueryParam, err
			},
			wantGot: "rehydration_index:oct_rehyd",
		},
		{
			name:   "rehydrationIndexID",
			path:   "/logs_settings/rehydration",
			first:  rehydCached,
			second: rehydCached + "," + rehydNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				_, err := ResolveDashboardParam(ctx, c, cfg, "rehydration_index:sep_rehyd")
				return err
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				return ResolveDashboardParam(ctx, c, cfg, "rehydration_index:oct_rehyd")
			},
			wantGot: "rehydration:" + newRehydUUID,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.path {
					t.Errorf("unexpected path %q", r.URL.Path)
					http.Error(w, "not found", http.StatusNotFound)
					return
				}
				items := tt.first
				if calls.Add(1) >= 2 {
					items = tt.second
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"properties":[` + items + `]}`))
			}))
			defer server.Close()

			ctx := context.Background()
			cfg := testLogIndexConfig(server.URL)
			if err := tt.warm(ctx, server.Client(), cfg); err != nil {
				t.Fatalf("warm lookup error = %v", err)
			}

			got, err := tt.lookup(ctx, server.Client(), cfg)
			if err != nil {
				t.Fatalf("lookup of index missing from cache error = %v", err)
			}
			if got != tt.wantGot {
				t.Fatalf("lookup = %q, want %q", got, tt.wantGot)
			}
			if gotCalls := calls.Load(); gotCalls != 2 {
				t.Fatalf("upstream calls = %d, want 2 (warm fetch + refresh on miss)", gotCalls)
			}
		})
	}
}

func TestCacheDoesNotCacheErrors(t *testing.T) {
	const physUUID = "55555555-6666-7777-8888-999999999999"

	statuses := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError, http.StatusOK}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := int(calls.Add(1)) - 1
		if idx >= len(statuses) {
			idx = len(statuses) - 1
		}
		status := statuses[idx]
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":"failure"}`))
	}))
	defer server.Close()

	cfg := testLogIndexConfig(server.URL)
	for i := 0; i < 3; i++ {
		if _, err := Resolve(context.Background(), server.Client(), cfg, "physical_index:"+physUUID); err == nil {
			t.Fatalf("call %d expected error for status %d, got nil", i, statuses[i])
		}
	}

	got, err := Resolve(context.Background(), server.Client(), cfg, "physical_index:"+physUUID)
	if err != nil {
		t.Fatalf("recovery Resolve() error = %v", err)
	}
	if got.QueryParam != "physical_index:payments" {
		t.Fatalf("recovery QueryParam = %q, want physical_index:payments", got.QueryParam)
	}
	if gotCalls := calls.Load(); gotCalls != 4 {
		t.Fatalf("upstream calls = %d, want 4", gotCalls)
	}
}

func TestCacheBoundedLRUEvictionAndTTLExpiry(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache := newIndexCache(60*time.Second, 2)
	cache.now = func() time.Time { return now }

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"properties":[{"id":"idx-1","name":"` + r.URL.Query().Get("region") + `"}]}`))
	}))
	defer server.Close()

	fetch := func(region string) ([]string, bool) {
		cfg := testLogIndexConfig(server.URL)
		cfg.Region = region
		api := last9api.NewClient(server.Client(), cfg)
		items, fromCache, err := cache.listPhysical(context.Background(), api, cfg)
		if err != nil {
			t.Fatalf("listPhysical(%s) error = %v", region, err)
		}
		names := make([]string, len(items))
		for i, item := range items {
			names[i] = item.Name
		}
		return names, fromCache
	}

	// Fill capacity=2 with r1 and r2.
	_, fromCache := fetch("r1")
	if fromCache {
		t.Fatal("r1 should be a cold fetch")
	}
	_, fromCache = fetch("r2")
	if fromCache {
		t.Fatal("r2 should be a cold fetch")
	}
	if cache.len() != 2 {
		t.Fatalf("cache.len() = %d, want 2", cache.len())
	}

	// Touch r1 so r2 becomes least-recently-used.
	_, fromCache = fetch("r1")
	if !fromCache {
		t.Fatal("r1 should hit cache")
	}

	// Insert r3 -> evicts r2 (LRU), keeps r1 and r3.
	_, fromCache = fetch("r3")
	if fromCache {
		t.Fatal("r3 should be a cold fetch")
	}
	if cache.len() != 2 {
		t.Fatalf("cache.len() after eviction = %d, want 2", cache.len())
	}

	if _, hit := fetch("r1"); !hit {
		t.Fatal("r1 should still be cached")
	}
	if _, hit := fetch("r2"); hit {
		t.Fatal("r2 should have been evicted")
	}

	// Advance past TTL -> r2 expires and re-fetches; inserting r4 sweeps expired r1 while keeping live r2.
	now = now.Add(61 * time.Second)
	if _, hit := fetch("r2"); hit {
		t.Fatal("r2 should be expired after TTL")
	}
	if _, hit := fetch("r4"); hit {
		t.Fatal("r4 should be a cold fetch")
	}
	if cache.len() != 2 {
		t.Fatalf("cache.len() after expired sweep = %d, want 2", cache.len())
	}
	if _, hit := fetch("r2"); !hit {
		t.Fatal("live r2 should remain cached after expired r1 was swept")
	}
	if got := calls.Load(); got != 6 {
		t.Fatalf("upstream calls = %d, want 6", got)
	}
}

func TestCacheSingleflightCancellationSafety(t *testing.T) {
	const physUUID = "66666666-7777-8888-9999-aaaaaaaaaaaa"

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	var startOnce sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`))
	}))
	defer server.Close()

	cfg := testLogIndexConfig(server.URL)

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	err1Ch := make(chan error, 1)
	go func() {
		_, err := Resolve(ctx1, server.Client(), cfg, "physical_index:"+physUUID)
		err1Ch <- err
	}()

	select {
	case <-started:
	case err1 := <-err1Ch:
		t.Fatalf("caller 1 failed before server received request: %v", err1)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for server to receive request")
	}

	type result struct {
		resolved Resolved
		err      error
	}
	res2Ch := make(chan result, 1)
	go func() {
		r, err := Resolve(context.Background(), server.Client(), cfg, "physical_index:"+physUUID)
		res2Ch <- result{resolved: r, err: err}
	}()

	// Give caller 2 a moment to join the singleflight group before cancelling caller 1.
	time.Sleep(25 * time.Millisecond)
	cancel1()

	select {
	case err1 := <-err1Ch:
		if !errors.Is(err1, context.Canceled) {
			t.Fatalf("caller 1 error = %v, want context.Canceled", err1)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller 1 did not return promptly after cancellation")
	}

	close(release)

	select {
	case res2 := <-res2Ch:
		if res2.err != nil {
			t.Fatalf("caller 2 error = %v, want nil", res2.err)
		}
		if res2.resolved.QueryParam != "physical_index:payments" {
			t.Fatalf("caller 2 QueryParam = %q, want physical_index:payments", res2.resolved.QueryParam)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller 2 timed out waiting for shared fetch")
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1 (singleflight coalesced)", got)
	}
}

func TestCacheBypassesWhenConfigIncomplete(t *testing.T) {
	cfg := models.Config{APIBaseURL: "https://example.invalid", Region: "us-east-1"}
	if _, ok := makeCacheKey(context.Background(), cfg, kindPhysical); ok {
		t.Fatal("expected makeCacheKey to return false when TokenManager is nil")
	}
}

func BenchmarkResolveCached(b *testing.B) {
	const physUUID = "77777777-8888-9999-aaaa-bbbbbbbbbbbb"
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`))
	}))
	defer server.Close()

	cfg := testLogIndexConfig(server.URL)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Resolve(context.Background(), server.Client(), cfg, "physical_index:"+physUUID); err != nil {
			b.Fatalf("Resolve() error = %v", err)
		}
	}
	b.ReportMetric(float64(calls.Load()), "http_calls")
	b.ReportMetric(float64(calls.Load())/float64(b.N), "http_calls/op")
	_ = fmt.Sprintf("calls=%d", calls.Load())
}
