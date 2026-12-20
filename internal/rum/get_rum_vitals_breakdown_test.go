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

func TestGetRUMVitalsBreakdown(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		switch {
		case strings.Contains(body, `"phases_avg_ms"`) || strings.Contains(body, `time_to_first_byte`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"time_to_first_byte": 310.44, "element_render_delay": 120.2}}))
		case strings.Contains(body, `"element"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"element": "img.hero", "url": "https://cdn.example.com/hero.jpg", "p75": 3200.0, "n": 18},
			}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"value": "/home", "p75": 3500.0, "n": 10},
				{"value": "/rare", "p75": 9000.0, "n": 2},
			}))
		}
	})

	res, _, err := NewGetRUMVitalsBreakdownHandler(client, cfg)(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "web-app", Vital: "lcp"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Groups     []breakdownGroup    `json:"groups"`
		TopTargets []attributionTarget `json:"top_targets"`
		Phases     map[string]float64  `json:"phases_avg_ms"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Groups) != 2 || out.Groups[0].Value != "/home" {
		t.Fatalf("expected >=5 samples group ranked first, got %+v", out.Groups)
	}
	if len(out.TopTargets) != 1 || out.TopTargets[0].Target["element"] != "img.hero" {
		t.Fatalf("top_targets = %+v", out.TopTargets)
	}
	if out.Phases["time_to_first_byte"] != 310.4 {
		t.Fatalf("phases = %+v", out.Phases)
	}
}

func TestGetRUMVitalsBreakdownValidation(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {})
	h := NewGetRUMVitalsBreakdownHandler(client, cfg)
	if _, _, err := h(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "a", Vital: "bad"}); err == nil {
		t.Fatal("expected error for invalid vital")
	}
	if _, _, err := h(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "a", Vital: "lcp", By: "bad"}); err == nil {
		t.Fatal("expected error for invalid by")
	}
	if _, _, err := h(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "a", Vital: "lcp", Limit: 51}); err == nil {
		t.Fatal("expected error for limit > 50")
	}
}

func TestGetRUMVitalsBreakdownMobile(t *testing.T) {
	var seenQueries []string
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		seenQueries = append(seenQueries, body)
		if strings.Contains(body, `"start.type"`) || strings.Contains(body, `"AppStart"`) {
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"value": "", "value_alt": "2.4.0", "p75": 1800.0, "n": 15}}))
			return
		}
		_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"value": "CheckoutActivity", "p75": 920.0, "n": 12}}))
	})

	h := NewGetRUMVitalsBreakdownHandler(client, cfg)
	res, _, err := h(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "shop-android", Vital: "ttid"})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		By     string           `json:"by"`
		Groups []breakdownGroup `json:"groups"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.By != "screen" || len(out.Groups) != 1 || out.Groups[0].Value != "CheckoutActivity" {
		t.Fatalf("ttid breakdown = %+v", out)
	}

	res2, _, err := h(context.Background(), nil, GetRUMVitalsBreakdownArgs{App: "shop-android", Vital: "app_start_cold", By: "version"})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(res2.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if out.By != "version" || len(out.Groups) != 1 || out.Groups[0].Value != "2.4.0" {
		t.Fatalf("app_start_cold version breakdown = %+v", out)
	}
}
