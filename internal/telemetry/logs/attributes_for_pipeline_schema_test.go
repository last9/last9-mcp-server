package logs

import (
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestLogAttributesForPipelineSchemaNamesPipelineOverLogjsonQuery(t *testing.T) {
	schema, err := jsonschema.For[GetLogAttributesForPipelineArgs](nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Properties["logjson_query"]; ok {
		t.Fatal("logjson_query must stay rejected by additionalProperties")
	}
	if description := schema.Properties["pipeline"].Description; !strings.Contains(description, "not logjson_query") {
		t.Errorf("pipeline description = %q, want it to steer callers away from logjson_query", description)
	}
}
