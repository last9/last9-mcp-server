package remapping

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"last9-mcp/internal/prompts"
)

var logsExtractExample = regexp.MustCompile("`(\\{\"rule_type\":\"logs_extract\"[^`]*\\})`")

// Agents copy the description's example verbatim, so it must be a call the tool accepts.
func TestAddRemappingRuleDescriptionLogsExtractExampleIsValid(t *testing.T) {
	m := logsExtractExample.FindStringSubmatch(prompts.AddRemappingRuleDescription)
	if m == nil {
		t.Fatal("add_remapping_rule description has no logs_extract JSON example")
	}
	dec := json.NewDecoder(strings.NewReader(m[1]))
	dec.DisallowUnknownFields()
	var args AddRemappingRuleArgs
	if err := dec.Decode(&args); err != nil {
		t.Fatalf("logs_extract example %s does not decode into AddRemappingRuleArgs: %v", m[1], err)
	}
	if err := validateAddRemappingRuleArgs(args); err != nil {
		t.Fatalf("logs_extract example %s is rejected: %v", m[1], err)
	}
}

// Agents sent `precondition` when the prose said "precondition"; name the schema field exactly.
func TestAddRemappingRuleDescriptionNamesPreconditionsArgument(t *testing.T) {
	if !strings.Contains(prompts.AddRemappingRuleDescription, "Optional `preconditions`") {
		t.Fatal("add_remapping_rule description must name the optional `preconditions` argument as the schema spells it")
	}
}
