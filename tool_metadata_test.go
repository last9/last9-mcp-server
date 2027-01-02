package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultDescriptionBudget caps a served tool description in bytes. Every
// tools/list carries all descriptions, so each byte costs every session.
const defaultDescriptionBudget = 2500

const (
	defaultServedSizeBudget     = 5600
	catalogSubtotalSizeBudget   = 188500
	serializedCatalogSizeBudget = 227200
)

// descriptionBudgetOverrides lists the tools allowed past the default, each
// near its current size so growth is a reviewed decision. Raise an entry in
// the PR that grows the description, and say why. These and servedSizeBudgets
// are the only description size budgets; add none elsewhere.
var descriptionBudgetOverrides = map[string]int{
	"analyze_change_impact": 2897,
	"get_logs":              3926,
	"get_service_logs":      2742,
	"get_traces":            3156,
}

// servedSizeBudgets allow exceptional definitions above the catalog default.
var servedSizeBudgets = map[string]int{
	"get_logs":   8214,
	"get_traces": 9910,
}

// maxSchemaDepth bounds input schema nesting (root = 1). The dashboard write
// schemas are the deepest; providers truncate or reject deeper ones.
const maxSchemaDepth = 8

var toolNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

var toolNameVerbs = []string{
	"get", "list", "create", "update", "patch", "delete", "add", "validate", "search",
	"describe", "recommend", "acknowledge", "reassign", "mute", "attach", "detach", "analyze", "send", "preview", "set", "run", "explain",
}

// toolNamespaces prefix a verb-first name with the product it reads.
var toolNamespaces = []string{"grafana_"}

// legacyToolNames predate the verb-first rule. Renaming a served tool breaks
// every client that calls it, so they stay; new tools get no exemption.
var legacyToolNames = map[string]bool{
	"did_you_mean":             true,
	"prometheus_range_query":   true,
	"prometheus_instant_query": true,
	"prometheus_label_values":  true,
	"prometheus_labels":        true,
}

var resourceURIPattern = regexp.MustCompile(`last9://[A-Za-z0-9_./-]*[A-Za-z0-9_]`)

var forbiddenRootSchemaKeywords = []string{"anyOf", "oneOf", "allOf", "enum", "const", "not"}

// toolMetadataViolations returns every static metadata rule tool breaks.
// resources is the set of registered resource URIs.
func toolMetadataViolations(tool *mcp.Tool, resources map[string]bool) []string {
	var out []string
	budget := defaultDescriptionBudget
	if b, ok := descriptionBudgetOverrides[tool.Name]; ok {
		budget = b
	}
	if n := len(tool.Description); n > budget {
		out = append(out, fmt.Sprintf("description is %d bytes, budget %d", n, budget))
	}
	servedBudget := defaultServedSizeBudget
	if override, ok := servedSizeBudgets[tool.Name]; ok {
		servedBudget = override
	}
	schemaJSON, err := json.Marshal(tool.InputSchema)
	if err != nil {
		out = append(out, fmt.Sprintf("input schema does not encode: %v", err))
	} else if n := len(tool.Description) + len(schemaJSON); n > servedBudget {
		out = append(out, fmt.Sprintf("description and input schema are %d bytes, served-size budget %d", n, servedBudget))
	}
	for _, uri := range resourceURIPattern.FindAllString(tool.Description, -1) {
		if !resources[uri] {
			out = append(out, fmt.Sprintf("description names unregistered resource %s", uri))
		}
	}
	schema := schemaAsAny(tool.InputSchema)
	root, ok := schema.(map[string]any)
	if !ok || root["type"] != "object" {
		out = append(out, `input schema root must have type "object"`)
	} else {
		for _, keyword := range forbiddenRootSchemaKeywords {
			if _, exists := root[keyword]; exists {
				out = append(out, fmt.Sprintf("input schema root must not use %s", keyword))
			}
		}
	}
	for _, v := range schemaEnumValues(schema) {
		if _, ok := v.(string); !ok {
			out = append(out, fmt.Sprintf("schema enum value %v (%T) is not a string", v, v))
		}
	}
	if d := schemaDepth(schema); d > maxSchemaDepth {
		out = append(out, fmt.Sprintf("schema depth %d exceeds %d", d, maxSchemaDepth))
	}
	if !toolNamePattern.MatchString(tool.Name) {
		out = append(out, fmt.Sprintf("name %q does not match %s", tool.Name, toolNamePattern))
	} else if !legacyToolNames[tool.Name] && !isVerbFirst(tool.Name) {
		out = append(out, fmt.Sprintf("name %q does not start with a verb (%s)", tool.Name, strings.Join(toolNameVerbs, ", ")))
	}
	return out
}

func isVerbFirst(name string) bool {
	for _, ns := range toolNamespaces {
		name = strings.TrimPrefix(name, ns)
	}
	verb, _, _ := strings.Cut(name, "_")
	return slices.Contains(toolNameVerbs, verb)
}

func schemaAsAny(schema any) any {
	if m, ok := schema.(map[string]any); ok {
		return m
	}
	var out any
	raw, _ := json.Marshal(schema)
	_ = json.Unmarshal(raw, &out)
	return out
}

func schemaEnumValues(node any) []any {
	var out []any
	switch n := node.(type) {
	case map[string]any:
		if enum, ok := n["enum"].([]any); ok {
			out = append(out, enum...)
		}
		for key, v := range n {
			if key != "enum" {
				out = append(out, schemaEnumValues(v)...)
			}
		}
	case []any:
		for _, v := range n {
			out = append(out, schemaEnumValues(v)...)
		}
	}
	return out
}

// schemaDepth counts nested subschemas: properties, items and combinators.
func schemaDepth(node any) int {
	s, ok := node.(map[string]any)
	if !ok {
		return 0
	}
	var children []any
	for _, key := range []string{"properties", "patternProperties", "$defs", "definitions"} {
		if m, ok := s[key].(map[string]any); ok {
			for _, child := range m {
				children = append(children, child)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "not", "contains"} {
		if child, ok := s[key].(map[string]any); ok {
			children = append(children, child)
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if list, ok := s[key].([]any); ok {
			children = append(children, list...)
		}
	}
	deepest := 0
	for _, child := range children {
		deepest = max(deepest, schemaDepth(child))
	}
	return 1 + deepest
}

// servedSurface lists the tools and resource URIs of a server registered with
// every toolset, exactly as a client sees them.
func servedSurface(t *testing.T) ([]*mcp.Tool, map[string]bool) {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("last9-mcp-test", "test", last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	registerReferenceResources(server)
	if _, err := registerAllTools(server, testToolRegistrationConfig()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "metadata-test", Version: "test"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	var tools []*mcp.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, tool)
	}
	resources := map[string]bool{}
	for res, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		resources[res.URI] = true
	}
	return tools, resources
}

func TestServedToolMetadata(t *testing.T) {
	tools, resources := servedSurface(t)
	if len(tools) == 0 || len(resources) == 0 {
		t.Fatalf("served %d tools and %d resources", len(tools), len(resources))
	}
	served := map[string]bool{}
	catalogSize := 0
	for _, tool := range tools {
		served[tool.Name] = true
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Errorf("%s: input schema does not encode: %v", tool.Name, err)
			continue
		}
		servedSize := len(tool.Description) + len(schema)
		catalogSize += servedSize
		for _, v := range toolMetadataViolations(tool, resources) {
			t.Errorf("%s: %s", tool.Name, v)
		}
	}
	if catalogSize > catalogSubtotalSizeBudget {
		t.Errorf("tool catalog subtotal is %d bytes, budget %d", catalogSize, catalogSubtotalSizeBudget)
	}
	serializedCatalog, err := json.Marshal(tools)
	if err != nil {
		t.Fatalf("tool catalog does not encode: %v", err)
	}
	if len(serializedCatalog) > serializedCatalogSizeBudget {
		t.Errorf("serialized tool catalog is %d bytes, budget %d", len(serializedCatalog), serializedCatalogSizeBudget)
	}
	// Report sizes from the guard itself, so published numbers match the caps.
	t.Logf("catalog subtotal %d/%d bytes; serialized catalog %d/%d bytes",
		catalogSize, catalogSubtotalSizeBudget, len(serializedCatalog), serializedCatalogSizeBudget)
	for name := range descriptionBudgetOverrides {
		if !served[name] {
			t.Errorf("descriptionBudgetOverrides names %q, which is not served", name)
		}
	}
	for name := range servedSizeBudgets {
		if !served[name] {
			t.Errorf("servedSizeBudgets names %q, which is not served", name)
		}
	}
	for name := range legacyToolNames {
		if !served[name] {
			t.Errorf("legacyToolNames names %q, which is not served", name)
		}
	}
}

func TestToolDescriptionsFitClientCutoff(t *testing.T) {
	const maxDescriptionBytes = 4096
	tools, _ := servedSurface(t)
	for _, tool := range tools {
		if len(tool.Description) > maxDescriptionBytes {
			t.Errorf("%s description is %d bytes, client cutoff %d", tool.Name, len(tool.Description), maxDescriptionBytes)
		}
	}
}

func TestAnthropicToolMetadata(t *testing.T) {
	// Advertise a result size only for tools whose every successful result is
	// capped; get_logs aggregates (matrix/dataframe) bypass the raw-log cap.
	wantResultSize := map[string]int{
		"get_service_logs": 32000,
	}
	wantAlwaysLoad := map[string]bool{
		"get_service_summary": true,
		"get_logs":            true,
		"get_alerts":          true,
		"search_docs":         true,
	}
	tools, _ := servedSurface(t)
	for _, tool := range tools {
		gotResultSize, hasResultSize := tool.Meta["anthropic/maxResultSizeChars"]
		if want, ok := wantResultSize[tool.Name]; ok {
			if gotResultSize != float64(want) && gotResultSize != want {
				t.Errorf("%s max result size = %v, want %d", tool.Name, gotResultSize, want)
			}
			delete(wantResultSize, tool.Name)
		} else if hasResultSize {
			t.Errorf("%s unexpectedly advertises max result size %v", tool.Name, gotResultSize)
		}
		if got, _ := tool.Meta["anthropic/alwaysLoad"].(bool); got != wantAlwaysLoad[tool.Name] {
			t.Errorf("%s alwaysLoad = %v, want %v", tool.Name, got, wantAlwaysLoad[tool.Name])
		}
		delete(wantAlwaysLoad, tool.Name)
	}
	if len(wantResultSize) != 0 || len(wantAlwaysLoad) != 0 {
		t.Fatalf("metadata names not served: result=%v alwaysLoad=%v", wantResultSize, wantAlwaysLoad)
	}
}

func TestGetAlertsServedSchemaLimitsStateValues(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, tool := range tools {
		if tool.Name != "get_alerts" {
			continue
		}
		schema, ok := schemaAsAny(tool.InputSchema).(map[string]any)
		if !ok {
			t.Fatalf("input schema = %#v, want an object", tool.InputSchema)
		}
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("properties = %#v, want an object", schema["properties"])
		}
		state, ok := properties["state"].(map[string]any)
		if !ok {
			t.Fatalf("state schema = %#v, want an object", properties["state"])
		}
		got, ok := state["enum"].([]any)
		if want := []any{"firing", "normal"}; !ok || !slices.Equal(got, want) {
			t.Fatalf("state enum = %v, want %v", got, want)
		}
		return
	}
	t.Fatal("get_alerts is not served")
}

// The ID fields are *string so the handler can reject an explicit "", but the
// served type stays "string": inference's ["null","string"] costs tokens and
// invites null, which the handler would read as an omitted ID.
func TestProfileTraceScopeServedAsString(t *testing.T) {
	tools, _ := servedSurface(t)
	want := map[string]bool{"get_flamegraph": true, "get_top_functions": true, "get_profile_summary": true}
	for _, tool := range tools {
		if !want[tool.Name] {
			continue
		}
		delete(want, tool.Name)
		schema, _ := schemaAsAny(tool.InputSchema).(map[string]any)
		properties, _ := schema["properties"].(map[string]any)
		for _, arg := range []string{"trace_id", "span_id"} {
			prop, _ := properties[arg].(map[string]any)
			if prop["type"] != "string" {
				t.Errorf("%s.%s type = %#v, want \"string\"", tool.Name, arg, prop["type"])
			}
		}
	}
	for name := range want {
		t.Errorf("%s is not served", name)
	}
}

func TestGetAlertsOutputSchemaBoundsClaimMetadata(t *testing.T) {
	tools, _ := servedSurface(t)
	for _, tool := range tools {
		if tool.Name != "get_alerts" {
			continue
		}
		schema := schemaAsMap(t, tool.OutputSchema)
		rule := schema["properties"].(map[string]any)["alert_rules"].(map[string]any)["items"].(map[string]any)
		instances := rule["properties"].(map[string]any)["alerts"].(map[string]any)["items"].(map[string]any)
		for name, claim := range map[string]any{
			"claim summary":  rule["properties"].(map[string]any)["claim_summary"],
			"instance claim": instances["properties"].(map[string]any)["claim"],
		} {
			if got, want := claim, map[string]any{"type": []any{"object", "null"}}; !reflect.DeepEqual(got, want) {
				t.Fatalf("get_alerts %s schema = %#v, want opaque nullable object", name, got)
			}
		}

		// The rule-level claim shipped typed before scoped claims; clients
		// validating against it must keep every published field and requirement.
		claim := rule["properties"].(map[string]any)["claim"].(map[string]any)
		if got, want := claim["type"], []any{"null", "object"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("get_alerts rule claim type = %#v, want %#v", got, want)
		}
		properties, _ := claim["properties"].(map[string]any)
		for _, field := range []string{"owner_user_id", "owner_name", "owner_email", "claimed_by_user_id", "claimed_at", "muted_until"} {
			if _, ok := properties[field]; !ok {
				t.Errorf("get_alerts rule claim lost published field %q", field)
			}
		}
		required, _ := claim["required"].([]any)
		for _, field := range []string{"owner_user_id", "claimed_by_user_id", "claimed_at", "muted_until"} {
			if !slices.Contains(required, any(field)) {
				t.Errorf("get_alerts rule claim no longer requires %q", field)
			}
		}
		return
	}
	t.Fatal("get_alerts is not served")
}

// Each fixture breaks exactly one rule, so a check that stops firing fails here.
func TestToolMetadataViolationsCatchBadFixtures(t *testing.T) {
	resources := map[string]bool{"last9://reference/logjson": true}
	okSchema := map[string]any{"type": "object", "properties": map[string]any{
		"mode": map[string]any{"type": "string", "enum": []any{"a", "b"}},
	}}
	nested := map[string]any{"type": "string"}
	for range maxSchemaDepth {
		nested = map[string]any{"type": "object", "properties": map[string]any{"x": nested}}
	}
	tests := []struct {
		name string
		tool *mcp.Tool
		want string
	}{
		{name: "clean", tool: &mcp.Tool{Name: "get_fixture", Description: "Reads `last9://reference/logjson`.", InputSchema: okSchema}},
		{name: "legacy name", tool: &mcp.Tool{Name: "prometheus_labels", Description: "ok", InputSchema: okSchema}},
		{name: "namespaced verb", tool: &mcp.Tool{Name: "grafana_list_fixtures", Description: "ok", InputSchema: okSchema}},
		{name: "over default budget", tool: &mcp.Tool{Name: "get_fixture", Description: strings.Repeat("x", defaultDescriptionBudget+1), InputSchema: okSchema}, want: "budget 2500"},
		{name: "over override budget", tool: &mcp.Tool{Name: "get_logs", Description: strings.Repeat("x", descriptionBudgetOverrides["get_logs"]+1), InputSchema: okSchema}, want: fmt.Sprintf("budget %d", descriptionBudgetOverrides["get_logs"])},
		{name: "over served-size budget", tool: &mcp.Tool{Name: "get_logs", Description: "ok", InputSchema: map[string]any{"type": "object", "description": strings.Repeat("x", servedSizeBudgets["get_logs"])}}, want: "served-size budget 8214"},
		{name: "unregistered resource", tool: &mcp.Tool{Name: "get_fixture", Description: "See last9://reference/nope.", InputSchema: okSchema}, want: "unregistered resource last9://reference/nope"},
		{name: "non-object root", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "string"}}, want: `root must have type "object"`},
		{name: "root anyOf", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "anyOf": []any{okSchema}}}, want: "root must not use anyOf"},
		{name: "root oneOf", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "oneOf": []any{okSchema}}}, want: "root must not use oneOf"},
		{name: "root allOf", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "allOf": []any{okSchema}}}, want: "root must not use allOf"},
		{name: "root enum", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "enum": []any{"x"}}}, want: "root must not use enum"},
		{name: "root const", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "const": map[string]any{}}}, want: "root must not use const"},
		{name: "root not", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "not": okSchema}}, want: "root must not use not"},
		{name: "integer enum", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"version": map[string]any{"type": "integer", "enum": []any{float64(1)}},
		}}}, want: "enum value 1 (float64)"},
		{name: "enum in items", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"flags": map[string]any{"type": "array", "items": map[string]any{"enum": []any{true}}},
		}}}, want: "enum value true (bool)"},
		{name: "too deep", tool: &mcp.Tool{Name: "get_fixture", Description: "ok", InputSchema: nested}, want: fmt.Sprintf("schema depth %d exceeds %d", maxSchemaDepth+1, maxSchemaDepth)},
		{name: "bad characters", tool: &mcp.Tool{Name: "Get-Fixture", Description: "ok", InputSchema: okSchema}, want: "does not match"},
		{name: "not verb first", tool: &mcp.Tool{Name: "fixture_get", Description: "ok", InputSchema: okSchema}, want: "does not start with a verb"},
		{name: "namespace without verb", tool: &mcp.Tool{Name: "grafana_fixtures", Description: "ok", InputSchema: okSchema}, want: "does not start with a verb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := toolMetadataViolations(tt.tool, resources)
			if tt.want == "" {
				if len(got) != 0 {
					t.Fatalf("violations = %v, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tt.want) {
				t.Fatalf("violations = %v, want exactly one containing %q", got, tt.want)
			}
		})
	}
}
