package apm

import (
	"context"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPrometheusRangeQueryRejectsLookbackWithAbsoluteWindow(t *testing.T) {
	handler := NewPromqlRangeQueryHandler(nil, models.Config{})
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, PromqlRangeQueryArgs{
		Query: "up", StartTimeISO: "2026-03-01T00:00:00Z", EndTimeISO: "2026-03-01T06:00:00Z", LookbackMinutes: 30,
	})
	if err == nil || !strings.Contains(err.Error(), "omit lookback_minutes") {
		t.Fatalf("expected correction to omit lookback_minutes, got %v", err)
	}
}
