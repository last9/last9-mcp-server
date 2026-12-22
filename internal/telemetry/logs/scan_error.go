package logs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	scanCauseFailed      = "scan_failed"
	scanCauseRateLimited = "rate_limited"
)

var getLogsScanSteps = []string{
	"add a selective `$containsWords` (for full IDs/tokens, using the token index) or `$eq` filter stage before any `parse` or `aggregate` stage, so fewer lines are scanned",
	"shorten the window, for example to 1h, and widen it once the narrowed query succeeds",
}

var logPatternsScanSteps = []string{
	"add `body_filters` with a distinctive message substring, so fewer lines are scanned",
	"shorten the window, for example to 1h",
	"lower `sample_size` (default 1000)",
}

func scanErrorResult(err error, steps []string, region string) *mcp.CallToolResult {
	if configErr, ok := utils.UpstreamConfigurationError(err, region); ok {
		return utils.ErrorResult(configErr)
	}
	cause, message := classifyScanError(err)
	if cause == "" {
		return nil
	}
	text, marshalErr := json.Marshal(map[string]any{
		"error": err.Error(),
		"l9_guidance": map[string]any{
			"cause":      cause,
			"message":    message,
			"next_steps": append(append([]string(nil), steps...), "do not retry the same request unchanged"),
		},
	})
	if marshalErr != nil {
		return nil
	}
	result := utils.ErrorResult(err)
	result.Content = []mcp.Content{&mcp.TextContent{Text: string(text)}}
	if result.Meta == nil {
		result.Meta = mcp.Meta{}
	}
	result.Meta[utils.GuidanceCauseMetaKey] = cause
	return result
}

func classifyScanError(err error) (cause, message string) {
	// The caller ended the search; the scan itself neither failed nor ran long.
	var stopped *utils.CallerStoppedError
	if errors.As(err, &stopped) {
		return "", ""
	}
	var upstream *utils.UpstreamHTTPError
	if errors.As(err, &upstream) {
		switch status := upstream.StatusCode; {
		// Messages are shared by every scan tool; operator names belong in each tool's steps.
		case status == http.StatusTooManyRequests:
			return scanCauseRateLimited, "The log backend is busy handling heavy scans (HTTP 429). Narrow the time window or add a more selective filter before retrying."
		case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
			return utils.GuidanceCauseTimeout, scanTimeoutMessage
		case status >= http.StatusInternalServerError:
			return scanCauseFailed, fmt.Sprintf("The log backend failed the scan with HTTP %d. Over a wide window this usually means the scan read too many lines before a selective filter.", status)
		}
		return "", ""
	}
	var netErr net.Error
	if errors.Is(err, utils.ErrLogSearchTimeout) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) {
		return utils.GuidanceCauseTimeout, scanTimeoutMessage
	}
	return "", ""
}

const scanTimeoutMessage = "The log scan timed out before returning. Wide windows that parse, aggregate or sample many lines before a selective filter are the usual cause."
