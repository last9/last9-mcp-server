package apm

import (
	"context"
	"encoding/json"
	"testing"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNewListDatasourcesHandler(t *testing.T) {
	t.Run("returns all datasources with correct is_default flags", func(t *testing.T) {
		cfg := models.Config{
			Datasources: []models.DatasourceInfo{
				{Name: "prod", IsDefault: true},
				{Name: "staging", IsDefault: false},
			},
		}

		handler := NewListDatasourcesHandler(cfg)
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ListDatasourcesArgs{})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}

		textContent, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatal("expected TextContent")
		}

		var views []struct {
			Name      string `json:"name"`
			IsDefault bool   `json:"is_default"`
		}
		if err := json.Unmarshal([]byte(textContent.Text), &views); err != nil {
			t.Fatalf("failed to unmarshal response: %v", err)
		}
		if len(views) != 2 {
			t.Fatalf("expected 2 datasources, got %d", len(views))
		}
		if views[0].Name != "prod" || !views[0].IsDefault {
			t.Errorf("first entry: name=%q is_default=%v, want prod/true", views[0].Name, views[0].IsDefault)
		}
		if views[1].Name != "staging" || views[1].IsDefault {
			t.Errorf("second entry: name=%q is_default=%v, want staging/false", views[1].Name, views[1].IsDefault)
		}
		if result.StructuredContent == nil {
			t.Fatal("structured content is nil")
		}
		structured, ok := result.StructuredContent.(listDatasourcesResult)
		if !ok {
			t.Fatalf("structured content type = %T, want listDatasourcesResult", result.StructuredContent)
		}
		if len(structured.Datasources) != len(views) {
			t.Fatalf("structured datasources = %d, want %d", len(structured.Datasources), len(views))
		}
		for i := range views {
			if structured.Datasources[i].Name != views[i].Name || structured.Datasources[i].IsDefault != views[i].IsDefault {
				t.Errorf("structured datasource %d = %+v, want %+v", i, structured.Datasources[i], views[i])
			}
		}
	})

	t.Run("output schema and structured content are objects", func(t *testing.T) {
		schemaJSON, err := json.Marshal(ListDatasourcesOutputSchema())
		if err != nil {
			t.Fatalf("marshal output schema: %v", err)
		}
		var schema map[string]any
		if err := json.Unmarshal(schemaJSON, &schema); err != nil {
			t.Fatalf("unmarshal output schema: %v", err)
		}
		if schema["type"] != "object" {
			t.Fatalf("output schema type = %v, want object", schema["type"])
		}

		handler := NewListDatasourcesHandler(models.Config{})
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ListDatasourcesArgs{})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if _, ok := result.StructuredContent.(listDatasourcesResult); !ok {
			t.Fatalf("structured content type = %T, want listDatasourcesResult", result.StructuredContent)
		}
	})

	t.Run("empty datasources list returns empty JSON array", func(t *testing.T) {
		handler := NewListDatasourcesHandler(models.Config{})
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, ListDatasourcesArgs{})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		textContent := result.Content[0].(*mcp.TextContent)
		if textContent.Text != "[]" {
			t.Errorf("empty list text = %q, want []", textContent.Text)
		}
	})
}
