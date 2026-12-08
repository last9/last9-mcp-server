package logs

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// GetLogPatternsArgs is the input of the get_log_patterns tool.
type GetLogPatternsArgs struct {
	LogPatternScopeArgs
	TopN         int    `json:"top_n,omitempty" jsonschema:"Patterns returned by count before the rest fold into other (default: 20, maximum: 100)"`
	MessageField string `json:"message_field,omitempty" jsonschema:"Attribute used as message text, e.g. attributes['message']; empty values fall back to Body"`
	Region       string `json:"region,omitempty" jsonschema:"Region override; defaults to configured region."`
}

// GetLogPatternsResponse is the output of the get_log_patterns tool.
type GetLogPatternsResponse struct {
	Service          string              `json:"service"`
	Env              string              `json:"env,omitempty"`
	Window           LogPatternWindow    `json:"window"`
	TotalPatterns    int                 `json:"total_patterns"`
	Patterns         []LogPatternSummary `json:"patterns"`
	Other            *LogPatternOther    `json:"other,omitempty"`
	MessageFieldHint string              `json:"message_field_hint,omitempty"`
}

// LogPatternSummary is one template and its footprint in the sample.
type LogPatternSummary struct {
	Template string `json:"template"`
	LogPatternStats
	Sample string `json:"sample"`
}

// LogPatternOther totals the patterns that fell below top_n.
type LogPatternOther struct {
	Patterns int `json:"patterns"`
	Count    int `json:"count"`
}

// NewGetLogPatternsHandler creates the handler for the get_log_patterns tool.
func NewGetLogPatternsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetLogPatternsArgs) (*mcp.CallToolResult, GetLogPatternsResponse, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetLogPatternsArgs) (*mcp.CallToolResult, GetLogPatternsResponse, error) {
		requestCfg := cfg
		if region := strings.TrimSpace(args.Region); region != "" {
			requestCfg.Region = region
		}
		scope, err := newLogPatternScope(args.LogPatternScopeArgs, args.MessageField)
		if err != nil {
			return nil, GetLogPatternsResponse{}, err
		}
		topN, err := boundedPatternLimit("top_n", args.TopN, defaultPatternTopN, maxPatternTopN)
		if err != nil {
			return nil, GetLogPatternsResponse{}, err
		}
		start, end, err := args.timeRange()
		if err != nil {
			return nil, GetLogPatternsResponse{}, err
		}

		linkCtx, cancelLink := context.WithCancel(ctx)
		defer cancelLink()
		endLink := utils.StartToolPhase(linkCtx, "get_log_patterns", "deep_link")
		metaCh := make(chan mcp.Meta, 1)
		go func() {
			metaCh <- serviceLogsDeepLink(linkCtx, client, requestCfg, scope.search(start, end))
		}()

		endSample := utils.StartToolPhase(ctx, "get_log_patterns", "sample")
		var lines []LogEntry
		var window LogPatternWindow
		if end.Sub(start) > time.Hour {
			lines, window, err = scope.sampleChunks(ctx, client, requestCfg, start, end)
		} else {
			lines, window, err = scope.sample(ctx, client, requestCfg, start, end)
		}
		endSample(err)
		if err != nil {
			cancelLink()
			<-metaCh
			if scanResult := scanErrorResult(err, logPatternsScanSteps, requestCfg.Region); scanResult != nil {
				return scanResult, GetLogPatternsResponse{}, nil
			}
			return nil, GetLogPatternsResponse{}, err
		}
		endMine := utils.StartToolPhase(ctx, "get_log_patterns", "mine")
		patterns, err := mineLogPatterns(lines)
		endMine(err)
		if err != nil {
			return nil, GetLogPatternsResponse{}, err
		}
		response := summariseLogPatterns(patterns, topN)
		response.Service = scope.service
		response.Env = scope.env
		response.Window = window
		response.MessageFieldHint = messageFieldHint(lines)

		text, err := json.MarshalIndent(response, "", "  ")
		if err != nil {
			return nil, GetLogPatternsResponse{}, fmt.Errorf("failed to format response: %w", err)
		}
		meta := <-metaCh
		endLink(nil)
		return &mcp.CallToolResult{
			Meta:    meta,
			Content: []mcp.Content{&mcp.TextContent{Text: string(text)}},
		}, response, nil
	}
}

func summariseLogPatterns(patterns []*logPattern, topN int) GetLogPatternsResponse {
	summaries := make([]LogPatternSummary, 0, len(patterns))
	for _, p := range patterns {
		summaries = append(summaries, LogPatternSummary{Template: p.template(), LogPatternStats: p.stats(0), Sample: p.sample})
	}
	top, rest := rankLogPatterns(summaries, topN,
		func(s LogPatternSummary) string { return s.Template },
		func(a, b LogPatternSummary) int { return cmp.Compare(b.Count, a.Count) })

	response := GetLogPatternsResponse{TotalPatterns: len(summaries), Patterns: top}
	if len(rest) > 0 {
		response.Other = &LogPatternOther{Patterns: len(rest)}
		for _, s := range rest {
			response.Other.Count += s.Count
		}
	}
	return response
}
