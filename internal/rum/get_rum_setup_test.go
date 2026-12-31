package rum

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetRUMSetupAllFrameworksAndValidation(t *testing.T) {
	cfg := models.Config{Region: "ap-south-1", OrgSlug: "acme"}
	h := NewGetRUMSetupHandler(nil, cfg)

	for fw := range frameworks {
		res, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: fw, App: "  web-store ", Env: " staging "})
		if err != nil {
			t.Fatalf("framework %s: %v", fw, err)
		}
		var guide setupGuide
		if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &guide); err != nil {
			t.Fatalf("framework %s unmarshal: %v", fw, err)
		}
		if len(guide.Snippets) == 0 || !strings.Contains(guide.BaseURL, "otlp-ext-aps1.last9.io/v1/otlp/organizations/acme") {
			t.Fatalf("framework %s guide = %+v", fw, guide)
		}
		var allCode strings.Builder
		for _, sn := range guide.Snippets {
			allCode.WriteString(sn.Code)
		}
		if !strings.Contains(allCode.String(), "web-store") || strings.Contains(allCode.String(), "  web-store ") {
			t.Errorf("framework %s did not trim app name: %s", fw, allCode.String())
		}
	}

	if _, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: "react", App: "bad$app"}); err == nil {
		t.Fatal("expected $ rejection in app name")
	}
	if _, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: "unknown"}); err == nil {
		t.Fatal("expected error for unknown framework")
	}
	_, src := collectorURL(models.Config{Region: "ap-south-1", OrgSlug: ""})
	if !strings.Contains(src, "org slug not configured") {
		t.Fatalf("unexpected empty org message: %q", src)
	}
}

// Next.js runs useEffect only after hydration commits the first render, so
// init must run from a beforeInteractive script that follows the SDK script.
func TestGetRUMSetupInitializesNextJSBeforeFirstRender(t *testing.T) {
	h := NewGetRUMSetupHandler(nil, models.Config{Region: "ap-south-1", OrgSlug: "acme"})
	res, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: "nextjs", App: "web-store"})
	if err != nil {
		t.Fatal(err)
	}
	var guide setupGuide
	if err := json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &guide); err != nil {
		t.Fatal(err)
	}
	code := guide.Snippets[0].Code
	if strings.Contains(code, "useEffect") || strings.Contains(code, "use client") {
		t.Fatalf("defers L9RUM.init to a client effect, after the first render:\n%s", code)
	}
	sdk := strings.Index(code, "l9.umd.js")
	initAt := strings.Index(code, "L9RUM.init")
	if sdk < 0 || initAt < sdk {
		t.Fatalf("L9RUM.init must follow the SDK script:\n%s", code)
	}
	if strings.Count(code, `strategy="beforeInteractive"`) != 2 {
		t.Fatalf("SDK and init scripts must both be beforeInteractive:\n%s", code)
	}
}

func TestGetRUMSetupIncludesSessionReplayForWebOnly(t *testing.T) {
	h := NewGetRUMSetupHandler(nil, models.Config{Region: "ap-south-1", OrgSlug: "acme"})

	webRes, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: "react", App: "web-store"})
	if err != nil {
		t.Fatal(err)
	}
	var webGuide setupGuide
	if err := json.Unmarshal([]byte(webRes.Content[0].(*mcp.TextContent).Text), &webGuide); err != nil {
		t.Fatal(err)
	}
	webSteps := strings.Join(webGuide.Steps, "\n")
	webVerify := strings.Join(webGuide.Verify, "\n")
	for _, want := range []string{"sessionReplay", "previewSessionReplayPrivacy"} {
		if !strings.Contains(webSteps, want) {
			t.Errorf("web setup steps missing %q:\n%s", want, webSteps)
		}
	}
	for _, want := range []string{"get_session_replay", "viewer access", "time range"} {
		if !strings.Contains(webVerify, want) {
			t.Errorf("web verify steps missing %q:\n%s", want, webVerify)
		}
	}
	for _, unwanted := range []string{"403", "503"} {
		if strings.Contains(webVerify, unwanted) {
			t.Errorf("web verify steps should not claim raw HTTP status %q:\n%s", unwanted, webVerify)
		}
	}

	mobileRes, _, err := h(context.Background(), nil, GetRUMSetupArgs{Framework: "ios", App: "ios-store"})
	if err != nil {
		t.Fatal(err)
	}
	var mobileGuide setupGuide
	if err := json.Unmarshal([]byte(mobileRes.Content[0].(*mcp.TextContent).Text), &mobileGuide); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(mobileGuide.Steps, "\n"), "sessionReplay") {
		t.Errorf("mobile setup should not mention web sessionReplay: %v", mobileGuide.Steps)
	}
}
