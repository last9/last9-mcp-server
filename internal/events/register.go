package events

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listParams struct{ mcp.ParamsBase }
type listResult struct {
	mcp.ResultBase
	ListResult
}
type pollParams struct {
	mcp.ParamsBase
	PollParams
}
type pollResult struct {
	mcp.ResultBase
	PollResult
}

func Register(server *mcp.Server, service *Service, available Availability) error {
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if err == nil {
				switch initialized := result.(type) {
				case *mcp.InitializeResult:
					initialized.Capabilities.AddExtension(Extension, map[string]any{"listChanged": false})
				case *mcp.DiscoverResult:
					initialized.Capabilities.AddExtension(Extension, map[string]any{"listChanged": false})
				}
			}
			return result, err
		}
	})
	if err := mcp.AddReceivingCustomMethod(server, "events/list", func(context.Context, *mcp.ServerSession, *listParams) (*listResult, error) {
		return &listResult{ListResult: service.List(available)}, nil
	}); err != nil {
		return err
	}
	return mcp.AddReceivingCustomMethod(server, "events/poll", func(ctx context.Context, _ *mcp.ServerSession, params *pollParams) (*pollResult, error) {
		if !eventAvailable(params.Name, available) {
			return nil, &jsonrpc.Error{Code: -32023, Message: "event type not found", Data: json.RawMessage(`{"kind":"event"}`)}
		}
		if err := validateArguments(params.Name, params.Arguments); err != nil {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
		}
		result, err := service.Poll(ctx, params.PollParams)
		return &pollResult{PollResult: result}, err
	})
}

func eventAvailable(name string, available Availability) bool {
	return name == AlertStateChanged && available.Alerts || name == ChangeEventCreated && available.Metrics || name == ExceptionNewFingerprint && available.Logs
}

func validateArguments(name string, arguments map[string]any) error {
	allowed := map[string]bool{}
	switch name {
	case AlertStateChanged:
		allowed = map[string]bool{"alert_group_id": true, "rule_id": true, "state": true}
	case ChangeEventCreated:
		allowed = map[string]bool{"service_name": true, "env": true, "event_name": true}
	case ExceptionNewFingerprint:
		allowed = map[string]bool{"service_name": true, "env": true}
	}
	for key, value := range arguments {
		if !allowed[key] {
			return fmt.Errorf("unknown subscription argument %q", key)
		}
		if _, ok := value.(string); !ok {
			return fmt.Errorf("subscription argument %q must be a string", key)
		}
	}
	return nil
}
