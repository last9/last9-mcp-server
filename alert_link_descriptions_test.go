package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"last9-mcp/internal/toolsets"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestServedAlertDescriptionsDocumentResultLinks(t *testing.T) {
	for _, spec := range []string{"all", "alerts"} {
		t.Run(spec, func(t *testing.T) {
			allowed, err := toolsets.Parse(spec)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := dumpTools(&buf, toolsets.Filter{Tools: allowed}); err != nil {
				t.Fatal(err)
			}
			var out struct {
				Tools []*mcp.Tool `json:"tools"`
			}
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			descriptions := make(map[string]string)
			for _, tool := range out.Tools {
				descriptions[tool.Name] = tool.Description
			}
			for _, name := range []string{"create_alert", "update_alert", "patch_alert", "create_alert_from_chart", "create_kpi", "create_alert_group"} {
				t.Run(name, func(t *testing.T) {
					want := []string{"_meta.reference_url", "_meta.links", "Open alert", "Open group", "saved rule", "only when the API supplies a group name"}
					switch name {
					case "create_kpi":
						want = []string{"_meta.reference_url", "_meta.links", "Open alert group", "groups index"}
					case "create_alert_group":
						want = []string{"_meta.reference_url", "_meta.links", "Open alert group", "filtered to this group"}
					}
					for _, phrase := range want {
						if !strings.Contains(descriptions[name], phrase) {
							t.Errorf("%s description missing %q", name, phrase)
						}
					}
				})
			}
		})
	}
}

func TestServedUpdateAlertDescriptionDocumentsOnNoDataOmission(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, tool := range tools {
		if tool.Name != "update_alert" {
			continue
		}
		for _, phrase := range []string{"`on_no_data`", "omission preserves", "empty string clears"} {
			if !strings.Contains(tool.Description, phrase) {
				t.Errorf("update_alert description missing %q", phrase)
			}
		}
		return
	}
	t.Fatal("update_alert is not served")
}
