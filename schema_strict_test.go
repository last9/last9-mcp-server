package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"last9-mcp/internal/toolsets"

	"github.com/google/jsonschema-go/jsonschema"
)

// strictGaps lists what OpenAI/Gemini-style function calling rejects: objects
// without properties, and properties or array items without a type.
func strictGaps(s map[string]any, path string, needsType bool) []string {
	var gaps []string
	if needsType && s["type"] == nil && !hasKey(s, typeSubstitutes) {
		gaps = append(gaps, path+": no type")
	}
	if s["type"] == "object" && s["properties"] == nil {
		gaps = append(gaps, path+": object without properties")
	}
	if props, ok := s["properties"].(map[string]any); ok {
		for k, v := range props {
			if sub, ok := v.(map[string]any); ok {
				gaps = append(gaps, strictGaps(sub, path+"."+k, true)...)
			}
		}
	}
	if sub, ok := s["items"].(map[string]any); ok {
		gaps = append(gaps, strictGaps(sub, path+"[]", true)...)
	}
	if sub, ok := s["additionalProperties"].(map[string]any); ok {
		gaps = append(gaps, strictGaps(sub, path+".*", true)...)
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		branches, _ := s[key].([]any)
		for i, b := range branches {
			if sub, ok := b.(map[string]any); ok {
				gaps = append(gaps, strictGaps(sub, fmt.Sprintf("%s/%s%d", path, key, i), false)...)
			}
		}
	}
	if defs, ok := s["$defs"].(map[string]any); ok {
		for k, v := range defs {
			if sub, ok := v.(map[string]any); ok {
				gaps = append(gaps, strictGaps(sub, path+"$defs."+k, false)...)
			}
		}
	}
	return gaps
}

func TestServedToolSchemasAreStrictProviderSafe(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools: %v", err)
	}
	var out struct {
		Tools []struct {
			Name         string         `json:"name"`
			InputSchema  map[string]any `json:"inputSchema"`
			OutputSchema map[string]any `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Tools) == 0 {
		t.Fatal("no tools served")
	}
	for _, tool := range out.Tools {
		for _, gap := range strictGaps(tool.InputSchema, "", false) {
			t.Errorf("%s%s", tool.Name, gap)
		}
		for _, gap := range strictGaps(tool.OutputSchema, " output", false) {
			t.Errorf("%s%s", tool.Name, gap)
		}
	}
}

// schemaRootStrictnessOptOuts documents tools that intentionally accept unknown
// root arguments. Every entry must give the reason for the exception.
var schemaRootStrictnessOptOuts = map[string]string{}

func TestServedToolSchemaObjectRootsRejectUnknownProperties(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools: %v", err)
	}
	var out struct {
		Tools []struct {
			Name         string         `json:"name"`
			InputSchema  map[string]any `json:"inputSchema"`
			OutputSchema map[string]any `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Tools) == 0 {
		t.Fatal("no tools served")
	}

	for _, tool := range out.Tools {
		for label, schema := range map[string]map[string]any{"input": tool.InputSchema, "output": tool.OutputSchema} {
			if schema["type"] != "object" {
				continue
			}
			if reason := schemaRootStrictnessOptOuts[tool.Name]; reason != "" {
				continue
			}
			if additional, ok := schema["additionalProperties"].(bool); !ok || additional {
				t.Errorf("%s: %s object root must set additionalProperties to false", tool.Name, label)
			}
		}
	}
}

func subsumes(orig, norm any) bool {
	switch o := orig.(type) {
	case map[string]any:
		n, ok := norm.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range o {
			if !subsumes(v, n[k]) {
				return false
			}
		}
		return true
	case []any:
		n, ok := norm.([]any)
		if !ok || len(n) != len(o) {
			return false
		}
		for i := range o {
			if !subsumes(o[i], n[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(orig, norm)
}

func TestNormalizeSchemaIsAdditive(t *testing.T) {
	const raw = `{
	  "type":"object","additionalProperties":false,"required":["a"],
	  "properties":{
	    "a":{"type":"string","description":"d","enum":["x","y"]},
	    "m":{"type":"object","additionalProperties":{"type":"string"},"description":"map"},
	    "free":{"type":"object","description":"raw"},
	    "list":{"type":"array","items":{"type":"object","additionalProperties":true}},
	    "untypedItems":{"type":"array","items":{"properties":{"k":{"type":"integer"}}}},
	    "u":{"description":"untyped"},
	    "either":{"anyOf":[{"type":"object"},{"required":["q"]}]}
	  },
	  "$defs":{"d":{"type":"object"}}
	}`
	var orig, norm map[string]any
	if err := json.Unmarshal([]byte(raw), &orig); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &norm); err != nil {
		t.Fatal(err)
	}
	normalizeSchema(norm, false)

	if !subsumes(orig, norm) {
		t.Fatalf("normalization changed or removed existing schema content:\norig=%v\nnorm=%v", orig, norm)
	}
	if gaps := strictGaps(norm, "", false); len(gaps) != 0 {
		t.Fatalf("gaps remain: %v", gaps)
	}
	props := norm["properties"].(map[string]any)
	if props["u"].(map[string]any)["type"] != "object" {
		t.Errorf("untyped free-form property should become object: %v", props["u"])
	}
	if props["untypedItems"].(map[string]any)["items"].(map[string]any)["type"] != "object" {
		t.Errorf("items with properties should become object")
	}
	snapshot, err := json.Marshal(norm)
	if err != nil {
		t.Fatal(err)
	}
	var again map[string]any
	if err := json.Unmarshal(snapshot, &again); err != nil {
		t.Fatal(err)
	}
	normalizeSchema(again, false)
	if !reflect.DeepEqual(norm, again) {
		t.Error("normalizeSchema is not idempotent")
	}
}

func TestNullableMapsOnlyLoosensNestedMaps(t *testing.T) {
	const raw = `{
	  "type":"object","additionalProperties":false,
	  "properties":{
	    "m":{"type":"object","additionalProperties":{"type":"object","additionalProperties":{}}},
	    "s":{"type":"object","additionalProperties":false,"properties":{"k":{"type":"string"}}},
	    "empty":{"type":"object","additionalProperties":false},
	    "list":{"type":"array","items":{"type":"object","additionalProperties":true}},
	    "either":{"anyOf":[{"type":"object","additionalProperties":{}}]}
	  },
	  "$defs":{"d":{"type":"object","additionalProperties":{"type":"string"}}}
	}`
	var s map[string]any
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	nullableMaps(s, true)
	// MCP requires an object result, so even a map-shaped root stays non-nullable.
	mapRoot := map[string]any{"type": "object", "additionalProperties": map[string]any{}}
	nullableMaps(mapRoot, true)

	props := s["properties"].(map[string]any)
	m := props["m"].(map[string]any)
	nullable, object := []any{"null", "object"}, "object"
	for _, tc := range []struct {
		name string
		got  any
		want any
	}{
		{"root", s["type"], object},
		{"map root", mapRoot["type"], object},
		{"struct", props["s"].(map[string]any)["type"], object},
		{"empty struct", props["empty"].(map[string]any)["type"], object},
		{"map", m["type"], nullable},
		{"map of maps", m["additionalProperties"].(map[string]any)["type"], nullable},
		{"array items", props["list"].(map[string]any)["items"].(map[string]any)["type"], nullable},
		{"anyOf branch", props["either"].(map[string]any)["anyOf"].([]any)[0].(map[string]any)["type"], nullable},
		{"$defs map", s["$defs"].(map[string]any)["d"].(map[string]any)["type"], nullable},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: type = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
}

func TestServedOutputSchemasAcceptNullMaps(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatalf("dumpTools: %v", err)
	}
	var out struct {
		Tools []struct {
			Name         string             `json:"name"`
			OutputSchema *jsonschema.Schema `json:"outputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, tool := range out.Tools {
		if tool.Name != "get_alerts" {
			continue
		}
		resolved, err := tool.OutputSchema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		// The alerts API sends null for empty maps; structs and the root stay non-null.
		const doc = `{"timestamp":1,"window":900,"alert_rules":[{"alert_group_id":"","alert_group_name":"","rule_id":"r","rule_name":"n","state":"firing","severity":"","rule_type":"","last_fired_at":0,"since":0,"rule_properties":null,"claim":null,
			"alerts":[{"state":"firing","label_hash":"","annotations":null,"group_labels":null,"metric_degradation":0,"current_value":0,"last_fired_at":0,"since":0}]}]}`
		var value any
		if err := json.Unmarshal([]byte(doc), &value); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(value); err != nil {
			t.Fatalf("get_alerts output schema rejects null maps: %v", err)
		}
		if err := resolved.Validate(nil); err == nil {
			t.Fatal("get_alerts output schema accepts a null root")
		}
		return
	}
	t.Fatal("get_alerts not served")
}
