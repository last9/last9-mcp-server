package logs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func testAttrConfig(apiBaseURL string) models.Config {
	return models.Config{
		APIBaseURL: apiBaseURL,
		Region:     "us-east-1",
		OrgSlug:    "last9",
		ClusterID:  "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

// TestGetLogAttributesHandler_CapsTimeRangeAt1Hour verifies that when the caller
// requests a window longer than 1 hour, the handler caps the API request to 1 hour.
func TestGetLogAttributesHandler_CapsTimeRangeAt1Hour(t *testing.T) {
	var capturedStart, capturedEnd int64

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.ParseInt(r.URL.Query().Get("start"), 10, 64)
		end, _ := strconv.ParseInt(r.URL.Query().Get("end"), 10, 64)
		capturedStart = start
		capturedEnd = end

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"success","data":["ServiceName","severity"]}`))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesHandler(server.Client(), cfg)

	// Request a 3-hour lookback — handler should cap to 1 hour internally.
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
		LookbackMinutes: 180,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if capturedStart == 0 || capturedEnd == 0 {
		t.Fatal("no request captured — handler may have returned early")
	}

	windowSeconds := capturedEnd - capturedStart
	maxAllowed := int64(utils.MaxLogAttributeLookbackMinutes * 60)
	if windowSeconds > maxAllowed {
		t.Errorf("API request window %ds exceeds %ds cap; large windows are not capped", windowSeconds, maxAllowed)
	}
}

// TestGetLogAttributesHandler_ShortWindowStillUsesLabels verifies that a short
// explicit lookback (well under the legacy 20-minute threshold) still routes to
// GET /v1/labels — not the inferior POST /v2/series/json empty-pipeline path that
// returns only a subset of attributes.
func TestGetLogAttributesHandler_ShortWindowStillUsesLabels(t *testing.T) {
	var capturedPath, capturedMethod string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedMethod = r.Method
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"success","data":["ServiceName","severity","hook_event"]}`))
	}))
	defer server.Close()

	cfg := testAttrConfig(server.URL)
	handler := NewGetLogAttributesHandler(server.Client(), cfg)

	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
		LookbackMinutes: 5,
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}

	if capturedMethod != "GET" || !strings.Contains(capturedPath, "/v1/labels") {
		t.Errorf("short window must still use GET /v1/labels, got: %s %s", capturedMethod, capturedPath)
	}
	if strings.Contains(capturedPath, "series/json") {
		t.Errorf("short window must not fall back to series/json, got: %s", capturedPath)
	}
}

func TestGetLogAttributesHandler_LogsExplorerLink(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"success","data":["severity"]}`))
	}))
	defer server.Close()

	handler := NewGetLogAttributesHandler(server.Client(), testAttrConfig(server.URL))
	res, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetLogAttributesArgs{
		StartTimeISO: "2026-02-09T15:34:05Z",
		EndTimeISO:   "2026-02-09T16:04:05Z",
	})
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	raw, _ := res.Meta["reference_url"].(string)
	want := "https://app.last9.io/v2/organizations/last9/logs?cluster=cluster-1&from=1770651245&to=1770653045"
	if raw != want {
		t.Fatalf("reference_url = %q, want %q", raw, want)
	}
}
