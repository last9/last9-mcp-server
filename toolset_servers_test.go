package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
)

func TestToolsetServersBoundCachedSets(t *testing.T) {
	const maxCached = maxCachedToolsetServers
	c, b := newBlockingCache(t)
	b.gate = ""
	sets := make([]toolsets.Set, maxCached+1)
	for i := range sets {
		sets[i] = toolsets.Set{fmt.Sprintf("tool_%d", i): {}}
		handlerWithin(t, c, sets[i])
	}
	if len(c.cached) != maxCached {
		t.Fatalf("cache holds %d servers, want at most %d", len(c.cached), maxCached)
	}
	handlerWithin(t, c, sets[0])
	if n := b.count(sets[0]); n != 2 {
		t.Fatalf("built evicted set %d times, want 2", n)
	}
}

func TestToolsetServersPinActiveEntryAndShutdownEviction(t *testing.T) {
	c, b := newBlockingCache(t)
	b.gate = ""
	activeSet := toolsets.Set{"active": {}}
	idleSets := make([]toolsets.Set, maxCachedToolsetServers-1)
	handlerWithin(t, c, activeSet)
	for i := range idleSets {
		idleSets[i] = toolsets.Set{fmt.Sprintf("idle_%d", i): {}}
		handlerWithin(t, c, idleSets[i])
	}

	requestStarted := make(chan struct{})
	releaseRequest := make(chan struct{})
	var activeShutdowns atomic.Int32
	var idleShutdowns atomic.Int32
	c.mu.Lock()
	c.cached[toolSetKey(activeSet)].handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(requestStarted)
		<-releaseRequest
	})
	c.cached[toolSetKey(activeSet)].shutdown = func(context.Context) error {
		activeShutdowns.Add(1)
		return nil
	}
	for _, idleSet := range idleSets {
		c.cached[toolSetKey(idleSet)].shutdown = func(context.Context) error {
			idleShutdowns.Add(1)
			return nil
		}
	}
	c.mu.Unlock()

	activeDone := make(chan error, 1)
	go func() {
		activeDone <- c.serveHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), activeSet)
	}()
	<-requestStarted
	for _, idleSet := range idleSets {
		handlerWithin(t, c, idleSet)
	}
	handlerWithin(t, c, toolsets.Set{"ninth": {}})

	c.mu.Lock()
	_, activeCached := c.cached[toolSetKey(activeSet)]
	c.mu.Unlock()
	if !activeCached {
		t.Fatal("active least-recently-used server was evicted")
	}
	if got := activeShutdowns.Load(); got != 0 {
		t.Fatalf("active server shut down %d times before request completed", got)
	}
	close(releaseRequest)
	if err := <-activeDone; err != nil {
		t.Fatal(err)
	}
	if got := idleShutdowns.Load(); got != 1 {
		t.Fatalf("idle server shut down %d times, want 1", got)
	}
}

// blockingBuilds builds a bare server per set; a build for gate's tool waits
// until release is closed, after signalling started.
type blockingBuilds struct {
	gate     string
	started  chan struct{}
	release  chan struct{}
	opened   sync.Once
	failNext atomic.Bool
	builds   sync.Map // tool set key -> *atomic.Int32
}

func (b *blockingBuilds) build(allowed toolsets.Set) (*last9mcp.Last9MCPServer, error) {
	n, _ := b.builds.LoadOrStore(toolSetKey(allowed), &atomic.Int32{})
	n.(*atomic.Int32).Add(1)
	if _, ok := allowed[b.gate]; ok {
		b.started <- struct{}{}
		<-b.release
	}
	if b.failNext.Swap(false) {
		return nil, errors.New("build failed")
	}
	return last9mcp.NewServerWithOptions("test", "0", last9mcp.WithSkipProviderInit())
}

func (b *blockingBuilds) open() { b.opened.Do(func() { close(b.release) }) }

func (b *blockingBuilds) count(allowed toolsets.Set) int32 {
	n, ok := b.builds.Load(toolSetKey(allowed))
	if !ok {
		return 0
	}
	return n.(*atomic.Int32).Load()
}

func newBlockingCache(t *testing.T) (*toolsetServers, *blockingBuilds) {
	t.Helper()
	b := &blockingBuilds{gate: "get_logs", started: make(chan struct{}, 8), release: make(chan struct{})}
	c := &toolsetServers{build: b.build, cached: map[string]*toolsetServer{}}
	t.Cleanup(func() {
		b.open()
		_ = c.shutdown(context.Background())
	})
	return c, b
}

func handlerWithin(t *testing.T, c *toolsetServers, allowed toolsets.Set) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- c.serveHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), allowed)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("handler(%v) blocked behind another set's build", allowed)
	}
}

func TestToolsetServersBuildOutsideTheLock(t *testing.T) {
	c, b := newBlockingCache(t)
	logs := toolsets.Set{"get_logs": {}}
	traces := toolsets.Set{"get_traces": {}}
	metrics := toolsets.Set{"prometheus_range_query": {}}
	handlerWithin(t, c, traces)

	slow := make(chan error, 1)
	go func() {
		slow <- c.serveHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), logs)
	}()
	<-b.started

	handlerWithin(t, c, traces)
	handlerWithin(t, c, metrics)
	b.open()
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
}

func TestToolsetServersBuildEachSetOnce(t *testing.T) {
	c, b := newBlockingCache(t)
	logs := toolsets.Set{"get_logs": {}}
	done := make(chan error, 2)
	for range 2 {
		go func() {
			done <- c.serveHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), logs)
		}()
	}
	<-b.started
	time.Sleep(50 * time.Millisecond)
	b.open()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if n := b.count(logs); n != 1 {
		t.Fatalf("built logs %d times, want 1", n)
	}
}

func TestToolsetServersRetryAFailedBuild(t *testing.T) {
	c, b := newBlockingCache(t)
	traces := toolsets.Set{"get_traces": {}}
	b.failNext.Store(true)
	if err := c.serveHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), traces); err == nil {
		t.Fatal("want the build error")
	}
	handlerWithin(t, c, traces)
	if n := b.count(traces); n != 2 {
		t.Fatalf("built traces %d times, want a retry after the failure", n)
	}
}
