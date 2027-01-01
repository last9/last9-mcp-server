package main

import (
	"context"
	"fmt"
	"strings"

	"last9-mcp/internal/auth"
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

// eventsProtocolRequiredError tells a pre-2026-07-28 client which header to send.
// It is not -32601 because go-sdk replaces that code's message, dropping the hint.
func eventsProtocolRequiredError(method string) *jsonrpc.Error {
	return events.NewEventsError(
		events.CodeUnsupported,
		fmt.Sprintf("method %q requires Mcp-Protocol-Version: %s", method, eventsProtocolVersion),
		map[string]string{
			"header":                  "Mcp-Protocol-Version",
			"requiredProtocolVersion": eventsProtocolVersion,
		},
	)
}

type eventRegistration struct {
	server   *last9mcp.Last9MCPServer
	cfg      models.Config
	served   toolsets.Set
	registry *sessionRegistry
}

func registerEvents(in eventRegistration) (*events.Manager, error) {
	manager := events.NewManager(auth.GetHTTPClient(), in.cfg, in.served)
	methods := eventMethodRegistration{
		server:         in.server.Server,
		manager:        manager,
		registry:       in.registry,
		allowMutations: !in.cfg.ToolFilter.ReadOnly,
	}
	if err := registerEventsMethods(methods); err != nil {
		return nil, err
	}
	in.registry.addEventManager(manager)
	in.server.Server.AddReceivingMiddleware(eventsHeaderMiddleware)
	in.server.Server.AddReceivingMiddleware(eventsCapabilitiesMiddleware)
	return manager, nil
}

type eventMethodRegistration struct {
	server         *mcp.Server
	manager        *events.Manager
	registry       *sessionRegistry
	allowMutations bool
}

func registerEventsMethods(in eventMethodRegistration) error {
	if err := mcp.AddReceivingCustomMethod(in.server, "events/list", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.ListEventsParams,
	) (*events.ListEventsResult, error) {
		var cursor string
		if params != nil {
			cursor = params.Cursor
		}
		return in.manager.List(ctx, cursor)
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(in.server, "events/subscriptions/list", func(
		ctx context.Context, _ *mcp.ServerSession, _ *events.ListSubscriptionsParams,
	) (*events.ListSubscriptionsResult, error) {
		return in.manager.ListSubscriptions(ctx)
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(in.server, "events/poll", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.PollEventsParams,
	) (*events.PollEventsResult, error) {
		if params == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing params"}
		}
		return in.manager.PollBounded(ctx, params)
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(in.server, "events/stream", func(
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
		return events.RunStream(ctx, in.manager, params, sessionNotificationSender{reg: in.registry, sessionID: sessionID})
	}); err != nil {
		return err
	}

	if err := mcp.AddReceivingCustomMethod(in.server, "events/subscribe", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.SubscribeEventsParams,
	) (*events.SubscribeEventsResult, error) {
		if !in.allowMutations {
			return nil, events.WebhookReadOnlyError()
		}
		if params == nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing params"}
		}
		res, err := in.manager.Subscribe(ctx, params)
		if err != nil {
			return nil, err
		}
		in.registry.startWebhookDispatcher()
		return res, nil
	}); err != nil {
		return err
	}

	if in.allowMutations {
		if err := mcp.AddReceivingCustomMethod(in.server, "events/test", func(
			ctx context.Context, _ *mcp.ServerSession, params *events.TestEventParams,
		) (*events.TestEventResult, error) {
			return in.manager.TestSubscription(ctx, params)
		}); err != nil {
			return err
		}
	}

	return mcp.AddReceivingCustomMethod(in.server, "events/unsubscribe", func(
		ctx context.Context, _ *mcp.ServerSession, params *events.UnsubscribeEventsParams,
	) (*events.UnsubscribeEventsResult, error) {
		if !in.allowMutations {
			return nil, events.WebhookReadOnlyError()
		}
		return in.manager.Unsubscribe(ctx, params)
	})
}

func eventsHeaderMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "events/stream" && req.GetID().IsValid() && mcp.HasParams(req) {
			if params, ok := req.GetParams().(*events.StreamEventsParams); ok && params != nil && params.SubscriptionID == nil {
				params.SubscriptionID = req.GetID().Raw()
			}
		}
		extra := req.GetExtra()
		if extra != nil && extra.Header != nil {
			if header := extra.Header.Get(events.EventNameHeader); strings.TrimSpace(header) != "" {
				var target string
				if mcp.HasParams(req) {
					switch p := req.GetParams().(type) {
					case *events.PollEventsParams:
						target = p.Name
					case *events.StreamEventsParams:
						target = p.Name
					case *events.SubscribeEventsParams:
						target = p.Name
					case *events.UnsubscribeEventsParams:
						target = p.Name
					}
				}
				if errMsg := validateMcpNameHeader(header, target); errMsg != "" {
					return nil, events.NewEventsError(events.CodeHeaderMismatch, errMsg)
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
			return nil, eventsProtocolRequiredError(method)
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
