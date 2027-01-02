package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
	last9skills "last9-mcp/skills"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func loadSkillCatalogForTest(t *testing.T, filter toolsets.Filter) ([]skillEntry, error) {
	t.Helper()
	server, err := newMCPServer("skills-catalog-test", Version)
	if err != nil {
		return nil, err
	}
	cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: filter}
	surface, err := registerToolsWithAvailable(server, cfg, http.DefaultClient)
	if err != nil {
		return nil, err
	}
	return loadSkillCatalog(filter, surface.available, surface.known)
}

func TestSkillCatalogManifestAndGating(t *testing.T) {
	all, err := loadSkillCatalogForTest(t, toolsets.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 21 {
		t.Fatalf("all skills = %d, want 21", len(all))
	}
	for _, skill := range all {
		for _, resource := range skill.Resources {
			data, err := readSkillResource(resource.URI)
			if err != nil {
				t.Fatalf("read %s: %v", resource.URI, err)
			}
			if resource.Size != len(data) {
				t.Errorf("%s size = %d, want %d", resource.URI, resource.Size, len(data))
			}
			want := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
			if resource.Digest != want {
				t.Errorf("%s digest = %q, want %q", resource.URI, resource.Digest, want)
			}
		}
	}

	wantByToolset := map[string][]string{
		"logs":        {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs", "last9-logs", "scoped-log-attribute-discovery"},
		"traces":      {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs", "last9-traces"},
		"metrics":     {"analyze-slow-queries", "coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"},
		"alerts":      {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"},
		"dashboards":  {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"},
		"profiles":    {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"},
		"rum":         {"coding-agent-otel", "frontend-performance-investigation", "go-agent-install", "last9-api", "last9-docs", "rum-setup"},
		"grafana":     {"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"},
		"investigate": {"analyze-slow-queries", "coding-agent-otel", "diagnose-error-rate", "exception-root-cause-investigation", "go-agent-install", "investigate-latency-spike", "last9-api", "last9-cloudwatch", "last9-docs", "last9-emit-telemetry", "last9-logs", "last9-traces", "otel-instrumentation-audit", "scoped-log-attribute-discovery", "telemetry-optimization"},
	}
	for name, want := range wantByToolset {
		t.Run(name, func(t *testing.T) {
			filter, err := toolsets.NewFilter(name, false, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := loadSkillCatalogForTest(t, filter)
			if err != nil {
				t.Fatal(err)
			}
			gotNames := make([]string, len(got))
			for i := range got {
				gotNames[i] = got[i].Frontmatter.Name
			}
			if fmt.Sprint(gotNames) != fmt.Sprint(want) {
				t.Fatalf("skills = %v, want %v", gotNames, want)
			}
		})
	}

	readOnly, _ := toolsets.NewFilter("all", true, "")
	got, err := loadSkillCatalogForTest(t, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range got {
		if skill.Frontmatter.Name == "author-alert" {
			t.Fatal("author-alert served in read-only mode")
		}
	}
}

func TestStandaloneSkillsServedUnderEveryReadOnlyToolset(t *testing.T) {
	standalone := []string{"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"}
	for _, toolset := range toolsets.ValidNames() {
		t.Run(toolset, func(t *testing.T) {
			filter, err := toolsets.NewFilter(toolset, true, "")
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := loadSkillCatalogForTest(t, filter)
			if err != nil {
				t.Fatal(err)
			}
			served := make(map[string]bool, len(catalog))
			for _, skill := range catalog {
				served[skill.Frontmatter.Name] = true
			}
			for _, name := range standalone {
				if !served[name] {
					t.Errorf("standalone skill %s not served for --toolsets %s --read-only", name, toolset)
				}
			}
		})
	}
}

func TestInvestigateServesDomainSkills(t *testing.T) {
	filter, err := toolsets.NewFilter("investigate", false, "")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := loadSkillCatalogForTest(t, filter)
	if err != nil {
		t.Fatal(err)
	}
	served := make(map[string]bool, len(catalog))
	for _, skill := range catalog {
		served[skill.Frontmatter.Name] = true
	}
	for _, name := range []string{"last9-logs", "last9-traces"} {
		if !served[name] {
			t.Errorf("skill %s not served for --toolsets investigate", name)
		}
	}
}

func TestServedSkillsOnlyReferenceAvailableTools(t *testing.T) {
	registered := registeredToolNamesFromSource(t)
	variants := append(toolsets.ValidNames(), "all-read-only")
	for _, variant := range variants {
		t.Run(variant, func(t *testing.T) {
			toolset := variant
			readOnly := false
			if variant == "all-read-only" {
				toolset = "all"
				readOnly = true
			}
			filter, err := toolsets.NewFilter(toolset, readOnly, "")
			if err != nil {
				t.Fatal(err)
			}
			server, err := newMCPServer("skills-test", Version)
			if err != nil {
				t.Fatal(err)
			}
			cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: filter}
			served, err := registerAllTools(server, cfg)
			if err != nil {
				t.Fatal(err)
			}
			catalog, err := loadSkillCatalogForTest(t, filter)
			if err != nil {
				t.Fatal(err)
			}
			for _, skill := range catalog {
				unavailable := make(map[string]bool)
				for _, resource := range skill.Resources {
					body, err := readSkillResource(resource.URI)
					if err != nil {
						t.Fatal(err)
					}
					for _, name := range skillToolNamePattern.FindAllString(string(body), -1) {
						if registered[name] && !served.Allows(name) {
							unavailable[name] = true
						}
					}
				}
				for name := range unavailable {
					t.Errorf("%s references unavailable tool %q", skill.Frontmatter.Name, name)
				}
			}
		})
	}
}

func TestEverySkillIsServedByADeclaredToolset(t *testing.T) {
	for _, skill := range loadSkillToolsets(t) {
		served := false
		for _, candidate := range toolsets.ValidNames() {
			if candidate == "all" && !slices.Contains(skill.declared, "all") {
				continue
			}
			filter, err := toolsets.NewFilter(candidate, false, "")
			if err != nil {
				t.Fatal(err)
			}
			declaredSurface := slices.Contains(skill.declared, "none")
			for _, declared := range skill.declared {
				if filter.Tools.Includes(declared) {
					declaredSurface = true
				}
			}
			if !declaredSurface {
				continue
			}
			catalog, err := loadSkillCatalogForTest(t, filter)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range catalog {
				if entry.URI == "skill://"+strings.TrimPrefix(skill.path, "skills/") {
					served = true
				}
			}
		}
		if !served {
			t.Errorf("%s is not served by any surface containing its declared toolsets %v", skill.path, skill.declared)
		}
	}
}

func TestServedSkillResourcesAreRendered(t *testing.T) {
	catalog, err := loadSkillCatalogForTest(t, toolsets.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range catalog {
		for _, resource := range skill.Resources {
			data, err := readSkillResource(resource.URI)
			if err != nil {
				t.Fatalf("read %s: %v", resource.URI, err)
			}
			if strings.HasSuffix(resource.URI, ".md") && strings.Contains(string(data), "{{") {
				t.Errorf("%s contains an unrendered template action", resource.URI)
			}
			if strings.HasSuffix(resource.URI, "/SKILL.md") {
				raw, err := last9skills.Files.ReadFile(strings.TrimPrefix(resource.URI, "skill://"))
				if err != nil {
					t.Fatal(err)
				}
				for _, tool := range skillToolNamePattern.FindAllString(string(raw), -1) {
					if !strings.Contains(string(data), tool) {
						t.Errorf("%s omits workflow tool %s", resource.URI, tool)
					}
				}
			}
		}
	}
	diagnose, err := readSkillResource("skill://diagnose-error-rate/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(diagnose), "get_emerging_log_patterns") {
		t.Fatal("diagnose-error-rate does not include the shared log novelty step")
	}
}

func TestAgentSkillsRespectClaudeLimits(t *testing.T) {
	dirs, err := fs.ReadDir(last9skills.Files, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) > 100 {
		t.Fatalf("skills = %d, maximum is 100", len(dirs))
	}
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		total := 0
		err := fs.WalkDir(last9skills.Files, dir.Name(), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			data, err := last9skills.Files.ReadFile(path)
			if err != nil {
				return err
			}
			if !utf8.Valid(data) {
				t.Errorf("%s is not a text file", path)
			}
			if len(data) > 100*1024 {
				t.Errorf("%s = %d bytes, maximum is 100 KB", path, len(data))
			}
			total += len(data)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if total > 400*1024 {
			t.Errorf("%s = %d bytes, maximum is 400 KB", dir.Name(), total)
		}
	}
}

func TestSkillManifestIncludesScriptsAndReadResource(t *testing.T) {
	server, err := buildServer(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*getSkillParams, *getSkillResult](client, "skills/get"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	cases := []struct {
		skillURI    string
		resourceURI string
		mimeType    string
	}{
		{"skill://last9-api/SKILL.md", "skill://last9-api/scripts/last9.py", "text/x-python"},
		{"skill://last9-emit-telemetry/SKILL.md", "skill://last9-emit-telemetry/scripts/last9-emit-telemetry.sh", "text/x-shellscript"},
		{"skill://last9-cloudwatch/SKILL.md", "skill://last9-cloudwatch/references/billing.md", "text/markdown"},
	}
	for _, tc := range cases {
		got, err := mcp.CallCustomMethod[*getSkillParams, *getSkillResult](context.Background(), cs, "skills/get", &getSkillParams{URI: tc.skillURI})
		if err != nil {
			t.Fatalf("skills/get %s: %v", tc.skillURI, err)
		}
		var found *skillResource
		for i := range got.Skill.Resources {
			if tc.skillURI == "skill://last9-api/SKILL.md" && strings.Contains(got.Skill.Resources[i].URI, "/scripts/test_") {
				t.Errorf("%s manifest unexpectedly includes test script %s", tc.skillURI, got.Skill.Resources[i].URI)
			}
			if got.Skill.Resources[i].URI == tc.resourceURI {
				found = &got.Skill.Resources[i]
			}
		}
		if found == nil {
			t.Fatalf("%s manifest missing %s", tc.skillURI, tc.resourceURI)
		}
		read, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: tc.resourceURI})
		if err != nil {
			t.Fatalf("resources/read %s: %v", tc.resourceURI, err)
		}
		if len(read.Contents) != 1 {
			t.Fatalf("resources/read %s contents = %d, want 1", tc.resourceURI, len(read.Contents))
		}
		content := read.Contents[0]
		if content.MIMEType != tc.mimeType {
			t.Errorf("%s mimeType = %q, want %q", tc.resourceURI, content.MIMEType, tc.mimeType)
		}
		if len(content.Text) != found.Size {
			t.Errorf("%s size = %d, manifest = %d", tc.resourceURI, len(content.Text), found.Size)
		}
		wantDigest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content.Text)))
		if wantDigest != found.Digest {
			t.Errorf("%s digest = %q, manifest = %q", tc.resourceURI, wantDigest, found.Digest)
		}
	}
}

func TestSkillsMethodsAndResources(t *testing.T) {
	server, err := buildServer(models.Config{})
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := mcp.AddSendingCustomMethod[*listSkillsParams, *listSkillsResult](client, "skills/list"); err != nil {
		t.Fatal(err)
	}
	if err := mcp.AddSendingCustomMethod[*getSkillParams, *getSkillResult](client, "skills/get"); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	capabilities := cs.InitializeResult().Capabilities
	if capabilities.Resources == nil || capabilities.Extensions[skillsExtension] == nil {
		t.Fatalf("initialize capabilities = %#v", capabilities)
	}
	if !capabilities.Resources.ListChanged {
		t.Fatal("skills extension cleared resources.listChanged")
	}

	listed, err := mcp.CallCustomMethod[*listSkillsParams, *listSkillsResult](context.Background(), cs, "skills/list", &listSkillsParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Skills) == 0 {
		t.Fatal("skills/list returned no skills")
	}
	if listed.NextCursor == "" {
		t.Fatal("first skills/list page has no nextCursor")
	}
	next, err := mcp.CallCustomMethod[*listSkillsParams, *listSkillsResult](context.Background(), cs, "skills/list", &listSkillsParams{Cursor: listed.NextCursor})
	if err != nil || len(next.Skills) == 0 || next.Skills[0].URI == listed.Skills[0].URI {
		t.Fatalf("second skills/list page = %#v, %v", next, err)
	}
	endCursor := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprint(len(listed.Skills) + len(next.Skills) + 1)))
	if _, err := mcp.CallCustomMethod[*listSkillsParams, *listSkillsResult](context.Background(), cs, "skills/list", &listSkillsParams{Cursor: endCursor}); err != nil {
		t.Fatalf("end skills/list cursor: %v", err)
	}
	if _, err := mcp.CallCustomMethod[*listSkillsParams, *listSkillsResult](context.Background(), cs, "skills/list", &listSkillsParams{Cursor: "LTE"}); err == nil {
		t.Fatal("negative skills/list cursor succeeded")
	}
	got, err := mcp.CallCustomMethod[*getSkillParams, *getSkillResult](context.Background(), cs, "skills/get", &getSkillParams{URI: listed.Skills[0].URI})
	if err != nil {
		t.Fatal(err)
	}
	if got.Skill.URI != listed.Skills[0].URI {
		t.Fatalf("skills/get URI = %q, want %q", got.Skill.URI, listed.Skills[0].URI)
	}
	read, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: got.Skill.Resources[0].URI})
	if err != nil || len(read.Contents) != 1 || read.Contents[0].Text == "" {
		t.Fatalf("resources/read = %#v, %v", read, err)
	}
}

func TestHTTPSkillsListRejectsInvalidCursorAsInvalidParams(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")

	for _, cursor := range []string{"garbage", "LTE"} {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{"cursor":%q}}`, cursor)
		status, response := postRPC(t, ts, "", "", body, nil)
		if status != http.StatusOK || !strings.Contains(response, `"code":-32602`) {
			t.Errorf("cursor %q: status %d body %q", cursor, status, response)
		}
	}
}

func TestSkillsMiddlewareNormalizesOmittedInitializedParams(t *testing.T) {
	handler := skillsCapabilitiesMiddleware(func(_ context.Context, _ string, req mcp.Request) (mcp.Result, error) {
		if !mcp.HasParams(req) {
			t.Fatal("downstream middleware received omitted initialized params")
		}
		req.GetParams().GetMeta()
		return nil, nil
	})
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("middleware panicked on omitted initialized params: %v", recovered)
		}
	}()
	var params *mcp.InitializedParams
	req := &mcp.ServerRequest[*mcp.InitializedParams]{Params: params}
	if _, err := handler(context.Background(), "notifications/initialized", req); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPSkillsCatalogIsNotCachedAcrossToolsets(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")
	list := func(header string) listSkillsResult {
		t.Helper()
		var result listSkillsResult
		status, body := postRPC(t, ts, header, "", `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`, &result)
		if status != http.StatusOK {
			t.Fatalf("skills/list with toolsets %q: status %d body %q", header, status, body)
		}
		return result
	}

	full := list("")
	narrow := list("logs")
	if full.NextCursor == "" || narrow.NextCursor == "" || len(narrow.Skills) != 4 {
		t.Fatalf("full nextCursor=%q len=%d, logs nextCursor=%q len=%d", full.NextCursor, len(full.Skills), narrow.NextCursor, len(narrow.Skills))
	}
	if full.Skills[0].URI == narrow.Skills[0].URI {
		t.Fatalf("full and logs first page returned identical leading skill %q; possible cross-toolset cache", full.Skills[0].URI)
	}
	if full.TTLMs != 0 || narrow.TTLMs != 0 {
		t.Fatalf("skills/list ttlMs: full = %d, logs = %d; want 0", full.TTLMs, narrow.TTLMs)
	}
	if full.CacheScope != "private" || narrow.CacheScope != "private" {
		t.Fatalf("skills/list cacheScope: full = %q, logs = %q; want private", full.CacheScope, narrow.CacheScope)
	}

	var got getSkillResult
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"skills/get","params":{"uri":%q}}`, narrow.Skills[0].URI)
	status, raw := postRPC(t, ts, "logs", "", body, &got)
	if status != http.StatusOK {
		t.Fatalf("skills/get: status %d body %q", status, raw)
	}
	if got.TTLMs != 0 {
		t.Fatalf("skills/get ttlMs = %d, want 0", got.TTLMs)
	}
	if got.CacheScope != "private" {
		t.Fatalf("skills/get cacheScope = %q, want private", got.CacheScope)
	}
}

func TestHTTPSkillsMethodsHandleOmittedParams(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")

	status, body := postRPC(t, ts, "", "", `{"jsonrpc":"2.0","id":1,"method":"skills/list"}`, nil)
	if status != http.StatusOK || !strings.Contains(body, `"skills"`) {
		t.Fatalf("skills/list: status %d body %q", status, body)
	}

	status, body = postRPC(t, ts, "", "", `{"jsonrpc":"2.0","id":2,"method":"skills/get"}`, nil)
	if status != http.StatusOK || !strings.Contains(body, `"code":-32602`) || !strings.Contains(body, `"message":"missing uri"`) {
		t.Fatalf("skills/get: status %d body %q", status, body)
	}
	status, body = postRPC(t, ts, "", "", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`, nil)
	if status != http.StatusOK || !strings.Contains(body, `"tools"`) {
		t.Fatalf("tools/list after omitted params: status %d body %q", status, body)
	}
}

func TestHTTPSkillsListReturnsStandaloneSkillsForAlerts(t *testing.T) {
	ts, _ := newToolsetHTTPServer(t, "")

	var result listSkillsResult
	status, body := postRPC(t, ts, "alerts", "", `{"jsonrpc":"2.0","id":1,"method":"skills/list","params":{}}`, &result)
	if status != http.StatusOK {
		t.Fatalf("skills/list: status %d body %q", status, body)
	}
	got := make([]string, len(result.Skills))
	for i := range result.Skills {
		got[i] = result.Skills[i].Frontmatter.Name
	}
	want := []string{"coding-agent-otel", "go-agent-install", "last9-api", "last9-docs"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("alerts skills = %v, want %v", got, want)
	}
}

func TestSkillCatalogCacheIsolation(t *testing.T) {
	first, err := loadSkillCatalogForTest(t, toolsets.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	origURI := first[0].Resources[0].URI
	origToolsets := first[0].Frontmatter.Metadata["last9-toolsets"]
	first[0].Resources[0].URI = "mutated"
	first[0].Frontmatter.Metadata["last9-toolsets"] = "mutated"

	raw, err := readSkillResource(origURI)
	if err != nil {
		t.Fatal(err)
	}
	origFirstByte := raw[0]
	raw[0] = 'X'

	second, err := loadSkillCatalogForTest(t, toolsets.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if second[0].Resources[0].URI != origURI {
		t.Fatalf("cached resource URI mutated: got %q, want %q", second[0].Resources[0].URI, origURI)
	}
	if second[0].Frontmatter.Metadata["last9-toolsets"] != origToolsets {
		t.Fatalf("cached metadata mutated: got %v, want %v", second[0].Frontmatter.Metadata["last9-toolsets"], origToolsets)
	}
	rawAgain, err := readSkillResource(origURI)
	if err != nil {
		t.Fatal(err)
	}
	if rawAgain[0] != origFirstByte {
		t.Fatalf("cached resource bytes mutated: got %q, want %q", rawAgain[0], origFirstByte)
	}
}
