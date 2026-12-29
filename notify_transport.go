package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"last9-mcp/internal/events"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sessionRegistry tracks active transport connections so custom server handlers
// (such as events/stream) can push JSON-RPC notifications on stdio or in-memory sessions.
type sessionRegistry struct {
	mu              sync.RWMutex
	conns           map[string]mcp.Connection
	fallback        mcp.Connection
	eventManagers   []*events.Manager
	recoveryManager *events.Manager
}

func (r *sessionRegistry) addEventManager(manager *events.Manager) {
	if r == nil || manager == nil {
		return
	}
	r.mu.Lock()
	r.eventManagers = append(r.eventManagers, manager)
	r.mu.Unlock()
}

func (r *sessionRegistry) startWebhookDispatcher() {
	if r == nil {
		return
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.recoveryManager != nil {
		r.recoveryManager.StartWebhookDispatcher()
	}
}

func (r *sessionRegistry) closeEventManagers() {
	if r == nil {
		return
	}
	r.mu.Lock()
	managers := r.eventManagers
	r.eventManagers = nil
	recovery := r.recoveryManager
	r.recoveryManager = nil
	r.mu.Unlock()
	for _, manager := range managers {
		manager.Close()
	}
	if recovery != nil {
		recovery.Close()
	}
}

func newSessionRegistry() *sessionRegistry {
	return &sessionRegistry{conns: map[string]mcp.Connection{}}
}

func newSessionRegistryForEvents(recovery *events.Manager) *sessionRegistry {
	return &sessionRegistry{conns: map[string]mcp.Connection{}, recoveryManager: recovery}
}

func (r *sessionRegistry) register(conn mcp.Connection) {
	if r == nil || conn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if id := conn.SessionID(); id != "" {
		r.conns[id] = conn
	}
	r.fallback = conn
}

func (r *sessionRegistry) unregister(conn mcp.Connection) {
	if r == nil || conn == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if id := conn.SessionID(); id != "" {
		if existing, ok := r.conns[id]; ok && existing == conn {
			delete(r.conns, id)
		}
	}
	if r.fallback == conn {
		r.fallback = nil
	}
}

func (r *sessionRegistry) connectionFor(sessionID string) mcp.Connection {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if sessionID != "" {
		if conn, ok := r.conns[sessionID]; ok {
			return conn
		}
	}
	return r.fallback
}

type notifyTransport struct {
	inner mcp.Transport
	reg   *sessionRegistry
}

func wrapNotifyTransport(inner mcp.Transport, reg *sessionRegistry) mcp.Transport {
	if inner == nil || reg == nil {
		return inner
	}
	return &notifyTransport{inner: inner, reg: reg}
}

func (t *notifyTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	wrapped := &notifyConnection{inner: conn, reg: t.reg}
	t.reg.register(wrapped)
	return wrapped, nil
}

type notifyConnection struct {
	inner mcp.Connection
	reg   *sessionRegistry
}

func (c *notifyConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	return c.inner.Read(ctx)
}

func (c *notifyConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	return c.inner.Write(ctx, msg)
}

func (c *notifyConnection) Close() error {
	c.reg.unregister(c)
	return c.inner.Close()
}

func (c *notifyConnection) SessionID() string {
	return c.inner.SessionID()
}

type sessionNotificationSender struct {
	reg       *sessionRegistry
	sessionID string
}

func (s sessionNotificationSender) SendNotification(ctx context.Context, method string, params any) error {
	conn := s.reg.connectionFor(s.sessionID)
	if conn == nil {
		return errors.New("no active session connection for event notification")
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return conn.Write(ctx, &jsonrpc.Request{
		Method: method,
		Params: raw,
	})
}
