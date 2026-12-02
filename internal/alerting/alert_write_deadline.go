package alerting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	alertWriteTimeout        = 45 * time.Second
	alertWriteLookupTimeout  = 20 * time.Second
	alertWriteReturnMargin   = time.Second
	alertWriteRequestTimeout = alertWriteTimeout - alertWriteReturnMargin
)

func newAlertWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, alertWriteRequestTimeout)
}

func newAlertWriteLookupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, alertWriteLookupTimeout)
}

func alertWriteLookupResult(tool string, lookupCtx context.Context, err error) (*mcp.CallToolResult, error) {
	if !errors.Is(lookupCtx.Err(), context.DeadlineExceeded) {
		return nil, err
	}
	return utils.ToolErrorResult(fmt.Sprintf("%s stopped during its pre-write alert lookup; nothing was changed. The lookup timed out, so it is safe to retry the same request.", tool)), nil
}
