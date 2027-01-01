package skills

import (
	"bytes"
	"fmt"
	pathpkg "path"
	"strings"
	"sync"
	"text/template"
)

var renderValues = map[string]string{
	"alert_group":  "<alert_group>",
	"app":          "<app>",
	"dashboard_id": "<dashboard_id>",
	"db_system":    "<db_system>",
	"env":          "<env>",
	"framework":    "<framework>",
	"goal":         "<goal>",
	"host":         "<host>",
	"panel":        "<panel>",
	"service":      "<service>",
	"symptom":      "<symptom>",
	"time":         "<time>",
	"vital":        "<vital>",
}

var optionalRenderValues = map[string][]string{
	"analyze-slow-queries":               {"db_system", "host"},
	"author-alert":                       {"alert_group", "dashboard_id", "panel"},
	"diagnose-error-rate":                {"env"},
	"frontend-performance-investigation": {"env", "vital"},
	"investigate-latency-spike":          {"env"},
	"on-call-runbook":                    {"env", "service"},
	"otel-instrumentation-audit":         {"env", "service"},
	"rum-setup":                          {"app", "env", "framework"},
}

var loadPartialsTemplate = sync.OnceValues(func() (*template.Template, error) {
	partials, err := Files.ReadFile("scoped-log-attribute-discovery/references/partials.md")
	if err != nil {
		return nil, fmt.Errorf("read skill partials: %w", err)
	}
	tmpl, err := template.New("skill-partials").Option("missingkey=zero").Parse(string(partials))
	if err != nil {
		return nil, fmt.Errorf("parse skill partials: %w", err)
	}
	return tmpl, nil
})

type renderer struct {
	path string
	tmpl *template.Template
	seen map[string]bool
}

func Render(path string, contents []byte) ([]byte, error) {
	partialsTmpl, err := loadPartialsTemplate()
	if err != nil {
		return nil, err
	}
	base, err := partialsTmpl.Clone()
	if err != nil {
		return nil, fmt.Errorf("parse skill partials: %w", err)
	}
	tmpl, err := base.New(path).Parse(string(contents))
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	r := renderer{path: path, tmpl: tmpl}
	rendered, err := r.render(renderValues)
	if err != nil || !strings.HasSuffix(path, "/SKILL.md") {
		return rendered, err
	}
	r.seen = make(map[string]bool)
	for _, line := range strings.Split(string(rendered), "\n") {
		r.seen[line] = true
	}
	var alternatives strings.Builder
	for _, key := range optionalRenderValues[pathpkg.Base(pathpkg.Dir(path))] {
		variant := cloneValues(renderValues)
		variant[key] = ""
		if err := r.appendVariant(&alternatives, variant); err != nil {
			return nil, err
		}
	}
	for _, symptom := range []string{"latency", "errors", "database"} {
		variant := cloneValues(renderValues)
		variant["symptom"] = symptom
		if err := r.appendVariant(&alternatives, variant); err != nil {
			return nil, err
		}
	}
	if alternatives.Len() > 0 {
		rendered = append(rendered, []byte("\nAdditional rendered branches:\n")...)
		rendered = append(rendered, alternatives.String()...)
	}
	return rendered, nil
}

func (r renderer) render(values map[string]string) ([]byte, error) {
	var rendered bytes.Buffer
	if err := r.tmpl.Execute(&rendered, values); err != nil {
		return nil, fmt.Errorf("render %s: %w", r.path, err)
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

func (r renderer) appendVariant(out *strings.Builder, values map[string]string) error {
	rendered, err := r.render(values)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(rendered), "\n") {
		if line == "" || r.seen[line] {
			continue
		}
		r.seen[line] = true
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return nil
}
