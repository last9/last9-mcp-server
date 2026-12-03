package logs

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetServiceLogsRejectsLookbackWithAbsoluteWindow(t *testing.T) {
	handler := NewGetServiceLogsHandler(nil, apiModeCfg("http://unused"))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName: "api", StartTimeISO: "2026-03-31T07:16:38Z", EndTimeISO: "2026-04-01T07:16:38Z", LookbackMinutes: 60,
	})
	if err == nil || !strings.Contains(err.Error(), "omit lookback_minutes") {
		t.Fatalf("expected correction to omit lookback_minutes, got %v", err)
	}
}
