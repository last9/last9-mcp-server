package apm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/replay"
	"last9-mcp/internal/models"
)

type GetSessionReplayArgs struct {
	SessionID   string `json:"session_id" jsonschema:"(Required) Browser session"`
	Application string `json:"application" jsonschema:"(Required) App"`
	Environment string `json:"environment" jsonschema:"(Required) Environment"`
	From        int64  `json:"from" jsonschema:"(Required) Inclusive Unix seconds"`
	To          int64  `json:"to" jsonschema:"(Required) Exclusive Unix seconds"`
	StreamID    string `json:"stream_id,omitempty" jsonschema:"Recording ID"`
	OffsetMS    int64  `json:"offset_ms,omitempty" jsonschema:"Milliseconds since recording start (default 0)"`
}

func NewGetSessionReplayHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetSessionReplayArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetSessionReplayArgs) (*mcp.CallToolResult, any, error) {
		if args.OffsetMS < 0 || (args.OffsetMS != 0 && args.StreamID == "") {
			return nil, nil, errors.New("a nonnegative offset requires a recording ID")
		}
		scope := replay.Scope{SessionID: args.SessionID, Application: args.Application, Environment: args.Environment, From: args.From, To: args.To}
		data, err := replay.Read(ctx, last9api.NewClient(client, cfg), scope)
		if err != nil {
			return nil, nil, err
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return nil, nil, err
		}
		result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}}
		if data.Status != "available" || args.StreamID == "" {
			return result, nil, nil
		}
		for _, stream := range data.Streams {
			if stream.ID == args.StreamID && args.OffsetMS <= stream.Last-stream.First {
				result.Meta = deeplink.ToMeta(deeplink.NewBuilderForConfig(cfg).BuildSessionReplayLink(args.replay()))
				return result, nil, nil
			}
		}
		return nil, nil, errors.New("recording or offset outside returned bounds")
	}
}

func (a GetSessionReplayArgs) replay() deeplink.SessionReplay {
	return deeplink.SessionReplay{SessionID: a.SessionID, Application: a.Application, Environment: a.Environment, StreamID: a.StreamID, From: a.From, To: a.To, OffsetMS: a.OffsetMS}
}
