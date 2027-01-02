package main

import (
	"os"
	"strings"
	"testing"

	"last9-mcp/internal/toolsets"
)

// TestDocsListEveryToolset keeps the public valid-value lists in step with
// toolsets.ValidNames, so a new toolset cannot ship undocumented.
func TestDocsListEveryToolset(t *testing.T) {
	cases := []struct{ file, marker string }{
		{"README.md", "| `LAST9_TOOLSETS`"},
		{"README.md", "Named packs:"},
		{"AGENTS.md", "Comma-separated:"},
	}
	for _, c := range cases {
		raw, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		i := strings.Index(text, c.marker)
		if i < 0 {
			t.Fatalf("%s: marker %q not found", c.file, c.marker)
		}
		// The list follows the marker; AGENTS.md wraps it onto the next line.
		list := text[i:]
		if end := strings.Index(list, "`all`"); end >= 0 {
			list = list[:end+len("`all`")]
		}
		for _, name := range toolsets.ValidNames() {
			if !strings.Contains(list, "`"+name+"`") {
				t.Errorf("%s list after %q omits toolset %q", c.file, c.marker, name)
			}
		}
	}
}
