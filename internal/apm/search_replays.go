package apm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/last9api/replay"
	"last9-mcp/internal/models"
)

type SearchReplayStepArgs struct {
	Kind        string `json:"kind" jsonschema:"(Required) click, navigation, error, or request"`
	Target      string `json:"target,omitempty" jsonschema:"Click target; literal, optional trailing *"`
	Route       string `json:"route,omitempty" jsonschema:"Route or request path; literal, optional trailing *"`
	Method      string `json:"method,omitempty" jsonschema:"HTTP method"`
	StatusClass string `json:"status_class,omitempty" jsonschema:"HTTP status class e.g. 5xx"`
	ErrorClass  string `json:"error_class,omitempty" jsonschema:"Error class name; literal, optional trailing *"`
	WithinMS    *int64 `json:"within_ms,omitempty" jsonschema:"Max ms after previous step (not on step 1)"`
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
	// LimitReducedTo is the page size the handler shrank the request to so the
	// rendered result fits searchReplaysResultBytes.
	LimitReducedTo int `json:"limit_reduced_to,omitempty"`
}

// searchReplaysResultBytes caps the rendered result. Every matched step expands
// into a full replay link, so a valid upstream page can render several times
// larger than the upstream response limit.
const searchReplaysResultBytes = 256 << 10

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
		api := last9api.NewClient(client, cfg)
		builder := deeplink.NewBuilderForConfig(cfg)
		reducedTo := 0
		for {
			page, err := replay.SearchJourneys(ctx, api, in)
			if err != nil {
				return nil, nil, err
			}
			out := formatJourneySearchOutput(builder, args, page)
			out.LimitReducedTo = reducedTo
			payload, err := json.Marshal(out)
			if err != nil {
				return nil, nil, err
			}
			if len(payload) <= searchReplaysResultBytes {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(payload)}}}, nil, nil
			}
			kept, err := sessionsWithinBytes(out, searchReplaysResultBytes)
			if err != nil {
				return nil, nil, err
			}
			// The cursor is opaque, so dropping sessions from this page would
			// skip them. Refetch a page of only the sessions that fit instead:
			// its next_cursor resumes right after the last one returned.
			in.Limit, reducedTo = kept, kept
		}
	}
}

// sessionsWithinBytes returns how many leading sessions of out fit in limit
// bytes once rendered, counting the envelope and separators.
func sessionsWithinBytes(out searchReplaysOutput, limit int) (int, error) {
	envelope := out
	envelope.Sessions = []searchReplaySession{}
	envelope.LimitReducedTo = replay.MaxJourneyLimit
	raw, err := json.Marshal(envelope)
	if err != nil {
		return 0, err
	}
	size := len(raw)
	for i, session := range out.Sessions {
		raw, err := json.Marshal(session)
		if err != nil {
			return 0, err
		}
		size += len(raw) + 1
		if size > limit {
			if i == 0 {
				return 0, fmt.Errorf("a matching session renders larger than %d bytes; narrow the journey or use shorter application and environment names", limit)
			}
			return i, nil
		}
	}
	return len(out.Sessions), nil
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
