package skills

import (
	"bytes"
	"fmt"
	pathpkg "path"
	"strings"
	"text/template"
)

var renderValues = map[string]string{
	"alert_group":  "<alert_group>",
	"dashboard_id": "<dashboard_id>",
	"db_system":    "<db_system>",
	"env":          "<env>",
	"goal":         "<goal>",
	"host":         "<host>",
	"panel":        "<panel>",
	"service":      "<service>",
	"symptom":      "<symptom>",
	"time":         "<time>",
}

var optionalRenderValues = map[string][]string{
	"analyze-slow-queries":      {"db_system", "host"},
	"author-alert":              {"alert_group", "dashboard_id", "panel"},
	"diagnose-error-rate":       {"env"},
	"investigate-latency-spike": {"env"},
	"on-call-runbook":           {"env", "service"},
}

func Render(path string, contents []byte) ([]byte, error) {
	partials, err := Files.ReadFile("scoped-log-attribute-discovery/references/partials.md")
	if err != nil {
		return nil, fmt.Errorf("read skill partials: %w", err)
	}
	rendered, err := renderTemplate(path, contents, partials, renderValues)
	if err != nil || !strings.HasSuffix(path, "/SKILL.md") {
		return rendered, err
	}
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(rendered), "\n") {
		seen[line] = true
	}
	var alternatives strings.Builder
	for _, key := range optionalRenderValues[pathpkg.Base(pathpkg.Dir(path))] {
		variant := cloneValues(renderValues)
		variant[key] = ""
		if err := appendVariant(&alternatives, seen, path, contents, partials, variant); err != nil {
			return nil, err
		}
	}
	for _, symptom := range []string{"latency", "errors", "database"} {
		variant := cloneValues(renderValues)
		variant["symptom"] = symptom
		if err := appendVariant(&alternatives, seen, path, contents, partials, variant); err != nil {
			return nil, err
		}
	}
	if alternatives.Len() > 0 {
		rendered = append(rendered, []byte("\nAdditional rendered branches:\n")...)
		rendered = append(rendered, alternatives.String()...)
	}
	return rendered, nil
}

func renderTemplate(path string, contents, partials []byte, values map[string]string) ([]byte, error) {
	tmpl, err := template.New(path).Option("missingkey=zero").Parse(string(partials))
	if err != nil {
		return nil, fmt.Errorf("parse skill partials: %w", err)
	}
	tmpl, err = tmpl.Parse(string(contents))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, values); err != nil {
		return nil, fmt.Errorf("render %s: %w", path, err)
	}
	return rendered.Bytes(), nil
}

func cloneValues(values map[string]string) map[string]string {
	clone := make(map[string]string, len(values))
	for key, value := range values {
		clone[key] = value
	}
	return clone
}

func appendVariant(out *strings.Builder, seen map[string]bool, path string, contents, partials []byte, values map[string]string) error {
	rendered, err := renderTemplate(path, contents, partials, values)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(rendered), "\n") {
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return nil
}
