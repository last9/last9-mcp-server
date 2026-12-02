package apm

import (
	"context"
	"encoding/json"
	"fmt"

	"last9-mcp/internal/models"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ListDatasourcesArgs has no required parameters.
type ListDatasourcesArgs struct{}

type datasourceView struct {
	Name      string `json:"name"`
	IsDefault bool   `json:"is_default"`
}

type listDatasourcesResult struct {
	Datasources []datasourceView `json:"datasources"`
}

func ListDatasourcesOutputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[listDatasourcesResult](nil)
	if err != nil {
		panic(fmt.Sprintf("list_datasources output schema: %v", err))
	}
	return schema
}

// NewListDatasourcesHandler returns a handler that serves the datasource list from
// the in-memory cache populated at startup — no extra API call is made.
// The response is serialized once at registration time since the list never changes.
func NewListDatasourcesHandler(cfg models.Config) func(context.Context, *mcp.CallToolRequest, ListDatasourcesArgs) (*mcp.CallToolResult, any, error) {
	views := make([]datasourceView, 0, len(cfg.Datasources))
	for _, ds := range cfg.Datasources {
		views = append(views, datasourceView{
			Name:      ds.Name,
			IsDefault: ds.IsDefault,
		})
	}
	out, _ := json.Marshal(views) // slice of plain structs — cannot fail

	return func(_ context.Context, _ *mcp.CallToolRequest, _ ListDatasourcesArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: string(out)},
			},
			StructuredContent: listDatasourcesResult{Datasources: views},
		}, nil, nil
	}
}
