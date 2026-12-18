package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"

	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
)

const maxCachedToolsetServers = 8

type serverCache interface {
	serveHTTP(http.ResponseWriter, *http.Request, toolsets.Set) error
	shutdown(context.Context) error
}

type toolsetServers struct {
	build func(toolsets.Set) (*last9mcp.Last9MCPServer, error)

	mu     sync.Mutex
	cached map[string]*toolsetServer
	tick   uint64
}

// toolsetServer is one cache entry; ready closes once handler or err is set,
// so concurrent misses for a set share its build.
type toolsetServer struct {
	ready   chan struct{}
	handler http.Handler
	server  *last9mcp.Last9MCPServer
	err     error
	active  int
	used    uint64
}

func (c *toolsetServers) serveHTTP(w http.ResponseWriter, r *http.Request, allowed toolsets.Set) error {
	entry, err := c.acquire(allowed)
	if err != nil {
		return err
	}
	defer c.release(entry)
	entry.handler.ServeHTTP(w, r)
	return nil
}

func (c *toolsetServers) acquire(allowed toolsets.Set) (*toolsetServer, error) {
	key := toolSetKey(allowed)
	c.mu.Lock()
	if entry, ok := c.cached[key]; ok {
		c.mu.Unlock()
		<-entry.ready
		if entry.err != nil {
			return nil, entry.err
		}
		c.mu.Lock()
		if c.cached[key] != entry {
			c.mu.Unlock()
			return c.acquire(allowed)
		}
		entry.active++
		c.touch(entry)
		c.mu.Unlock()
		return entry, nil
	}
	entry := &toolsetServer{ready: make(chan struct{})}
	c.cached[key] = entry
	c.mu.Unlock()

	server, err := c.build(allowed)
	c.mu.Lock()
	var evicted *last9mcp.Last9MCPServer
	if err != nil {
		delete(c.cached, key)
		entry.err = err
	} else {
		entry.server = server
		entry.handler = server.NewStreamableHTTPHandler(streamableOptions())
		entry.active = 1
		c.touch(entry)
		evicted = c.evict()
	}
	c.mu.Unlock()
	close(entry.ready)
	shutdownEvicted(evicted)
	if entry.err != nil {
		return nil, entry.err
	}
	return entry, nil
}

func (c *toolsetServers) release(entry *toolsetServer) {
	c.mu.Lock()
	entry.active--
	evicted := c.evict()
	c.mu.Unlock()
	shutdownEvicted(evicted)
}

func (c *toolsetServers) touch(entry *toolsetServer) {
	c.tick++
	entry.used = c.tick
}

func (c *toolsetServers) evict() *last9mcp.Last9MCPServer {
	if len(c.cached) <= maxCachedToolsetServers {
		return nil
	}
	var oldestKey string
	var oldest *toolsetServer
	for key, entry := range c.cached {
		if entry.handler == nil || entry.active != 0 || oldest != nil && entry.used >= oldest.used {
			continue
		}
		oldestKey, oldest = key, entry
	}
	if oldest == nil {
		return nil
	}
	delete(c.cached, oldestKey)
	return oldest.server
}

func shutdownEvicted(server *last9mcp.Last9MCPServer) {
	if server == nil {
		return
	}
	if err := server.Shutdown(context.Background()); err != nil {
		log.Printf("failed to shut down evicted toolset server: %v", err)
	}
}

func (c *toolsetServers) shutdown(ctx context.Context) error {
	c.mu.Lock()
	servers := make([]*last9mcp.Last9MCPServer, 0, len(c.cached))
	for _, entry := range c.cached {
		if entry.server != nil {
			servers = append(servers, entry.server)
		}
	}
	c.mu.Unlock()
	var errs []error
	for _, server := range servers {
		errs = append(errs, server.Shutdown(ctx))
	}
	return errors.Join(errs...)
}

func toolSetKey(allowed toolsets.Set) string {
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ",")
}
