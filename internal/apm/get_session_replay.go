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
	SessionID   string `json:"session_id,omitempty" jsonschema:"Omit to list recordings"`
	Cursor      string `json:"cursor,omitempty" jsonschema:"next_cursor"`
	Application string `json:"application" jsonschema:"(Required) App"`
	Environment string `json:"environment" jsonschema:"(Required) Environment"`
	From        int64  `json:"from" jsonschema:"(Required) Inclusive Unix seconds"`
	To          int64  `json:"to" jsonschema:"(Required) Exclusive Unix seconds"`
	StreamID    string `json:"stream_id,omitempty" jsonschema:"For timestamped link"`
	OffsetMS    int64  `json:"offset_ms,omitempty" jsonschema:"Milliseconds since recording start (default 0)"`
}

func NewGetSessionReplayHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetSessionReplayArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetSessionReplayArgs) (*mcp.CallToolResult, any, error) {
		if args.OffsetMS < 0 || (args.OffsetMS != 0 && args.StreamID == "") {
			return nil, nil, errors.New("a nonnegative offset requires a recording ID")
		}
		scope := replay.Scope{SessionID: args.SessionID, Application: args.Application, Environment: args.Environment, From: args.From, To: args.To}
		api := last9api.NewClient(client, cfg)
		if args.SessionID == "" && args.StreamID == "" {
			page, err := replay.ListRecordings(ctx, api, scope, args.Cursor)
			if err != nil {
				return nil, nil, err
			}
			result, err := replayResult(page)
			return result, nil, err
		}
		if args.Cursor != "" {
			return nil, nil, errors.New("cursor is only for listing recordings")
		}
		data, err := replay.Read(ctx, api, scope)
		if err != nil {
			return nil, nil, err
		}
		result, err := replayResult(data)
		if err != nil {
			return nil, nil, err
		}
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

func replayResult(metadata any) (*mcp.CallToolResult, error) {
	payload, err := json.Marshal(metadata)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}}, nil
}

func (a GetSessionReplayArgs) replay() deeplink.SessionReplay {
	return deeplink.SessionReplay{SessionID: a.SessionID, Application: a.Application, Environment: a.Environment, StreamID: a.StreamID, From: a.From, To: a.To, OffsetMS: a.OffsetMS}
}
