package traces

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

type stageShape struct {
	resolved *jsonschema.Resolved
	required []string
}

// stageShapes holds each tracejson_query oneOf branch from the served schema,
// keyed by the stage types its "type" enum accepts.
var stageShapes = sync.OnceValues(func() (map[string]stageShape, error) {
	branches := tracejsonQuerySchema()["items"].(map[string]interface{})["oneOf"].([]interface{})
	shapes := make(map[string]stageShape)
	for _, b := range branches {
		branch := b.(map[string]interface{})
		raw, err := json.Marshal(branch)
		if err != nil {
			return nil, err
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, err
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return nil, err
		}
		shape := stageShape{resolved: resolved, required: branch["required"].([]string)}
		types := branch["properties"].(map[string]interface{})["type"].(map[string]interface{})["enum"].([]string)
		for _, stageType := range types {
			shapes[stageType] = shape
		}
	}
	return shapes, nil
})

// ValidateTraceStageShapes checks each stage against the served schema branch its
// "type" selects, naming the stage and failing key where the oneOf names neither.
// Unknown types are left to SanitizeTraceJSONQuery.
func ValidateTraceStageShapes(stages []map[string]interface{}) error {
	shapes, err := stageShapes()
	if err != nil {
		return err
	}
	for i, stage := range stages {
		stageType, _ := stage["type"].(string)
		shape, ok := shapes[stageType]
		if !ok {
			continue
		}
		if err := shape.resolved.Validate(map[string]interface{}(stage)); err != nil {
			return fmt.Errorf("tracejson_query[%d] (type %q): %s; this stage requires %s (see last9://reference/tracejson)",
				i, stageType, strings.TrimPrefix(err.Error(), "validating root: "), quoteJoin(shape.required))
		}
	}
	return nil
}

func quoteJoin(keys []string) string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = fmt.Sprintf("%q", k)
	}
	return strings.Join(quoted, ", ")
}
