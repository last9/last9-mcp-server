package logs

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"last9-mcp/internal/prompts"
)

// The description's exhaustive bare-field list must match what the validator
// accepts: a missing column tells agents to wrap it as an attribute, which
// queries the wrong field (e.g. TraceId for log-to-trace correlation).
func TestGetLogsDescriptionBareFieldsMatchValidator(t *testing.T) {
	m := regexp.MustCompile(`Bare ONLY: ([A-Za-z/]+)\.`).FindStringSubmatch(prompts.GetLogsDescription)
	if m == nil {
		t.Fatal("GetLogsDescription must list the bare log fields as `Bare ONLY: A/B/….`")
	}
	documented := strings.Split(m[1], "/")
	slices.Sort(documented)
	accepted := slices.Clone(canonicalLogFields)
	slices.Sort(accepted)
	if !slices.Equal(documented, accepted) {
		t.Errorf("GetLogsDescription bare fields = %v, validator accepts %v", documented, accepted)
	}
}
