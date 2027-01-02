package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestDumpPromptsListsAllPrompts(t *testing.T) {
	var buf bytes.Buffer
	if err := dumpPrompts(&buf); err != nil {
		t.Fatalf("dumpPrompts error: %v", err)
	}
	var out struct {
		Prompts []struct {
			Name      string `json:"name"`
			Arguments []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
			} `json:"arguments"`
		} `json:"prompts"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	names := map[string]bool{}
	for _, p := range out.Prompts {
		names[p.Name] = true
	}
	for _, want := range []string{
		"scoped-log-attribute-discovery", "exception-root-cause-investigation",
		"create_dashboard_guide", "dashboard_examples", "query_guide",
		"investigate-latency-spike", "diagnose-error-rate", "analyze-slow-queries", "on-call-runbook",
		"author-alert", "rum-setup", "frontend-performance-investigation", "otel-instrumentation-audit",
	} {
		if !names[want] {
			t.Errorf("dump-prompts missing prompt %q", want)
		}
	}
	if len(out.Prompts) < 13 {
		t.Errorf("expected >= 13 prompts, got %d", len(out.Prompts))
	}
	// Prompt names must be unique — AddPrompt is last-wins on a duplicate Name,
	// which would silently drop a workflow.
	seen := map[string]bool{}
	for _, p := range out.Prompts {
		if seen[p.Name] {
			t.Errorf("duplicate prompt name %q", p.Name)
		}
		seen[p.Name] = true
	}
	// Spot-check that a parameterized prompt advertises a required arg.
	for _, p := range out.Prompts {
		if p.Name == "investigate-latency-spike" {
			hasReqService := false
			for _, a := range p.Arguments {
				if a.Name == "service" && a.Required {
					hasReqService = true
				}
			}
			if !hasReqService {
				t.Error("investigate-latency-spike must advertise required arg 'service'")
			}
		}
		if p.Name == "author-alert" {
			hasReqGoal := false
			for _, a := range p.Arguments {
				if a.Name == "goal" && a.Required {
					hasReqGoal = true
				}
			}
			if !hasReqGoal {
				t.Error("author-alert must advertise required arg 'goal'")
			}
		}
	}
}
