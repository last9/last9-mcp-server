package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GetCurrentTimeArgs struct {
	Range    string `json:"range,omitempty" jsonschema:"Optional range to resolve to absolute bounds, e.g. last 2h, today, yesterday, since yesterday 9am IST, since monday 10:00, 2026-02-09T15:00:00Z to 2026-02-09T16:00:00Z"`
	Timezone string `json:"timezone,omitempty" jsonschema:"Optional zone for calendar words in range and for the local renderings: an IANA name (Asia/Kolkata) or an abbreviation (IST, UTC, PST, EST). Omitting it uses _meta.last9/client-timezone; UTC is the fallback"`
}

// NewGetCurrentTimeHandler takes the clock so tests can pin now.
func NewGetCurrentTimeHandler(now func() time.Time) func(context.Context, *mcp.CallToolRequest, GetCurrentTimeArgs) (*mcp.CallToolResult, CurrentTime, error) {
	return func(_ context.Context, req *mcp.CallToolRequest, args GetCurrentTimeArgs) (*mcp.CallToolResult, CurrentTime, error) {
		timezone := args.Timezone
		if timezone == "" {
			timezone, _ = utils.RequestLocation(req)
		}
		out, err := resolveCurrentTime(now(), args.Range, timezone)
		if err != nil {
			return nil, CurrentTime{}, err
		}
		body, err := json.Marshal(out)
		if err != nil {
			return nil, CurrentTime{}, fmt.Errorf("failed to encode current time: %w", err)
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: string(body)}},
		}, out, nil
	}
}
