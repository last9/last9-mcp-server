package workflows

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"text/template"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type workflowTemplateKey struct {
	name string
	tmpl string
}

var (
	workflowTemplateCache sync.Map
	loadWorkflowPartials  = sync.OnceValues(func() (*template.Template, error) {
		t, err := template.New("workflow-partials").Option("missingkey=zero").Parse(prompts.WorkflowPartials)
		if err != nil {
			return nil, fmt.Errorf("parse workflow partials: %w", err)
		}
		return t, nil
	})
)

func parseWorkflowTemplate(name, tmpl string) (*template.Template, error) {
	key := workflowTemplateKey{name: name, tmpl: tmpl}
	if cached, ok := workflowTemplateCache.Load(key); ok {
		return cached.(*template.Template), nil
	}
	base, err := loadWorkflowPartials()
	if err != nil {
		return nil, err
	}
	t, err := base.Clone()
	if err != nil {
		return nil, fmt.Errorf("parse workflow partials: %w", err)
	}
	t, err = t.New(name).Parse(tmpl)
	if err != nil {
		return nil, fmt.Errorf("parse %s template: %w", name, err)
	}
	actual, _ := workflowTemplateCache.LoadOrStore(key, t)
	return actual.(*template.Template), nil
}

// renderWorkflow errors if any Required arg is blank, then renders the embedded
// text/template body with the string args into one user message. Optional args
// are gated with {{if .env}}...{{end}}; missing keys render empty. Every
// template can call the defines in prompts.WorkflowPartials.
func renderWorkflow(name, description, tmpl string, args map[string]string, declared []*mcp.PromptArgument) (*mcp.GetPromptResult, error) {
	for _, a := range declared {
		if a.Required && strings.TrimSpace(args[a.Name]) == "" {
			return nil, fmt.Errorf("required argument %q is missing", a.Name)
		}
	}
	t, err := parseWorkflowTemplate(name, tmpl)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := t.Execute(&buf, args); err != nil {
		return nil, fmt.Errorf("render %s template: %w", name, err)
	}
	return &mcp.GetPromptResult{
		Description: description,
		Messages: []*mcp.PromptMessage{
			{Role: "user", Content: &mcp.TextContent{Text: buf.String()}},
		},
	}, nil
}
