package apm

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/replay"
	"last9-mcp/internal/models"
)

type SearchReplayStepArgs struct {
	Kind        string `json:"kind" jsonschema:"(Required) click, navigation, error, or request"`
	Target      string `json:"target,omitempty" jsonschema:"Click target (max 128 bytes; no unanchored regex)"`
	Route       string `json:"route,omitempty" jsonschema:"Route or request path (max 128 bytes; no unanchored regex)"`
	Method      string `json:"method,omitempty" jsonschema:"HTTP method (max 128 bytes)"`
	StatusClass string `json:"status_class,omitempty" jsonschema:"HTTP status class e.g. 5xx (max 128 bytes)"`
	ErrorClass  string `json:"error_class,omitempty" jsonschema:"Error class name (max 128 bytes; no unanchored regex)"`
	WithinMS    int64  `json:"within_ms,omitempty" jsonschema:"Max ms after previous step; default=0"`
}

type SearchReplaysArgs struct {
	Application string                 `json:"application" jsonschema:"(Required) Application name"`
	Environment string                 `json:"environment" jsonschema:"(Required) Environment name"`
	From        int64                  `json:"from" jsonschema:"(Required) Window start, Unix seconds"`
	To          int64                  `json:"to" jsonschema:"(Required) Exclusive window end, Unix seconds (max 30 days)"`
	Steps       []SearchReplayStepArgs `json:"steps" jsonschema:"(Required) 1-5 ordered journey steps"`
	Limit       int                    `json:"limit,omitempty" jsonschema:"Max sessions per page (default 50, max 200)"`
	Cursor      string                 `json:"cursor,omitempty" jsonschema:"Opaque next_cursor from previous page"`
}

type searchReplayMatchedStep struct {
	Kind        string `json:"kind"`
	StreamID    string `json:"stream_id"`
	TimestampMS int64  `json:"timestamp_ms"`
	OffsetMS    int64  `json:"offset_ms"`
	URL         string `json:"url"`
}

type searchReplaySession struct {
	SessionID      string                    `json:"session_id"`
	LastActivityMS int64                     `json:"last_activity_ms"`
	DurationMS     int64                     `json:"duration_ms"`
	MatchedSteps   []searchReplayMatchedStep `json:"matched_steps"`
	URL            string                    `json:"url"`
}

type searchReplaysOutput struct {
	Sessions   []searchReplaySession `json:"sessions"`
	NextCursor string                `json:"next_cursor"`
	Truncated  bool                  `json:"truncated"`
}

func NewSearchReplaysHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, SearchReplaysArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SearchReplaysArgs) (*mcp.CallToolResult, any, error) {
		steps := make([]replay.JourneyStep, len(args.Steps))
		for i, step := range args.Steps {
			steps[i] = replay.JourneyStep{
				Kind:        step.Kind,
				Target:      step.Target,
				Route:       step.Route,
				Method:      step.Method,
				StatusClass: step.StatusClass,
				ErrorClass:  step.ErrorClass,
				WithinMS:    step.WithinMS,
			}
		}
		in := replay.JourneySearchInput{
			Scope: replay.Scope{
				Application: args.Application,
				Environment: args.Environment,
				From:        args.From,
				To:          args.To,
			},
			Steps:  steps,
			Limit:  args.Limit,
			Cursor: args.Cursor,
		}
		page, err := replay.SearchJourneys(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			return nil, nil, err
		}
		builder := deeplink.NewBuilderForConfig(cfg)
		out := formatJourneySearchOutput(builder, args, page)
		result, err := replayResult(out)
		return result, nil, err
	}
}

func formatJourneySearchOutput(builder *deeplink.Builder, args SearchReplaysArgs, page replay.JourneySearchResponse) searchReplaysOutput {
	sessions := make([]searchReplaySession, len(page.Sessions))
	for i, row := range page.Sessions {
		matched := make([]searchReplayMatchedStep, len(row.MatchedSteps))
		for j, step := range row.MatchedSteps {
			matched[j] = searchReplayMatchedStep{
				Kind:        step.Kind,
				StreamID:    step.StreamID,
				TimestampMS: step.TimestampMS,
				OffsetMS:    step.OffsetMS,
				URL: builder.BuildSessionReplayLink(deeplink.SessionReplay{
					SessionID:   row.ID,
					Application: args.Application,
					Environment: args.Environment,
					StreamID:    step.StreamID,
					From:        args.From,
					To:          args.To,
					OffsetMS:    step.OffsetMS,
				}),
			}
		}
		sessions[i] = searchReplaySession{
			SessionID:      row.ID,
			LastActivityMS: row.Last,
			DurationMS:     *row.Duration,
			MatchedSteps:   matched,
			URL:            matched[0].URL,
		}
	}
	return searchReplaysOutput{
		Sessions:   sessions,
		NextCursor: *page.Next,
		Truncated:  *page.Truncated,
	}
}
