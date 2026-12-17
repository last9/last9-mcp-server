package rum

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFrameHostAndPickTopFrame(t *testing.T) {
	if got := frameHost("    at onClick (https://cdn.thirdparty.net/widget.js:12:4)"); got != "cdn.thirdparty.net" {
		t.Fatalf("chrome frameHost = %q", got)
	}
	if got := frameHost("handleClick@https://static.example.org/app.js:10:2"); got != "static.example.org" {
		t.Fatalf("firefox frameHost = %q", got)
	}
	if got := pickTopFrame("TypeError: bad", "    at fn (https://app.example.com/a.js:1:2)"); !strings.HasPrefix(got, "at fn") {
		t.Fatalf("v8 pickTopFrame = %q", got)
	}
	if got := pickTopFrame("fn@https://app.example.com/a.js:1:2", "caller@https://app.example.com/b.js:3:4"); !strings.HasPrefix(got, "fn@") {
		t.Fatalf("firefox pickTopFrame = %q", got)
	}
	if !thirdPartyFrame("fn@https://analytics.vendor.com/tag.js:1:1", "app.example.com") {
		t.Fatal("expected thirdPartyFrame true for vendor host")
	}
	if thirdPartyFrame("    at send (https://cdn.example.com/rum-sdk/l9.umd.js:1:1)", "app.example.com") {
		t.Fatal("expected sdkFrame not marked thirdParty")
	}
}

func TestGetRUMErrors(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"users"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"fp": "fp-1", "n": 12, "users": 4, "sessions": 6, "views": 9, "first": 1700000000.0, "last": 1700001000.0},
			}))
		case strings.Contains(body, `"frame1"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{
					"fp": "fp-1", "type": "TypeError", "message": "boom", "source": "global",
					"route": "/checkout", "frame1": "TypeError: boom",
					"frame2": "    at pay (https://scripts.thirdparty.io/sdk.js:5:10)",
					"host":   "app.example.com", "n": 12,
				},
			}))
		case strings.Contains(body, `"version"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"fp": "fp-1", "version": "1.2.3", "n": 12}}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"fp": "fp-1", "session": "sess-99", "last": 1700001000.0}}))
		}
	})

	res, _, err := NewGetRUMErrorsHandler(client, cfg)(context.Background(), nil, GetRUMErrorsArgs{App: "web-app"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		ErrorCount int          `json:"error_count"`
		Issues     []errorIssue `json:"issues"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.ErrorCount != 12 || len(out.Issues) != 1 || !out.Issues[0].ThirdParty || out.Issues[0].ExampleSessionID != "sess-99" {
		t.Fatalf("unexpected issues: %+v", out)
	}
}

func TestGetRUMErrorsMobileANRAndVersionFallback(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"mobile_session"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"mobile_name": "ANR detected", "etype": "ANR", "mobile_session": "mob-sess-1", "last": 1700001000.0},
			}))
		case strings.Contains(body, `"mobile_name"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"mobile_name": "ANR detected", "etype": "ANR", "screen": "CheckoutActivity", "svc_ver": "3.1.0", "n": 5, "users": 3, "sessions": 4, "views": 0, "first": 1700000000.0, "last": 1700001000.0},
			}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, nil))
		}
	})

	res, _, err := NewGetRUMErrorsHandler(client, cfg)(context.Background(), nil, GetRUMErrorsArgs{App: "shop-android", Source: "anr"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		ErrorCount int          `json:"error_count"`
		Issues     []errorIssue `json:"issues"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.ErrorCount != 5 || len(out.Issues) != 1 {
		t.Fatalf("unexpected mobile errors: %+v", out)
	}
	got := out.Issues[0]
	if got.Source != "anr" || got.Type != "ANR" || got.TopRoute != "CheckoutActivity" || got.ExampleSessionID != "mob-sess-1" || len(got.Releases) != 1 || got.Releases[0] != "3.1.0" {
		t.Fatalf("unexpected ANR issue: %+v", got)
	}
}
