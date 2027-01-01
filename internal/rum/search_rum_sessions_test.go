package rum

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSearchRUMSessionsIdentityMergeAndTruncation(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"views"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "first": 1700000000.0, "last": 1700000120.0, "views": 4},
				{"session": "s2", "first": 1700000010.0, "last": 1700000090.0, "views": 2},
			}))
		case strings.Contains(body, `"user_id"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "user_id": "", "email": "", "browser": "Chrome", "os": "macOS", "country": "IN", "version": "1.0", "n": 50},
				{"session": "s1", "user_id": "u-42", "email": "a@example.com", "browser": "Chrome", "os": "macOS", "country": "IN", "version": "1.0", "n": 10},
			}))
		case strings.Contains(body, `"errors"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"session": "s1", "errors": 1}}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"session": "s1", "last": 1700000120.0},
				{"session": "s2", "last": 1700000090.0},
			}))
		}
	})

	res, _, err := NewSearchRUMSessionsHandler(client, cfg)(context.Background(), nil, SearchRUMSessionsArgs{
		App: "web-app", MinDurationSeconds: 10, Limit: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Count        int          `json:"count"`
		MoreSessions bool         `json:"more_sessions"`
		Sessions     []sessionRow `json:"sessions"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || !out.MoreSessions || len(out.Sessions) != 1 {
		t.Fatalf("unexpected pagination output: %+v", out)
	}
	if out.Sessions[0].UserID != "u-42" || out.Sessions[0].UserEmail != "a@example.com" {
		t.Fatalf("expected identified user merged over anonymous majority, got %+v", out.Sessions[0])
	}
}

func TestSearchRUMSessionsValidation(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {})
	h := NewSearchRUMSessionsHandler(client, cfg)
	if _, _, err := h(context.Background(), nil, SearchRUMSessionsArgs{App: "a", MinDurationSeconds: math.NaN()}); err == nil {
		t.Fatal("expected NaN error")
	}
	if _, _, err := h(context.Background(), nil, SearchRUMSessionsArgs{App: "a", MinDurationSeconds: -1}); err == nil {
		t.Fatal("expected negative duration error")
	}
}
