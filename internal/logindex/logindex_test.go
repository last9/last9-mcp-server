package logindex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

func testLogIndexConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		Region:     "us-east-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func TestResolveDashboardParam(t *testing.T) {
	tests := []struct {
		name     string
		index    string
		endpoint string
		response string
		want     string
	}{
		{
			name:     "physical index resolves by name",
			index:    "physical_index:payments",
			endpoint: "/logs_settings/physical_indexes",
			response: `{"properties":[{"id":"idx-123","name":"payments"}]}`,
			want:     "physical:idx-123",
		},
		{
			name:     "rehydration index resolves by block name",
			index:    "rehydration_index:block-a",
			endpoint: "/logs_settings/rehydration",
			response: `{"properties":[{"id":"rehyd-456","block_name":"block-a"}]}`,
			want:     "rehydration:rehyd-456",
		},
		{
			name:     "rehydration index prefers active block when names repeat",
			index:    "rehydration_index:block-a",
			endpoint: "/logs_settings/rehydration",
			response: `{"properties":[{"id":"rehyd-old","block_name":"block-a","status":"expired"},{"id":"rehyd-live","block_name":"block-a","status":"success"}]}`,
			want:     "rehydration:rehyd-live",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.endpoint {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
					return
				}
				if got := r.URL.Query().Get("region"); got != "us-east-1" {
					t.Errorf("unexpected region %q", got)
					http.Error(w, "unexpected region", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			got, err := ResolveDashboardParam(context.Background(), server.Client(), testLogIndexConfig(server.URL), tt.index)
			if err != nil {
				t.Fatalf("ResolveDashboardParam() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("ResolveDashboardParam() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	const (
		rehydUUID = "11111111-2222-3333-4444-555555555555"
		physUUID  = "22222222-3333-4444-5555-666666666666"
	)

	tests := []struct {
		name           string
		index          string
		endpoint       string
		statusCode     int
		response       string
		want           Resolved
		wantCalls      int32
		wantErrContain string
		wantErrAbsent  string
		wantSystemErr  bool
		wantRetryable  bool // every other failure is stable: a retry cannot change it
	}{
		{
			name:      "empty index makes no requests",
			index:     "   ",
			want:      Resolved{},
			wantCalls: 0,
		},
		{
			name:      "default physical index is the omitted index",
			index:     "physical_index:default",
			want:      Resolved{},
			wantCalls: 0,
		},
		{
			name:      "default physical index with the ID prefix is the omitted index",
			index:     " physical: default ",
			want:      Resolved{},
			wantCalls: 0,
		},
		{
			name:      "named physical index passes through without lookup",
			index:     "physical_index:payments",
			want:      Resolved{QueryParam: "physical_index:payments"},
			wantCalls: 0,
		},
		{
			name:      "named rehydration index passes through without lookup",
			index:     "rehydration_index:oct_rehyd",
			want:      Resolved{QueryParam: "rehydration_index:oct_rehyd"},
			wantCalls: 0,
		},
		{
			name:      "qualified non-UUID ID is a block name, not an ID lookup",
			index:     "rehydration_index:rehyd-1",
			want:      Resolved{QueryParam: "rehydration_index:rehyd-1"},
			wantCalls: 0,
		},
		{
			name:       "rehydration_index UUID resolves to block name",
			index:      "rehydration_index:" + rehydUUID,
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       Resolved{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration_index uppercase UUID resolves case-insensitively",
			index:      "rehydration_index:" + strings.ToUpper(rehydUUID),
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       Resolved{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration UI prefix with UUID resolves to block name",
			index:      "rehydration:" + rehydUUID,
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       Resolved{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration UI prefix with block name resolves ID and block",
			index:      "rehydration:oct_rehyd",
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"expired"},{"id":"rehyd-active","block_name":"oct_rehyd","status":"success"}]}`,
			want:       Resolved{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:rehyd-active"},
			wantCalls:  1,
		},
		{
			name:       "physical_index UUID resolves to physical name",
			index:      "physical_index:" + physUUID,
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`,
			want:       Resolved{QueryParam: "physical_index:payments", DashboardParam: "physical:" + physUUID},
			wantCalls:  1,
		},
		{
			name:       "physical UI prefix resolves by id",
			index:      "physical:idx-123",
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"idx-123","name":"payments"}]}`,
			want:       Resolved{QueryParam: "physical_index:payments", DashboardParam: "physical:idx-123"},
			wantCalls:  1,
		},
		{
			name:           "expired rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"expired"}]}`,
			wantCalls:      1,
			wantErrContain: "status: expired",
		},
		{
			name:           "pending rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"pending"}]}`,
			wantCalls:      1,
			wantErrContain: "status: pending",
		},
		{
			name:           "in-progress rehydration block is rejected",
			index:          "rehydration:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"in-progress"}]}`,
			wantCalls:      1,
			wantErrContain: "status: in-progress",
		},
		{
			name:           "error rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"error"}]}`,
			wantCalls:      1,
			wantErrContain: "status: error",
		},
		{
			name:           "deleted rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"deleted"}]}`,
			wantCalls:      1,
			wantErrContain: "status: deleted",
		},
		{
			name:           "unknown UUID returns not found in region",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[]}`,
			wantCalls:      1,
			wantErrContain: `not found in region "us-east-1"`,
			wantErrAbsent:  "confirm the region",
		},
		{
			name:           "404 from rehydration settings points at the region",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusNotFound,
			response:       `{"error":"rehydration logs settings not found"}`,
			wantCalls:      1,
			wantErrContain: `rehydration index "` + rehydUUID + `" not found: region "us-east-1" has no rehydration index settings; confirm the region`,
		},
		{
			name:           "404 from physical settings points at the region",
			index:          "physical:" + physUUID,
			endpoint:       "/logs_settings/physical_indexes",
			statusCode:     http.StatusNotFound,
			response:       `{"error":"physical logs settings not found"}`,
			wantCalls:      1,
			wantErrContain: `physical index "` + physUUID + `" not found: region "us-east-1" has no physical index settings; confirm the region`,
		},
		{
			name:           "500 from logs settings returns sanitized system error",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusInternalServerError,
			response:       `{"secret":"raw-upstream-token"}`,
			wantCalls:      1,
			wantErrContain: "rehydration index settings failed with HTTP 500",
			wantSystemErr:  true,
			wantRetryable:  true,
		},
		{
			name:           "malformed bare value rejected before requests",
			index:          "nope",
			wantCalls:      0,
			wantErrContain: "index must use",
		},
		{
			name:           "empty rehydration_index suffix rejected before requests",
			index:          "rehydration_index: ",
			wantCalls:      0,
			wantErrContain: "rehydration block name",
		},
		{
			name:           "empty rehydration suffix rejected before requests",
			index:          "rehydration:",
			wantCalls:      0,
			wantErrContain: "rehydration index id",
		},
		{
			name:           "empty physical suffix rejected before requests",
			index:          "physical:",
			wantCalls:      0,
			wantErrContain: "physical index id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tt.endpoint != "" && r.URL.Path != tt.endpoint {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
					return
				}
				if got := r.URL.Query().Get("region"); got != "us-east-1" {
					t.Errorf("unexpected region %q", got)
					http.Error(w, "unexpected region", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			got, err := Resolve(context.Background(), server.Client(), testLogIndexConfig(server.URL), tt.index)
			if calls.Load() != tt.wantCalls {
				t.Fatalf("HTTP calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
			if tt.wantErrContain != "" {
				if err == nil {
					t.Fatalf("Resolve() expected error containing %q, got nil", tt.wantErrContain)
				}
				if !strings.Contains(err.Error(), tt.wantErrContain) {
					t.Fatalf("Resolve() error = %q, want substring %q", err.Error(), tt.wantErrContain)
				}
				if tt.wantErrAbsent != "" && strings.Contains(err.Error(), tt.wantErrAbsent) {
					t.Fatalf("Resolve() error = %q, must not contain %q", err.Error(), tt.wantErrAbsent)
				}
				if tt.wantSystemErr && !utils.IsSystemError(err) {
					t.Fatalf("Resolve() expected SystemError, got %T", err)
				}
				if IsStable(err) == tt.wantRetryable {
					t.Fatalf("Resolve() IsStable = %v, want %v for %q", IsStable(err), !tt.wantRetryable, err)
				}
				if strings.Contains(err.Error(), "raw-upstream-token") {
					t.Fatalf("Resolve() leaked upstream body: %q", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve() unexpected error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Resolve() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResponse(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}
}

func resetIndexCacheForTest(t *testing.T) {
	t.Helper()
	prevCache := defaultIndexCache
	prevNow := cacheNow
	prevTimeout := indexFetchTimeout
	defaultIndexCache = newIndexCache()
	t.Cleanup(func() {
		defaultIndexCache = prevCache
		cacheNow = prevNow
		indexFetchTimeout = prevTimeout
	})
}

func TestLogIndexCacheHitAndExpiry(t *testing.T) {
	resetIndexCacheForTest(t)

	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	cacheNow = func() time.Time { return now }

	var physCalls, rehydCalls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/logs_settings/physical_indexes":
				n := physCalls.Add(1)
				return jsonResponse(r, http.StatusOK, fmt.Sprintf(`{"properties":[{"id":"idx-%d","name":"payments"}]}`, n)), nil
			case "/logs_settings/rehydration":
				n := rehydCalls.Add(1)
				return jsonResponse(r, http.StatusOK, fmt.Sprintf(`{"properties":[{"id":"rehyd-%d","block_name":"block-a","status":"success"}]}`, n)), nil
			default:
				return jsonResponse(r, http.StatusNotFound, `{}`), nil
			}
		}),
	}
	cfg := testLogIndexConfig("https://cache-hit.invalid")
	ctx := context.Background()

	got, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
	if err != nil || got != "physical:idx-1" {
		t.Fatalf("first physical lookup = (%q, %v), want (physical:idx-1, nil)", got, err)
	}

	now = now.Add(indexCacheTTL - time.Second)
	got, err = ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
	if err != nil || got != "physical:idx-1" {
		t.Fatalf("cached physical lookup = (%q, %v), want (physical:idx-1, nil)", got, err)
	}
	resolved, err := Resolve(ctx, client, cfg, "physical:idx-1")
	if err != nil || resolved.QueryParam != "physical_index:payments" {
		t.Fatalf("Resolve(physical:idx-1) = (%+v, %v), want cached physical_index:payments", resolved, err)
	}
	if physCalls.Load() != 1 {
		t.Fatalf("physical upstream calls before expiry = %d, want 1", physCalls.Load())
	}

	got, err = ResolveDashboardParam(ctx, client, cfg, "rehydration_index:block-a")
	if err != nil || got != "rehydration:rehyd-1" {
		t.Fatalf("first rehydration lookup = (%q, %v), want (rehydration:rehyd-1, nil)", got, err)
	}
	if rehydCalls.Load() != 1 {
		t.Fatalf("rehydration upstream calls = %d, want 1", rehydCalls.Load())
	}

	now = now.Add(time.Second)
	got, err = ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
	if err != nil || got != "physical:idx-2" {
		t.Fatalf("post-expiry physical lookup = (%q, %v), want (physical:idx-2, nil)", got, err)
	}
	if physCalls.Load() != 2 {
		t.Fatalf("physical upstream calls after expiry = %d, want 2", physCalls.Load())
	}
}

func TestLogIndexCacheErrorsNotCached(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		useDashFn bool
	}{
		{"dashboard 500 not cached", http.StatusInternalServerError, true},
		{"dashboard 404 not cached", http.StatusNotFound, true},
		{"resolve 404 not cached", http.StatusNotFound, false},
		{"resolve 500 not cached", http.StatusInternalServerError, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetIndexCacheForTest(t)
			var calls atomic.Int32
			client := &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if calls.Add(1) == 1 {
						return jsonResponse(r, tt.status, `{"error":"boom"}`), nil
					}
					return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-ok","name":"payments"}]}`), nil
				}),
			}
			cfg := testLogIndexConfig("https://cache-err.invalid")
			ctx := context.Background()

			if tt.useDashFn {
				if _, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments"); err == nil {
					t.Fatal("expected error on first call")
				}
				got, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
				if err != nil || got != "physical:idx-ok" {
					t.Fatalf("second call = (%q, %v), want (physical:idx-ok, nil)", got, err)
				}
			} else {
				if _, err := Resolve(ctx, client, cfg, "physical:idx-ok"); err == nil {
					t.Fatal("expected error on first call")
				}
				got, err := Resolve(ctx, client, cfg, "physical:idx-ok")
				if err != nil || got.QueryParam != "physical_index:payments" {
					t.Fatalf("second call = (%+v, %v), want physical_index:payments", got, err)
				}
			}
			if calls.Load() != 2 {
				t.Fatalf("upstream calls = %d, want 2", calls.Load())
			}
		})
	}
}

func TestLogIndexCacheIsolation(t *testing.T) {
	resetIndexCacheForTest(t)

	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			n := calls.Add(1)
			region := r.URL.Query().Get("region")
			token := r.Header.Get("X-Last9-API-Token")
			id := fmt.Sprintf("call-%d-%s-%s", n, region, strings.TrimPrefix(token, "Bearer "))
			return jsonResponse(r, http.StatusOK, fmt.Sprintf(`{"properties":[{"id":%q,"name":"payments"}]}`, id)), nil
		}),
	}

	baseCfg := testLogIndexConfig("https://iso-a.invalid")
	baseCfg.OrgSlug = "org-a"

	cases := []struct {
		name string
		ctx  context.Context
		cfg  models.Config
	}{
		{"baseline", context.Background(), baseCfg},
		{"different region", context.Background(), func() models.Config { c := baseCfg; c.Region = "ap-south-1"; return c }()},
		{"different base URL", context.Background(), func() models.Config { c := baseCfg; c.APIBaseURL = "https://iso-b.invalid"; return c }()},
		{"different org slug", context.Background(), func() models.Config { c := baseCfg; c.OrgSlug = "org-b"; return c }()},
		{"different org token", context.Background(), func() models.Config {
			c := baseCfg
			c.TokenManager = &auth.TokenManager{AccessToken: "org-token-b", ExpiresAt: time.Now().Add(time.Hour)}
			return c
		}()},
		{"request token user-a", auth.WithRequestToken(context.Background(), "user-a"), baseCfg},
		{"request token user-b", auth.WithRequestToken(context.Background(), "user-b"), baseCfg},
		{"caller identity user-a", auth.WithCallerIdentity(context.Background(), "user-a"), baseCfg},
		{"caller identity user-b", auth.WithCallerIdentity(context.Background(), "user-b"), baseCfg},
		// Strict mode carries the verified token as both identity and request
		// token; shadow mode carries only the identity, as in the cases above.
		{"strict caller user-a", auth.WithRequestToken(auth.WithCallerIdentity(context.Background(), "user-a"), "user-a"), baseCfg},
		{"strict caller user-b", auth.WithRequestToken(auth.WithCallerIdentity(context.Background(), "user-b"), "user-b"), baseCfg},
	}

	seen := make(map[string]string)
	for i, tc := range cases {
		got, err := ResolveDashboardParam(tc.ctx, client, tc.cfg, "physical_index:payments")
		if err != nil {
			t.Fatalf("%s: ResolveDashboardParam() error = %v", tc.name, err)
		}
		if prev, dup := seen[got]; dup {
			t.Fatalf("%s reused cached value %q from %s", tc.name, got, prev)
		}
		seen[got] = tc.name
		if want := int32(i + 1); calls.Load() != want {
			t.Fatalf("%s: upstream calls = %d, want %d", tc.name, calls.Load(), want)
		}
	}
}

func TestLogIndexCacheSingleflightCoalescing(t *testing.T) {
	resetIndexCacheForTest(t)

	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(30 * time.Millisecond)
			return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-shared","name":"payments"}]}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://singleflight.invalid")

	const workers = 6
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments")
			if err != nil {
				errs <- err
				return
			}
			if got != "physical:idx-shared" {
				errs <- fmt.Errorf("got %q, want physical:idx-shared", got)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestLogIndexCacheTransientFailureFailsOnlyLeader(t *testing.T) {
	resetIndexCacheForTest(t)

	const lookups = 10
	var props []string
	for i := range lookups {
		props = append(props, fmt.Sprintf(`{"id":"idx-%d","name":"logs_%d"}`, i, i))
	}
	body := `{"properties":[` + strings.Join(props, ",") + `]}`
	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				// Hold the first fetch open so the other lookups join it.
				time.Sleep(100 * time.Millisecond)
				return jsonResponse(r, http.StatusTooManyRequests, `{"error":"rate limited"}`), nil
			}
			return jsonResponse(r, http.StatusOK, body), nil
		}),
	}
	cfg := testLogIndexConfig("https://transient-shared.invalid")

	var failed atomic.Int32
	var wg sync.WaitGroup
	for i := range lookups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := ResolveDashboardParam(context.Background(), client, cfg, fmt.Sprintf("physical_index:logs_%d", i))
			if err != nil {
				failed.Add(1)
				return
			}
			if want := fmt.Sprintf("physical:idx-%d", i); got != want {
				t.Errorf("lookup %d got %q, want %q", i, got, want)
			}
		}()
	}
	wg.Wait()
	if failed.Load() != 1 {
		t.Fatalf("failed lookups = %d, want 1 (only the fetch that hit the rate limit)", failed.Load())
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (joined lookups refetch once, coalesced)", calls.Load())
	}
}

func TestLogIndexCacheSharedNotFoundIsNotRefetched(t *testing.T) {
	resetIndexCacheForTest(t)

	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			time.Sleep(50 * time.Millisecond)
			return jsonResponse(r, http.StatusNotFound, `{"error":"no settings"}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://shared-404.invalid")

	const lookups = 5
	var failed atomic.Int32
	var wg sync.WaitGroup
	for range lookups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments"); err != nil {
				failed.Add(1)
			}
		}()
	}
	wg.Wait()
	if failed.Load() != lookups {
		t.Fatalf("failed lookups = %d, want %d", failed.Load(), lookups)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (a retry gets the same 404)", calls.Load())
	}
}

func TestLogIndexCacheWaiterCancelDoesNotCancelLeader(t *testing.T) {
	resetIndexCacheForTest(t)

	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			close(started)
			<-release
			return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-live","name":"payments"}]}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://waiter-cancel.invalid")

	cancelCtx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	cancelErrCh := make(chan error, 1)
	liveResCh := make(chan string, 1)
	liveErrCh := make(chan error, 1)

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := ResolveDashboardParam(cancelCtx, client, cfg, "physical_index:payments")
		cancelErrCh <- err
	}()
	<-started
	go func() {
		defer wg.Done()
		got, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments")
		liveResCh <- got
		liveErrCh <- err
	}()
	cancel()
	if err := <-cancelErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter err = %v, want context.Canceled", err)
	}
	close(release)
	wg.Wait()
	if err := <-liveErrCh; err != nil {
		t.Fatalf("live waiter err = %v", err)
	}
	if got := <-liveResCh; got != "physical:idx-live" {
		t.Fatalf("live waiter got %q, want physical:idx-live", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestLogIndexCacheHungUpstreamTimesOutWaiters(t *testing.T) {
	resetIndexCacheForTest(t)
	indexFetchTimeout = 50 * time.Millisecond

	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 1 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-ok","name":"payments"}]}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://hung-upstream.invalid")

	// Waiters use uncancellable contexts, so only the shared fetch deadline
	// can release them.
	const waiters = 3
	errs := make(chan error, waiters)
	for range waiters {
		go func() {
			_, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments")
			errs <- err
		}()
	}
	for range waiters {
		select {
		case err := <-errs:
			if err == nil {
				t.Fatal("waiter on hung upstream got nil error")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("waiter still blocked after the fetch deadline")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls while hung = %d, want 1", calls.Load())
	}

	got, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments")
	if err != nil || got != "physical:idx-ok" {
		t.Fatalf("call after timeout = (%q, %v), want (physical:idx-ok, nil)", got, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls after timeout = %d, want 2 (timeout must not be cached)", calls.Load())
	}
}

func TestLogIndexCacheRefreshesNonSuccessRehydrationStatus(t *testing.T) {
	resetIndexCacheForTest(t)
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
func TestLogIndexCacheRefreshesWhenCachedListMissesIndex(t *testing.T) {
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
		{
			name:   "VerifyNamed physical",
			path:   "/logs_settings/physical_indexes",
			first:  physCached,
			second: physCached + "," + physNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				return VerifyNamed(ctx, c, cfg, "physical_index:payments")
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				return "", VerifyNamed(ctx, c, cfg, "physical_index:orders")
			},
		},
		{
			name:   "VerifyNamed rehydration",
			path:   "/logs_settings/rehydration",
			first:  rehydCached,
			second: rehydCached + "," + rehydNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				return VerifyNamed(ctx, c, cfg, "rehydration_index:sep_rehyd")
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				return "", VerifyNamed(ctx, c, cfg, "rehydration_index:oct_rehyd")
			},
		},
		{
			name:   "VerifyNamed rehydration pending in cache",
			path:   "/logs_settings/rehydration",
			first:  rehydCached + "," + strings.Replace(rehydNew, "success", "pending", 1),
			second: rehydCached + "," + rehydNew,
			warm: func(ctx context.Context, c *http.Client, cfg models.Config) error {
				return VerifyNamed(ctx, c, cfg, "rehydration_index:sep_rehyd")
			},
			lookup: func(ctx context.Context, c *http.Client, cfg models.Config) (string, error) {
				return "", VerifyNamed(ctx, c, cfg, "rehydration_index:oct_rehyd")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetIndexCacheForTest(t)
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

// Concurrent refreshes from two tenants must each reach upstream with their own
// token, and one tenant's refresh must not overwrite the other's cached list.
func TestLogIndexCacheRefreshIsTenantScoped(t *testing.T) {
	resetIndexCacheForTest(t)

	var mu sync.Mutex
	calls := make(map[string]int)
	refreshing := make(chan string, 2)
	release := make(chan struct{})
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			token := strings.TrimPrefix(r.Header.Get("X-Last9-API-Token"), "Bearer ")
			mu.Lock()
			calls[token]++
			n := calls[token]
			mu.Unlock()
			items := `{"id":"payments-` + token + `","name":"payments"}`
			if n >= 2 {
				refreshing <- token
				<-release
				items += `,{"id":"orders-` + token + `","name":"orders"}`
			}
			return jsonResponse(r, http.StatusOK, `{"properties":[`+items+`]}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://refresh-iso.invalid")
	ctxA := auth.WithRequestToken(context.Background(), "user-a")
	ctxB := auth.WithRequestToken(context.Background(), "user-b")

	for _, ctx := range []context.Context{ctxA, ctxB} {
		if _, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments"); err != nil {
			t.Fatalf("warm lookup error = %v", err)
		}
	}

	type result struct {
		got string
		err error
	}
	lookup := func(ctx context.Context) <-chan result {
		ch := make(chan result, 1)
		go func() {
			got, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:orders")
			ch <- result{got, err}
		}()
		return ch
	}
	awaitRefresh := func(want string) {
		t.Helper()
		select {
		case got := <-refreshing:
			if got != want {
				close(release)
				t.Fatalf("refresh reached upstream with token %q, want %q", got, want)
			}
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatalf("refresh for %s never reached upstream: it joined another tenant's flight", want)
		}
	}

	resA := lookup(ctxA)
	awaitRefresh("user-a")
	resB := lookup(ctxB)
	awaitRefresh("user-b")
	close(release)

	for _, tc := range []struct {
		res  <-chan result
		want string
	}{{resA, "physical:orders-user-a"}, {resB, "physical:orders-user-b"}} {
		r := <-tc.res
		if r.err != nil || r.got != tc.want {
			t.Fatalf("refreshed lookup = (%q, %v), want (%q, nil)", r.got, r.err, tc.want)
		}
	}

	got, err := ResolveDashboardParam(ctxA, client, cfg, "physical_index:orders")
	if err != nil || got != "physical:orders-user-a" {
		t.Fatalf("tenant A cache hit = (%q, %v), want (physical:orders-user-a, nil)", got, err)
	}
	if calls["user-a"] != 2 {
		t.Fatalf("tenant A upstream calls = %d, want 2 (warm + refresh)", calls["user-a"])
	}
}

// A failed refresh surfaces the upstream error and leaves the cached list in
// place, so indexes already in it keep resolving without another GET.
func TestLogIndexCacheRefreshErrorKeepsCachedList(t *testing.T) {
	resetIndexCacheForTest(t)

	var calls atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if calls.Add(1) == 2 {
				return jsonResponse(r, http.StatusInternalServerError, `{"error":"boom"}`), nil
			}
			return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-payments","name":"payments"}]}`), nil
		}),
	}
	cfg := testLogIndexConfig("https://refresh-err.invalid")
	ctx := context.Background()

	if _, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments"); err != nil {
		t.Fatalf("warm lookup error = %v", err)
	}

	_, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:orders")
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("lookup during failed refresh error = %v, want the upstream HTTP 500", err)
	}

	got, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
	if err != nil || got != "physical:idx-payments" {
		t.Fatalf("cached lookup after failed refresh = (%q, %v), want (physical:idx-payments, nil)", got, err)
	}
	if gotCalls := calls.Load(); gotCalls != 2 {
		t.Fatalf("upstream calls after cached lookup = %d, want 2 (warm + failed refresh)", gotCalls)
	}

	_, err = ResolveDashboardParam(ctx, client, cfg, "physical_index:orders")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("lookup after failed refresh error = %v, want not found", err)
	}
	if gotCalls := calls.Load(); gotCalls != 3 {
		t.Fatalf("upstream calls = %d, want 3 (the refresh error was not cached)", gotCalls)
	}
}

func TestLogIndexCacheBoundedEviction(t *testing.T) {
	resetIndexCacheForTest(t)

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return jsonResponse(r, http.StatusOK, `{"properties":[{"id":"idx-1","name":"payments"}]}`), nil
		}),
	}
	for i := range maxIndexCacheEntries + 20 {
		cfg := testLogIndexConfig("https://bounded.invalid")
		cfg.Region = fmt.Sprintf("region-%d", i)
		if _, err := ResolveDashboardParam(context.Background(), client, cfg, "physical_index:payments"); err != nil {
			t.Fatalf("region-%d: %v", i, err)
		}
	}
	defaultIndexCache.mu.Lock()
	got := len(defaultIndexCache.entries)
	defaultIndexCache.mu.Unlock()
	if got > maxIndexCacheEntries {
		t.Fatalf("cache size = %d, want <= %d", got, maxIndexCacheEntries)
	}
}

func TestVerifyNamed(t *testing.T) {
	const someUUID = "11111111-2222-3333-4444-555555555555"

	tests := []struct {
		name           string
		index          string
		endpoint       string
		statusCode     int
		response       string
		wantCalls      int32
		wantErrContain string
	}{
		{
			name:      "empty is a no-op",
			index:     "  ",
			wantCalls: 0,
		},
		{
			name:      "UUID is already verified by Resolve",
			index:     "physical_index:" + someUUID,
			wantCalls: 0,
		},
		{
			name:      "id prefix is already verified by Resolve",
			index:     "physical:custom-id",
			wantCalls: 0,
		},
		{
			name:       "existing physical index passes",
			index:      "physical_index:payments",
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"idx-1","name":"payments"}]}`,
			wantCalls:  1,
		},
		{
			name:           "missing physical index returns stable error",
			index:          "physical_index:haproxy_logs",
			endpoint:       "/logs_settings/physical_indexes",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"idx-1","name":"haproxy"}]}`,
			wantCalls:      1,
			wantErrContain: `physical index "haproxy_logs" not found in region "us-east-1"`,
		},
		{
			name:           "region 404 points at region",
			index:          "physical_index:haproxy",
			endpoint:       "/logs_settings/physical_indexes",
			statusCode:     http.StatusNotFound,
			response:       `{"error":"not found"}`,
			wantCalls:      1,
			wantErrContain: "has no physical index settings",
		},
		{
			name:       "settings 500 fails open",
			index:      "physical_index:haproxy",
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusInternalServerError,
			response:   `{"error":"boom"}`,
			wantCalls:  1,
		},
		{
			name:       "existing rehydration block passes",
			index:      "rehydration_index:archive-ok",
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"r-1","block_name":"archive-ok","status":"success"}]}`,
			wantCalls:  1,
		},
		{
			name:           "expired rehydration block returns status error",
			index:          "rehydration_index:archive-old",
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"r-2","block_name":"archive-old","status":"expired"}]}`,
			wantCalls:      1,
			wantErrContain: `rehydration index "archive-old" is not queryable (status: expired)`,
		},
		{
			name:           "missing rehydration block returns stable error",
			index:          "rehydration_index:default",
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"r-1","block_name":"archive-ok","status":"success"}]}`,
			wantCalls:      1,
			wantErrContain: `rehydration index "default" not found in region "us-east-1"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ResetCache()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != tt.endpoint {
					t.Errorf("unexpected path %s, want %s", r.URL.Path, tt.endpoint)
					http.Error(w, "unexpected path", http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer srv.Close()

			err := VerifyNamed(context.Background(), srv.Client(), testLogIndexConfig(srv.URL), tt.index)
			if calls.Load() != tt.wantCalls {
				t.Fatalf("HTTP calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
			if tt.wantErrContain == "" {
				if err != nil {
					t.Fatalf("VerifyNamed() error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErrContain) {
				t.Fatalf("VerifyNamed() error = %v, want substring %q", err, tt.wantErrContain)
			}
			if !IsStable(err) {
				t.Fatalf("VerifyNamed() error must be stable, got %v", err)
			}
		})
	}
}

func BenchmarkLogIndexResolveDashboardParam(b *testing.B) {
	var upstreamCalls atomic.Int64
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			upstreamCalls.Add(1)
			time.Sleep(20 * time.Millisecond)
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"properties":[{"id":"idx-123","name":"payments"}]}`)),
				Request:    r,
			}, nil
		}),
	}
	cfg := testLogIndexConfig(fmt.Sprintf("https://bench-%d.invalid", time.Now().UnixNano()))
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		got, err := ResolveDashboardParam(ctx, client, cfg, "physical_index:payments")
		if err != nil {
			b.Fatalf("ResolveDashboardParam() error = %v", err)
		}
		if got != "physical:idx-123" {
			b.Fatalf("ResolveDashboardParam() = %q, want %q", got, "physical:idx-123")
		}
	}
	b.ReportMetric(float64(upstreamCalls.Load())/float64(b.N), "upstream_calls/op")
}
