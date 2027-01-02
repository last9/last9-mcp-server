package traces

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"

	jsonschema "github.com/google/jsonschema-go/jsonschema"

	"last9-mcp/contracts"
)

// A body carrying this must satisfy contracts/investigation-evidence-v1.schema.json.
const investigationEvidenceVersion = "investigation-evidence/v1"

// readEvidenceEnvelope returns the top-level fields of a body that is forwarded
// verbatim, once it is schema-valid. Keys are read exactly: a struct decode would
// also accept "CONTRACT_VERSION", which a client reading "contract_version" never sees.
func readEvidenceEnvelope(body []byte, analysisVersion string) (map[string]json.RawMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, newTraceInvalidResponseError(err)
	}
	if err := checkUniqueKeys(json.NewDecoder(bytes.NewReader(body))); err != nil {
		return nil, newTraceInvalidResponseError(err)
	}
	for _, field := range [][2]string{{"contract_version", investigationEvidenceVersion}, {"analysis_version", analysisVersion}} {
		key, want := field[0], field[1]
		var got string
		_ = json.Unmarshal(top[key], &got) // absent or non-string leaves got empty
		if got != want {
			return nil, newTraceInvalidResponseError(fmt.Errorf("expected %s %q, got %q", key, want, got))
		}
	}
	if err := validateEvidenceSchema(body); err != nil {
		return nil, newTraceInvalidResponseError(err)
	}
	return top, nil
}

var (
	evidenceSchema          = sync.OnceValues(func() (*jsonschema.Resolved, error) { return resolveSchema(contracts.InvestigationEvidenceV1Schema) })
	deviationDataSchema     = sync.OnceValues(func() (*jsonschema.Resolved, error) { return resolveSchema(contracts.TraceAttributeDeviationsV1Schema) })
	waterfallResponseSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) { return resolveSchema(contracts.TraceWaterfallV1Schema) })
)

func resolveSchema(body []byte) (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(body, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(nil)
}

// validateEvidenceSchema holds the whole envelope, nested fields and array items
// included, to the published schema. Map keys match exactly, and checkUniqueKeys
// has already ruled out a duplicate shadowing the value validated here.
func validateEvidenceSchema(body []byte) error {
	return validateSchema(evidenceSchema, body)
}

func validateSchema(resolve func() (*jsonschema.Resolved, error), body []byte) error {
	schema, err := resolve()
	if err != nil {
		return fmt.Errorf("contract schema: %w", err)
	}
	var instance any
	if err := json.Unmarshal(body, &instance); err != nil {
		return err
	}
	return schema.Validate(instance)
}

// checkUniqueKeys fails on any object repeating a key. encoding/json keeps the
// last duplicate, so a first-key parser downstream could read a value never checked.
func checkUniqueKeys(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := keyTok.(string)
			if seen[key] {
				return fmt.Errorf("duplicate key %q", key)
			}
			seen[key] = true
			if err := checkUniqueKeys(dec); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for dec.More() {
			if err := checkUniqueKeys(dec); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // the closing delimiter
	return err
}
