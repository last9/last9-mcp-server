package prompts_test

import (
	"strings"
	"testing"

	"last9-mcp/internal/prompts"
)

// Tool descriptions sit at their byte budgets, so the name resolution contract
// lives in the reference manuals the descriptions link to.

func TestServiceReferencesExplainNameResolution(t *testing.T) {
	for name, reference := range map[string]string{"logjson": prompts.LogjsonReference, "tracejson": prompts.TracejsonReference, "service_logs": prompts.ServiceLogsReference} {
		for _, phrase := range []string{"## Name resolution", "closest match", "candidates without measurements", "discovery failures remain errors"} {
			if !strings.Contains(reference, phrase) {
				t.Errorf("%s omits %q", name, phrase)
			}
		}
	}
}

func TestMetricReferenceExplainsNameResolution(t *testing.T) {
	for _, phrase := range []string{"## Name resolution", "single metric selector", "closest match", "candidates without measurements", "Compound expressions", "Failed discovery is an error"} {
		if !strings.Contains(prompts.MetricsReference, phrase) {
			t.Errorf("metrics reference omits %q", phrase)
		}
	}
}

func TestInvestigationReferenceExplainsNameResolution(t *testing.T) {
	if !strings.Contains(prompts.InvestigationReference, "## Automatic name resolution") {
		t.Error("investigation reference omits the automatic name resolution section")
	}
}
