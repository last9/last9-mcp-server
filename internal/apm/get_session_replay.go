package apm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/replay"
	"last9-mcp/internal/models"
)

type GetSessionReplayArgs struct {
	SessionID   string `json:"session_id" jsonschema:"(Required) Browser session ID"`
	Application string `json:"application" jsonschema:"(Required) Exact application"`
	Environment string `json:"environment" jsonschema:"(Required) Exact environment"`
	From        int64  `json:"from" jsonschema:"(Required) Inclusive Unix seconds"`
	To          int64  `json:"to" jsonschema:"(Required) Exclusive Unix seconds"`
	StreamID    string `json:"stream_id,omitempty" jsonschema:"Recording ID returned by this tool"`
	OffsetMS    int64  `json:"offset_ms,omitempty" jsonschema:"Milliseconds from the selected recording start"`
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
				result.Meta = deeplink.ToMeta(args.link(cfg))
				return result, nil, nil
			}
		}
		return nil, nil, errors.New("recording or offset outside returned bounds")
	}
}

func (a GetSessionReplayArgs) link(cfg models.Config) string {
	q := url.Values{"rumTab": {"sessions"}, "platform": {"web"}, "application": {a.Application}, "environment": {a.Environment}, "sessionId": {a.SessionID}, "replayStream": {a.StreamID}, "replayOffset": {strconv.FormatInt(a.OffsetMS, 10)}, "from": {strconv.FormatInt(a.From, 10)}, "to": {strconv.FormatInt(a.To, 10)}}
	if cfg.ClusterID != "" {
		q.Set("cluster", cfg.ClusterID)
	}
	return "/v2/organizations/" + url.PathEscape(cfg.OrgSlug) + "/rum?" + q.Encode()
}
