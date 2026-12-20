package main

import (
	"context"
	"net/http"
	"strings"

	"last9-mcp/internal/events"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const eventsProtocolVersion = "2026-07-28"

func supportsEventsProtocol(protocolVersion string) bool {
	return protocolVersion >= eventsProtocolVersion
}

type eventRegistration struct {
	server   *last9mcp.Last9MCPServer
	cfg      models.Config
	served   toolsets.Set
	registry *sessionRegistry
}

func registerEvents(in eventRegistration) (*events.Manager, error) {
	manager := events.NewManager(http.DefaultClient, in.cfg, in.served)
	if err := registerEventsMethods(in.server.Server, manager, in.registry, !in.cfg.ToolFilter.ReadOnly); err != nil {
		return nil, err
	}
	in.registry.addEventManager(manager)
	in.server.Server.AddReceivingMiddleware(eventsHeaderMiddleware)
	in.server.Server.AddReceivingMiddleware(eventsCapabilitiesMiddleware)
	return manager, nil
}

func registerEventsMethods(server *mcp.Server, manager *events.Manager, reg *sessionRegistry, allowMutations bool) error {
	if err := mcp.AddReceivingCustomMethod(server, "events/list", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.ListEventsParams,
	) (*events.ListEventsResult, error) {
		var cursor string
		if params != nil {
			cursor = params.Cursor
		}
		return manager.List(ctx, cursor)
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(server, "events/poll", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.PollEventsParams,
	) (*events.PollEventsResult, error) {
		if params == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing params"}
		}
		return manager.Poll(ctx, params)
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(server, "events/stream", func(
		ctx context.Context, ss *mcp.ServerSession, params *events.StreamEventsParams,
	) (*events.StreamEventsResult, error) {
		if params == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing params"}
		}
		ctx, cancel := stopWithRequest(ctx)
		defer cancel()
		sessionID := ""
		if ss != nil {
			sessionID = ss.ID()
		}
		return events.RunStream(ctx, manager, params, sessionNotificationSender{reg: reg, sessionID: sessionID})
	}); err != nil {
		return err
	}

	if !allowMutations {
		return nil
	}

	if err := mcp.AddReceivingCustomMethod(server, "events/subscribe", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.SubscribeEventsParams,
	) (*events.SubscribeEventsResult, error) {
		if params == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing params"}
		}
		return manager.Subscribe(ctx, params)
	}); err != nil {
		return err
	}

	return mcp.AddReceivingCustomMethod(server, "events/unsubscribe", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.UnsubscribeEventsParams,
	) (*events.UnsubscribeEventsResult, error) {
		return manager.Unsubscribe(ctx, params)
	})
}

func eventsHeaderMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		extra := req.GetExtra()
		if extra != nil && extra.Header != nil {
			if header := strings.TrimSpace(extra.Header.Get(events.EventNameHeader)); header != "" {
				var target string
				if mcp.HasParams(req) {
					switch p := req.GetParams().(type) {
					case *events.PollEventsParams:
						target = p.Name
					case *events.StreamEventsParams:
						target = p.Name
					case *events.SubscribeEventsParams:
						target = p.Name
					}
				}
				if target != "" && header != strings.TrimSpace(target) {
					return nil, events.NewEventsError(events.CodeInvalidParams, "Mcp-Name header does not match params.name")
				}
			}
		}
		return next(ctx, method, req)
	}
}

func eventsCapabilitiesMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		protocolVersion := ""
		if versioned, ok := req.(interface{ ProtocolVersion() string }); ok {
			protocolVersion = versioned.ProtocolVersion()
		}
		if strings.HasPrefix(method, "events/") && !supportsEventsProtocol(protocolVersion) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "method not found"}
		}
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		var capabilities *mcp.ServerCapabilities
		if r, ok := result.(*mcp.DiscoverResult); ok && supportsEventsProtocol(protocolVersion) {
			capabilities = r.Capabilities
		}
		if capabilities != nil {
			capabilities.AddExtension(events.ExtensionID, map[string]any{
				"listChanged": false,
			})
		}
		return result, nil
	}
}
