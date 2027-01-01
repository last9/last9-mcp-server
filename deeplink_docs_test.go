package main

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"last9-mcp/internal/deeplink"
)

// TestReadmeDeepLinkTargetsMatchCatalog keeps the README /open/v1 target table
// in step with the embedded catalog, so a newly required parameter cannot stay
// documented as optional.
func TestReadmeDeepLinkTargetsMatchCatalog(t *testing.T) {
	cat, err := deeplink.LoadCatalogV1()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	targetRe := regexp.MustCompile("`([a-z_]+\\.[a-z_]+)`")
	documented := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		cells := strings.Split(line, "|")
		// A table row splits into "", target, required, optional, "".
		if len(cells) != 5 {
			continue
		}
		targetCell, required, optional := cells[1], cells[2], cells[3]
		for _, m := range targetRe.FindAllStringSubmatch(targetCell, -1) {
			spec, ok := cat.Targets[m[1]]
			if !ok {
				continue
			}
			documented[m[1]] = true
			for _, key := range spec.Required {
				field := "`params." + key + "`"
				if key == "service" {
					field = "`service`"
				}
				if !strings.Contains(required, field) {
					t.Errorf("README target %s: required %s missing from Required column", m[1], field)
				}
				if strings.Contains(optional, field) {
					t.Errorf("README target %s: required %s listed as Optional", m[1], field)
				}
			}
		}
	}
	for name := range cat.Targets {
		if !documented[name] {
			t.Errorf("README target table omits %s", name)
		}
	}
}
