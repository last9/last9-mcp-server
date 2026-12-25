package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"last9-mcp/internal/toolsets"
	agentskills "last9-mcp/skills"
)

var backtickedIdentifierPattern = regexp.MustCompile("`([a-z][a-z0-9_]*)`")

// servedToolArguments maps each served tool to its input property names.
func servedToolArguments(t *testing.T) map[string]map[string]bool {
	t.Helper()
	var buf bytes.Buffer
	if err := dumpTools(&buf, toolsets.Filter{}); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	args := make(map[string]map[string]bool, len(out.Tools))
	for _, tool := range out.Tools {
		args[tool.Name] = make(map[string]bool, len(tool.InputSchema.Properties))
		for name := range tool.InputSchema.Properties {
			args[tool.Name][name] = true
		}
	}
	return args
}

// stepToolArguments maps each tool a step calls to the served arguments named
// after it; "`a` and `b` with `x`" passes `x` to both. Identifiers no served
// tool accepts (prose like `exception` events) are not arguments.
func stepToolArguments(step string, served map[string]map[string]bool) map[string][]string {
	known := map[string]bool{}
	for _, args := range served {
		for name := range args {
			known[name] = true
		}
	}
	type call struct {
		tool       string
		start, end int
		args       []string
	}
	var calls []call
	for _, loc := range backtickedIdentifierPattern.FindAllStringSubmatchIndex(step, -1) {
		name := step[loc[2]:loc[3]]
		if _, ok := served[name]; ok {
			calls = append(calls, call{tool: name, start: loc[0], end: loc[1]})
			continue
		}
		if known[name] && len(calls) > 0 {
			calls[len(calls)-1].args = append(calls[len(calls)-1].args, name)
		}
	}
	result := map[string][]string{}
	for i := len(calls) - 1; i >= 0; i-- {
		c := calls[i]
		if len(c.args) == 0 && i+1 < len(calls) && step[c.end:calls[i+1].start] == " and " {
			c.args = calls[i+1].args
			calls[i] = c
		}
		result[c.tool] = append(result[c.tool], c.args...)
	}
	return result
}

// otelAuditLiveSteps returns the numbered steps of the audit's live checks.
func otelAuditLiveSteps(t *testing.T) []string {
	t.Helper()
	body, err := agentskills.Body("otel-instrumentation-audit/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(body, "## 3. Check what Last9 received")
	if !ok {
		t.Fatal("audit skill has no live-check section")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	var steps []string
	for _, line := range strings.Split(section, "\n") {
		if regexp.MustCompile(`^\d+\. `).MatchString(line) {
			steps = append(steps, line)
		}
	}
	if len(steps) == 0 {
		t.Fatal("audit skill lists no live-check steps")
	}
	return steps
}

func TestOTelAuditStepsPassOnlyArgumentsTheToolAccepts(t *testing.T) {
	served := servedToolArguments(t)
	for _, step := range otelAuditLiveSteps(t) {
		for tool, args := range stepToolArguments(step, served) {
			for _, arg := range args {
				if !served[tool][arg] {
					t.Errorf("step passes %q to %s, which does not accept it: %s", arg, tool, step)
				}
			}
		}
	}
}

// A tool called without its environment argument reads every environment
// mixed together, so the audit would judge the wrong one. Most tools name it
// env; get_trace_waterfall names it environment.
func TestOTelAuditStepsPassEnvWhereTheToolAcceptsIt(t *testing.T) {
	served := servedToolArguments(t)
	for _, step := range otelAuditLiveSteps(t) {
		for tool, args := range stepToolArguments(step, served) {
			passed := " " + strings.Join(args, " ") + " "
			for _, name := range []string{"env", "environment"} {
				if served[tool][name] && !strings.Contains(passed, " "+name+" ") {
					t.Errorf("step calls %s, which accepts %s, without passing it: %s", tool, name, step)
				}
			}
		}
	}
}

// Each case is setup advice checked against a real app on current OTel
// releases (#952 review): following the old text stopped export or did nothing.
func TestOTelAuditSetupAdviceWorksOnCurrentReleases(t *testing.T) {
	var docs strings.Builder
	for _, path := range []string{"otel-instrumentation-audit/SKILL.md", "otel-instrumentation-audit/references/languages.md"} {
		body, err := agentskills.Body(path)
		if err != nil {
			t.Fatal(err)
		}
		docs.WriteString(body)
	}
	text := docs.String()
	for _, tc := range []struct{ why, absent, present string }{
		{"Python: setting the variable to true turns log export off on SDK 1.46+", "OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED=true", "must be unset"},
		{"Java agent 2.x ignores http/dup, so the Collector is the fix", "`http/dup,database/dup` emits both", "agent 2.x emits only the new HTTP names"},
		{"Node instrumentation-http ignores http/dup", "reads `OTEL_SEMCONV_STABILITY_OPT_IN=http/dup`", "@opentelemetry/instrumentation-http"},
		{"Java agent 2.x rejects a gRPC endpoint without a scheme", "a `host:443` address", "https://otlp.last9.io:443"},
		{"Node ESM needs the loader hook", "", "--experimental-loader=@opentelemetry/instrumentation/hook.mjs"},
		{"Java agents send %20 literally; a plain space works", "%20", ""},
	} {
		if tc.absent != "" && strings.Contains(text, tc.absent) {
			t.Errorf("%s: skill still says %q", tc.why, tc.absent)
		}
		if tc.present != "" && !strings.Contains(text, tc.present) {
			t.Errorf("%s: skill does not say %q", tc.why, tc.present)
		}
	}
}

func TestOTelAuditStepsBoundAndConvertTraceReads(t *testing.T) {
	steps := strings.Join(otelAuditLiveSteps(t), "\n")
	served := servedToolArguments(t)
	waterfall := stepToolArguments(steps, served)["get_trace_waterfall"]
	// An unbounded waterfall of a busy trace runs past 100 KB.
	if !strings.Contains(strings.Join(waterfall, " "), "max_spans") {
		t.Error("audit reads get_trace_waterfall without max_spans")
	}
	// get_service_traces returns Unix seconds; timestamp_iso takes RFC 3339.
	if !strings.Contains(steps, "RFC 3339") {
		t.Error("audit does not say to convert the trace timestamp to RFC 3339 for timestamp_iso")
	}
}
