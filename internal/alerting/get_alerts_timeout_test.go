package alerting

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetAlertsHandler_SaysAlertsAreUnknownWhenUpstreamStalls(t *testing.T) {
	restore := getAlertsTimeout
	getAlertsTimeout = 100 * time.Millisecond
	t.Cleanup(func() { getAlertsTimeout = restore })
	upstream, _ := hangingUpstream(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	result, _, err := NewGetAlertsHandler(upstream.Client(), alertsMonitorTestConfig(upstream.URL))(ctx, &mcp.CallToolRequest{}, GetAlertsArgs{})
	if err != nil {
		t.Fatalf("expected a tool result, got error: %v", err)
	}
	if !result.IsError || result.Meta[utils.ErrorTypeMetaKey] != utils.SystemErrorType || !utils.HasTimeoutGuidance(result) {
		t.Fatalf("expected a system error with timeout guidance, got IsError=%v meta=%v", result.IsError, result.Meta)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"stopped after 100ms", "unknown", "Retry at most once"} {
		if !strings.Contains(text, want) {
			t.Errorf("message %q lacks %q", text, want)
		}
	}
}

func TestGetAlertsHandler_CallerCancellationIsNotATimeout(t *testing.T) {
	upstream, arrived := hangingUpstream(t)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-arrived
		cancel()
	}()

	result, _, err := NewGetAlertsHandler(upstream.Client(), alertsMonitorTestConfig(upstream.URL))(ctx, &mcp.CallToolRequest{}, GetAlertsArgs{})
	if !errors.Is(err, context.Canceled) || result != nil {
		t.Fatalf("expected the caller's cancellation, got result %v, error %v", result, err)
	}
}
