package main

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

func envAliasPair(schema *jsonschema.Schema) (canonical, alias string, ok bool) {
	if schema == nil || schema.Properties == nil {
		return "", "", false
	}
	_, hasEnv := schema.Properties["env"]
	_, hasEnvironment := schema.Properties["environment"]
	switch {
	case hasEnv && !hasEnvironment:
		return "env", "environment", true
	case hasEnvironment && !hasEnv:
		return "environment", "env", true
	default:
		return "", "", false
	}
}

func normalizeEnvAlias(canonical, alias string, args json.RawMessage) json.RawMessage {
	if canonical == "" || alias == "" {
		return args
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return args
	}
	aliasRaw, hasAlias := obj[alias]
	if !hasAlias {
		return args
	}
	aliasStr, aliasIsString := aliasRaw.(string)
	if !aliasIsString {
		return args
	}
	if canonRaw, hasCanon := obj[canonical]; hasCanon {
		if canonStr, ok := canonRaw.(string); ok && strings.TrimSpace(canonStr) != "" {
			delete(obj, alias)
		} else if canonRaw == nil || ok {
			obj[canonical] = aliasStr
			delete(obj, alias)
		}
	} else {
		obj[canonical] = aliasStr
		delete(obj, alias)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return args
	}
	return out
}
