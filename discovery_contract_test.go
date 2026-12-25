package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	privateDiscoveryTTLMs = 5 * 60 * 1000
	publicDiscoveryTTLMs  = 60 * 60 * 1000
)

func TestDiscoveryCacheHints(t *testing.T) {
	server, err := buildServer(testToolRegistrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := connectDiscoveryClient(t, server)

	tests := []struct {
		name  string
		call  func() (mcp.CacheableResult, error)
		ttl   int
		scope string
	}{
		{"server/discover", func() (mcp.CacheableResult, error) { return session.Discover(context.Background(), nil) }, privateDiscoveryTTLMs, "private"},
		{"tools/list", func() (mcp.CacheableResult, error) { return session.ListTools(context.Background(), nil) }, privateDiscoveryTTLMs, "private"},
		{"prompts/list", func() (mcp.CacheableResult, error) { return session.ListPrompts(context.Background(), nil) }, publicDiscoveryTTLMs, "public"},
		{"resources/list", func() (mcp.CacheableResult, error) { return session.ListResources(context.Background(), nil) }, publicDiscoveryTTLMs, "public"},
		{"resources/templates/list", func() (mcp.CacheableResult, error) { return session.ListResourceTemplates(context.Background(), nil) }, publicDiscoveryTTLMs, "public"},
		{"resources/read", func() (mcp.CacheableResult, error) {
			return session.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: resourceURILogjson})
		}, publicDiscoveryTTLMs, "public"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.call()
			if err != nil {
				t.Fatal(err)
			}
			if result.GetTTLMs() != tt.ttl || result.GetCacheScope() != tt.scope {
				t.Fatalf("cache hint = {%d %q}, want {%d %q}", result.GetTTLMs(), result.GetCacheScope(), tt.ttl, tt.scope)
			}
		})
	}
}

func TestDiscoveryOrderAcrossToolsetAndModeVariants(t *testing.T) {
	wantOrder := toolOfferOrder(t)
	buildSlots := make(chan struct{}, 2)
	// Hundreds of server builds dominate the root package's CI time, so two shards build
	// concurrently. Shards rather than one parallel subtest per union: under -race every
	// paused parallel subtest holds race-detector state, and hundreds of them exhaust memory.
	sets := requestableToolsets(t)
	keys := slices.Sorted(maps.Keys(sets))
	for shard := range 2 {
		t.Run("shard"+strconv.Itoa(shard), func(t *testing.T) {
			t.Parallel()
			for i := shard; i < len(keys); i += 2 {
				t.Run(keys[i], func(t *testing.T) {
					buildSlots <- struct{}{}
					defer func() { <-buildSlots }()
					cfg := testToolRegistrationConfig()
					cfg.ToolFilter = toolsets.Filter{Tools: sets[keys[i]]}
					assertRegistrationOrder(t, discoveryNames(t, cfg), wantOrder)
				})
			}
		})
	}

	narrow, err := toolsets.Parse("logs,traces")
	if err != nil {
		t.Fatal(err)
	}
	for _, allowed := range []toolsets.Set{nil, narrow} {
		for _, codeMode := range []bool{false, true} {
			for _, readOnly := range []bool{false, true} {
				name := toolSetKey(allowed) + "/code=" + strconv.FormatBool(codeMode) + "/read_only=" + strconv.FormatBool(readOnly)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					buildSlots <- struct{}{}
					defer func() { <-buildSlots }()
					cfg := testToolRegistrationConfig()
					cfg.CodeMode = codeMode
					cfg.ToolFilter = toolsets.Filter{Tools: allowed, ReadOnly: readOnly}
					assertRegistrationOrder(t, discoveryNames(t, cfg), wantOrder)
				})
			}
		}
	}
}

func TestToolOrderIsRepeatableAcrossServers(t *testing.T) {
	cfg := testToolRegistrationConfig()
	first := discoveryNames(t, cfg)
	second := discoveryNames(t, cfg)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("separate servers returned different tool order\nfirst:  %v\nsecond: %v", first, second)
	}
}

func TestDiscoveryHelpersPrecedeRawQueryTools(t *testing.T) {
	names := discoveryNames(t, testToolRegistrationConfig())
	positions := make(map[string]int, len(names))
	for i, name := range names {
		positions[name] = i
	}
	for _, pair := range [][2]string{
		{"get_log_attributes_for_pipeline", "get_logs"},
		{"get_trace_attributes_for_pipeline", "get_traces"},
	} {
		if positions[pair[0]] >= positions[pair[1]] {
			t.Errorf("%s position = %d, want before %s at %d", pair[0], positions[pair[0]], pair[1], positions[pair[1]])
		}
	}
}

func TestPromptAndResourceOrderIsRepeatable(t *testing.T) {
	firstPrompts, firstResources := promptAndResourceNames(t)
	secondPrompts, secondResources := promptAndResourceNames(t)
	if !reflect.DeepEqual(firstPrompts, secondPrompts) {
		t.Fatalf("prompt order differs across servers: %v != %v", firstPrompts, secondPrompts)
	}
	if !reflect.DeepEqual(firstResources, secondResources) {
		t.Fatalf("resource order differs across servers: %v != %v", firstResources, secondResources)
	}
}

func connectDiscoveryClient(t *testing.T, server *last9mcp.Last9MCPServer) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	clientSession, err := mcp.NewClient(&mcp.Implementation{Name: "discovery-test", Version: "test"}, nil).
		Connect(ctx, clientTransport, &mcp.ClientSessionOptions{ProtocolVersion: "2026-07-28"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = server.Shutdown(context.Background())
	})
	return clientSession
}

func discoveryNames(t *testing.T, cfg models.Config) []string {
	t.Helper()
	server, err := buildServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	result, err := connectDiscoveryClient(t, server).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(result.Tools))
	for _, tool := range result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func promptAndResourceNames(t *testing.T) ([]string, []string) {
	t.Helper()
	server, err := buildServer(testToolRegistrationConfig())
	if err != nil {
		t.Fatal(err)
	}
	session := connectDiscoveryClient(t, server)
	prompts, err := session.ListPrompts(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	resources, err := session.ListResources(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	promptNames := make([]string, 0, len(prompts.Prompts))
	for _, prompt := range prompts.Prompts {
		promptNames = append(promptNames, prompt.Name)
	}
	resourceNames := make([]string, 0, len(resources.Resources))
	for _, resource := range resources.Resources {
		resourceNames = append(resourceNames, resource.Name)
	}
	return promptNames, resourceNames
}

func requestableToolsets(t *testing.T) map[string]toolsets.Set {
	t.Helper()
	var tokens []string
	for _, name := range toolsets.ValidNames() {
		if name != "all" {
			tokens = append(tokens, name)
		}
	}
	sets := map[string]toolsets.Set{"all": nil}
	for mask := 1; mask < 1<<len(tokens); mask++ {
		var spec []string
		for i, name := range tokens {
			if mask&(1<<i) != 0 {
				spec = append(spec, name)
			}
		}
		allowed, err := toolsets.Parse(strings.Join(spec, ","))
		if err != nil {
			t.Fatal(err)
		}
		sets[toolSetKey(allowed)] = allowed
	}
	return sets
}

func toolOfferOrder(t testing.TB) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "tools.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.CompositeLit)
		if !ok {
			return true
		}
		selector, ok := literal.Type.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Tool" {
			return true
		}
		for _, elt := range literal.Elts {
			field, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			key, ok := field.Key.(*ast.Ident)
			value, valueOK := field.Value.(*ast.BasicLit)
			if key.Name == "Name" && valueOK && value.Kind == token.STRING {
				name, err := strconv.Unquote(value.Value)
				if err != nil {
					t.Fatal(err)
				}
				names = append(names, name)
			}
		}
		return false
	})
	return names
}

func assertRegistrationOrder(t *testing.T, got, offered []string) {
	t.Helper()
	position := make(map[string]int, len(offered))
	for i, name := range offered {
		position[name] = i
	}
	last := -1
	for _, name := range got {
		if name == "search_tools" || name == "execute_code" {
			continue
		}
		pos, ok := position[name]
		if !ok {
			t.Fatalf("served tool %q is absent from registration", name)
		}
		if pos <= last {
			t.Fatalf("tools/list does not follow registration order at %q: %v", name, got)
		}
		last = pos
	}
}

func TestDiscoveryOrderPreservesPage(t *testing.T) {
	a, b, c := &mcp.Tool{Name: "a"}, &mcp.Tool{Name: "b"}, &mcp.Tool{Name: "c"}
	otherB, unknown := &mcp.Tool{Name: "b"}, &mcp.Tool{Name: "other"}
	order := discoveryOrderMiddleware([]string{"a", "b", "c"})
	for _, tc := range []struct {
		name        string
		input, want []*mcp.Tool
	}{
		{"complete", []*mcp.Tool{c, a, b}, []*mcp.Tool{a, b, c}},
		{"partial", []*mcp.Tool{c, b}, []*mcp.Tool{b, c}},
		{"duplicate", []*mcp.Tool{c, b, otherB}, []*mcp.Tool{b, otherB, c}},
		{"unknown", []*mcp.Tool{c, unknown, a}, []*mcp.Tool{unknown, a, c}},
		{"empty", []*mcp.Tool{}, []*mcp.Tool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := &mcp.ListToolsResult{Tools: slices.Clone(tc.input), NextCursor: "next"}
			handler := order(func(context.Context, string, mcp.Request) (mcp.Result, error) { return page, nil })
			result, err := handler(t.Context(), "tools/list", nil)
			if err != nil {
				t.Fatal(err)
			}
			got := result.(*mcp.ListToolsResult)
			if got.NextCursor != "next" || !slices.Equal(got.Tools, tc.want) {
				t.Fatalf("result = %+v, want tools %v and original cursor", got, tc.want)
			}
			if !slices.Equal(page.Tools, tc.input) {
				t.Fatal("reordered the original page")
			}
		})
	}
}

func BenchmarkDiscoveryOrder(b *testing.B) {
	names := toolOfferOrder(b)
	page := &mcp.ListToolsResult{}
	for _, name := range slices.Sorted(slices.Values(names)) {
		page.Tools = append(page.Tools, &mcp.Tool{Name: name})
	}
	handler := discoveryOrderMiddleware(names)(func(context.Context, string, mcp.Request) (mcp.Result, error) { return page, nil })
	b.ReportAllocs()
	for b.Loop() {
		if _, err := handler(b.Context(), "tools/list", nil); err != nil {
			b.Fatal(err)
		}
	}
}
