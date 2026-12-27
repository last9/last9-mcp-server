package main

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// logIndexFormRule pins every surface that teaches log index syntax to the
// forms internal/logindex resolves: qualified prefixes carry names (UUID-shaped
// values are treated as IDs), and only physical:/rehydration: take any ID.
var logIndexFormRule = struct {
	required  []string
	forbidden []string
}{
	required:  []string{"physical_index:<name>", "rehydration_index:<block", "physical:<id>", "rehydration:<id>", "UUID"},
	forbidden: []string{"<name_or_id>", "<block_name_or_id>"},
}

// logIndexIDTools are the tools whose index schema documents the ID forms.
// Other log tools advertise names only, which the forbidden list still covers.
var logIndexIDTools = map[string]bool{
	"get_logs":                        true,
	"get_service_logs":                true,
	"get_log_attributes":              true,
	"get_log_attributes_for_pipeline": true,
	"get_log_patterns":                true,
	"get_emerging_log_patterns":       true,
}

func checkLogIndexFormsRequired(t *testing.T, surface, text string) {
	t.Helper()
	for _, want := range logIndexFormRule.required {
		if !strings.Contains(text, want) {
			t.Errorf("%s: missing %q", surface, want)
		}
	}
}

func checkLogIndexFormsForbidden(t *testing.T, surface, text string) {
	t.Helper()
	for _, bad := range logIndexFormRule.forbidden {
		if strings.Contains(text, bad) {
			t.Errorf("%s: advertises %q, but only physical:<id> and rehydration:<id> resolve non-UUID IDs", surface, bad)
		}
	}
}

func TestLogIndexFormsMatchResolver(t *testing.T) {
	tools, _ := servedSurface(t)
	documented := 0
	for _, tool := range tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Description string `json:"description"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		index, ok := schema.Properties["index"]
		if !ok {
			continue
		}
		surface := tool.Name + " index schema"
		checkLogIndexFormsForbidden(t, surface, index.Description)
		if logIndexIDTools[tool.Name] {
			documented++
			checkLogIndexFormsRequired(t, surface, index.Description)
		}
	}
	if documented != len(logIndexIDTools) {
		t.Errorf("found %d of %d ID-resolving log tool index schemas", documented, len(logIndexIDTools))
	}

	references := []string{
		"skills/last9-query-languages/references/logjson.md",
		"skills/last9-query-languages/references/service_logs.md",
	}
	err := filepath.WalkDir("plugins", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, "last9-query-languages/references/logjson.md") ||
			strings.HasSuffix(path, "last9-query-languages/references/service_logs.md") {
			references = append(references, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range references {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		checkLogIndexFormsRequired(t, path, string(body))
		checkLogIndexFormsForbidden(t, path, string(body))
	}
}
