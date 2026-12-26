package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Models sometimes quote integer ids ({"channel_id": "42"}) and the SDK validates
// arguments strictly before a handler runs, so such strings become numbers first.
// The SDK also round-trips arguments through float64, so an integer under a property
// that accepts strings too is passed as a string, keeping 19-digit values exact.
func isIntegerString(s string) bool {
	if len(s) == 0 {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		i = 1
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var integerCoercionExclusions = map[string]map[string]bool{
	"get_alerts": {"limit": true},
}

// inputSchemaFor returns the schema the SDK validates a tool's arguments against: the
// tool's own, else the one it infers from In.
func inputSchemaFor[In any](tool *mcp.Tool) (*jsonschema.Schema, error) {
	switch s := tool.InputSchema.(type) {
	case *jsonschema.Schema:
		return s, nil
	case nil:
		rt := reflect.TypeFor[In]()
		if rt == reflect.TypeFor[any]() {
			return &jsonschema.Schema{Type: "object"}, nil
		}
		if rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		return jsonschema.ForType(rt, &jsonschema.ForOptions{})
	default:
		data, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			return nil, err
		}
		return &schema, nil
	}
}

// coerceIntegerArguments returns args with every number-like string under an integer
// schema replaced by its number, and every integer under an integer-or-string schema
// replaced by its digits. Anything it cannot read passes through unchanged for
// the SDK to reject.
func coerceIntegerArguments(schema *jsonschema.Schema, args json.RawMessage) json.RawMessage {
	return coerceIntegerArgumentsExcept(schema, args, nil)
}

func coerceIntegerArgumentsExcept(schema *jsonschema.Schema, args json.RawMessage, excluded map[string]bool) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return args
	}
	coerced, changed := coerceIntegerStringsExcept(schema, value, excluded)
	if !changed {
		return args
	}
	out, err := json.Marshal(coerced)
	if err != nil {
		return args
	}
	return out
}

func coerceIntegerStrings(schema *jsonschema.Schema, value any) (any, bool) {
	return coerceIntegerStringsExcept(schema, value, nil)
}

func coerceIntegerStringsExcept(schema *jsonschema.Schema, value any, excluded map[string]bool) (any, bool) {
	if schema == nil {
		return value, false
	}
	switch v := value.(type) {
	case string:
		if !acceptsOnlyInteger(schema) || !isIntegerString(v) {
			return value, false
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return value, false
		}
		return n, true
	case json.Number:
		if !acceptsIntegerAndString(schema) || !isIntegerString(string(v)) {
			return value, false
		}
		return string(v), true
	case map[string]any:
		changed := false
		for key, item := range v {
			if excluded[key] {
				continue
			}
			if coerced, ok := coerceIntegerStringsExcept(schema.Properties[key], item, nil); ok {
				v[key], changed = coerced, true
			}
		}
		return v, changed
	case []any:
		changed := false
		for i, item := range v {
			if coerced, ok := coerceIntegerStringsExcept(schema.Items, item, nil); ok {
				v[i], changed = coerced, true
			}
		}
		return v, changed
	}
	return value, false
}

// acceptsOnlyInteger reports whether schema admits integers but not strings, so a
// string value is certain to fail validation and safe to coerce.
func acceptsOnlyInteger(schema *jsonschema.Schema) bool {
	types := schema.Types
	if schema.Type != "" {
		types = append([]string{schema.Type}, types...)
	}
	return slices.Contains(types, "integer") && !slices.Contains(types, "string")
}

func acceptsIntegerAndString(schema *jsonschema.Schema) bool {
	return slices.Contains(schema.Types, "integer") && slices.Contains(schema.Types, "string")
}

func hasIntegerProperty(schema *jsonschema.Schema) bool {
	if schema == nil {
		return false
	}
	if acceptsOnlyInteger(schema) || acceptsIntegerAndString(schema) || hasIntegerProperty(schema.Items) {
		return true
	}
	for _, prop := range schema.Properties {
		if hasIntegerProperty(prop) {
			return true
		}
	}
	return false
}
