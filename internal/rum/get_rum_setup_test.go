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
