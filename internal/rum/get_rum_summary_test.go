package rum

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetRUMSummaryAccountsForEveryQueryBranch(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T23:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	branches := []string{
		"vitals", "vitals.previous_p75", "traffic", "traffic.error_views",
		"worst_routes", "regressed_routes", "app_start", "app_start.previous_p75",
		"ttid", "ttid.previous_p75", "ttfd", "ttfd.previous_p75",
		"worst_screens", "regressed_screens",
	}
	current := map[string]bool{
		"vitals": true, "traffic": true, "traffic.error_views": true, "worst_routes": true,
		"app_start": true, "ttid": true, "ttfd": true, "worst_screens": true,
	}
	for _, soleSuccess := range branches {
		t.Run("sole_success/"+soleSuccess, func(t *testing.T) {
			client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
				branch, err := summaryQueryBranch(r)
				if err != nil {
					t.Error(err)
					http.Error(w, "invalid query", http.StatusBadRequest)
					return
				}
				if branch != soleSuccess {
					http.Error(w, "down", http.StatusBadGateway)
					return
				}
				_, _ = io.WriteString(w, traceResultJSON(t, nil))
			})

			res, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "app"})
			if current[soleSuccess] {
				if err != nil {
					t.Fatalf("current branch was not treated as usable: %v", err)
				}
				var out rumSummary
				if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
					t.Fatal(err)
				}
				if len(out.Warnings) != len(branches)-1 {
					t.Fatalf("warnings = %d, want %d: %v", len(out.Warnings), len(branches)-1, out.Warnings)
				}
				return
			}
			if err == nil {
				t.Fatal("comparison-only success should not make current data usable")
			}
		})
	}
	for _, soleFailure := range branches {
		t.Run("sole_failure/"+soleFailure, func(t *testing.T) {
			client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
				branch, err := summaryQueryBranch(r)
				if err != nil {
					t.Error(err)
					http.Error(w, "invalid query", http.StatusBadRequest)
					return
				}
				if branch == soleFailure {
					http.Error(w, "down", http.StatusBadGateway)
					return
				}
				_, _ = io.WriteString(w, traceResultJSON(t, nil))
			})

			res, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "app"})
			if err != nil {
				t.Fatal(err)
			}
			var out rumSummary
			if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Warnings) != 1 || !strings.HasPrefix(out.Warnings[0], soleFailure+":") {
				t.Fatalf("warnings = %v, want only %q", out.Warnings, soleFailure)
			}
		})
	}
}

func summaryQueryBranch(r *http.Request) (string, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return "", fmt.Errorf("read summary query: %w", err)
	}
	body := string(raw)
	previous := r.URL.Query().Get("end") == "1700000000"
	name := ""
	switch {
	case strings.Contains(body, `"start_type"`):
		name = "app_start"
	case strings.Contains(body, `"screen"`):
		name = "worst_screens"
	case strings.Contains(body, `view.ttid`):
		name = "ttid"
	case strings.Contains(body, `view.ttfd`):
		name = "ttfd"
	case strings.Contains(body, `"route"`):
		name = "worst_routes"
	case strings.Contains(body, `"vital"`):
		name = "vitals"
	case strings.Contains(body, `"error_views"`):
		name = "traffic.error_views"
	case strings.Contains(body, `"sessions"`):
		name = "traffic"
	default:
		return "", fmt.Errorf("unclassified summary query: %s", body)
	}
	if previous {
		if name == "worst_routes" {
			return "regressed_routes", nil
		}
		if name == "worst_screens" {
			return "regressed_screens", nil
		}
		return fmt.Sprintf("%s.previous_p75", name), nil
	}
	return name, nil
}

func TestGetRUMSummaryVitalsRoutesAndChange(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T23:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		isPrev := r.URL.Query().Get("end") == "1700000000"
		switch {
		case strings.Contains(body, `"route"`):
			if isPrev {
				_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
					{"vital": "Web Vital - LCP", "route": "/checkout", "p75": 1500.0, "n": 10},
				}))
				return
			}
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"vital": "Web Vital - LCP", "route": "/checkout", "p75": 3000.0, "n": 10},
				{"vital": "Web Vital - LCP", "route": "/alpha", "p75": 3000.0, "n": 10},
				{"vital": "Web Vital - LCP", "route": "/tiny", "p75": 9000.0, "n": 2},
			}))
		case strings.Contains(body, `"vital"`):
			if isPrev {
				_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"vital": "Web Vital - LCP", "p75": 2000.0, "n": 10}}))
				return
			}
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"vital": "Web Vital - LCP", "p75": 3000.0, "n": 20},
				{"vital": "Web Vital - CLS", "p75": 0.05, "n": 20},
			}))
		case strings.Contains(body, `"error_views"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"error_views": 3}}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"sessions": 15, "views": 30, "users": 12}}))
		}
	})

	res, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "web-app", Env: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	var out rumSummary
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Vitals) != 2 || out.Vitals[0].Vital != "lcp" || out.Vitals[0].ChangePct == nil || *out.Vitals[0].ChangePct != 50 {
		t.Fatalf("vitals = %+v", out.Vitals)
	}
	if out.Traffic == nil || out.Traffic.ErrorRatePct == nil || *out.Traffic.ErrorRatePct != 10 {
		t.Fatalf("traffic = %+v", out.Traffic)
	}
	if len(out.WorstRoutes) != 2 || out.WorstRoutes[0].Route != "/alpha" || out.WorstRoutes[1].Route != "/checkout" {
		t.Fatalf("worst_routes tie-breaker = %+v", out.WorstRoutes)
	}
	if len(out.RegressedRoutes) != 1 || out.RegressedRoutes[0].Route != "/checkout" {
		t.Fatalf("regressed_routes = %+v", out.RegressedRoutes)
	}
}

func TestGetRUMSummaryAllQueriesFailReturnsError(t *testing.T) {
	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	})
	if _, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "web-app"}); err == nil {
		t.Fatal("expected error when all sub-queries fail")
	}
}

func TestGetRUMSummaryFailsWhenEveryCurrentWindowQueryFails(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T23:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("end") != "1700000000" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, traceResultJSON(t, nil))
	})

	if _, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "web-app"}); err == nil {
		t.Fatal("expected error when every current-window query fails")
	}
}

func TestGetRUMSummaryMobileVitalsAndScreens(t *testing.T) {
	t.Setenv(utils.FakeNowEnv, "2023-11-14T23:13:20Z")
	if _, err := utils.InitClock(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = utils.InitClock() })

	client, cfg := rumTestConfig(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		isPrev := r.URL.Query().Get("end") == "1700000000"
		switch {
		case strings.Contains(body, `"start_type"`):
			if isPrev {
				_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"start_type": "cold", "p75": 1500.0, "n": 10}}))
				return
			}
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"start_type": "cold", "p75": 2400.0, "n": 12}}))
		case strings.Contains(body, `"screen"`):
			if isPrev {
				_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"screen": "CheckoutActivity", "p75": 400.0, "n": 10}}))
				return
			}
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{
				{"screen": "CheckoutActivity", "p75": 900.0, "n": 10},
				{"screen": "CartScreen", "p75": 300.0, "n": 10},
			}))
		case strings.Contains(body, `view.ttid`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"p75": 650.0, "n": 20}}))
		case strings.Contains(body, `"sessions"`):
			_, _ = io.WriteString(w, traceResultJSON(t, []map[string]any{{"sessions": 10, "views": 20, "users": 8}}))
		default:
			_, _ = io.WriteString(w, traceResultJSON(t, nil))
		}
	})

	res, _, err := NewGetRUMSummaryHandler(client, cfg)(context.Background(), nil, GetRUMSummaryArgs{App: "shop-android", Env: "production"})
	if err != nil {
		t.Fatal(err)
	}
	var out rumSummary
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Vitals) != 2 || out.Vitals[0].Vital != "app_start_cold" || out.Vitals[1].Vital != "ttid" {
		t.Fatalf("mobile vitals = %+v", out.Vitals)
	}
	if len(out.WorstScreens) != 2 || out.WorstScreens[0].Screen != "CheckoutActivity" {
		t.Fatalf("worst_screens = %+v", out.WorstScreens)
	}
	if len(out.RegressedScreens) != 1 || out.RegressedScreens[0].Screen != "CheckoutActivity" {
		t.Fatalf("regressed_screens = %+v", out.RegressedScreens)
	}
}
