package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"
	last9skills "last9-mcp/skills"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"
)

const skillsExtension = "io.modelcontextprotocol/skills"
const skillsPageSize = 4

type skillFrontmatter struct {
	Name        string         `json:"name" yaml:"name"`
	Description string         `json:"description" yaml:"description"`
	Metadata    map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	Extra       map[string]any `json:"-" yaml:",inline"`
}

func (f skillFrontmatter) MarshalJSON() ([]byte, error) {
	values := make(map[string]any, len(f.Extra)+3)
	for key, value := range f.Extra {
		values[key] = value
	}
	values["name"] = f.Name
	values["description"] = f.Description
	if f.Metadata != nil {
		values["metadata"] = f.Metadata
	}
	return json.Marshal(values)
}

type skillResource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}

type skillEntry struct {
	URI         string           `json:"uri"`
	Frontmatter skillFrontmatter `json:"frontmatter"`
	Resources   []skillResource  `json:"resources"`
}

type listSkillsParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type listSkillsResult struct {
	mcp.ResultBase
	ResultType string       `json:"resultType"`
	Skills     []skillEntry `json:"skills"`
	NextCursor string       `json:"nextCursor,omitempty"`
	TTLMs      int          `json:"ttlMs"`
	CacheScope string       `json:"cacheScope"`
}

type getSkillParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}

type getSkillResult struct {
	mcp.ResultBase
	ResultType string     `json:"resultType"`
	Skill      skillEntry `json:"skill"`
	TTLMs      int        `json:"ttlMs"`
	CacheScope string     `json:"cacheScope"`
}

func registerSkills(server *last9mcp.Last9MCPServer, filter toolsets.Filter) error {
	catalog, err := loadSkillCatalog(filter)
	if err != nil {
		return err
	}
	byURI := make(map[string]skillEntry, len(catalog))
	for _, skill := range catalog {
		byURI[skill.URI] = skill
		for _, resource := range skill.Resources {
			resource := resource
			server.Server.AddResource(&mcp.Resource{URI: resource.URI, Name: resourceName(resource.URI), MIMEType: "text/markdown"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				data, err := readSkillResource(req.Params.URI)
				if err != nil {
					return nil, mcp.ResourceNotFoundError(req.Params.URI)
				}
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: string(data)}}}, nil
			})
		}
	}
	if err := mcp.AddReceivingCustomMethod(server.Server, "skills/list", func(_ context.Context, _ *mcp.ServerSession, params *listSkillsParams) (*listSkillsResult, error) {
		var cursor string
		if params != nil {
			cursor = params.Cursor
		}
		start, err := decodeSkillCursor(cursor)
		if err != nil || start < 0 || start > len(catalog) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid skills cursor"}
		}
		end := min(start+skillsPageSize, len(catalog))
		result := &listSkillsResult{ResultType: "complete", Skills: catalog[start:end], TTLMs: 0, CacheScope: "public"}
		if end < len(catalog) {
			result.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
		}
		return result, nil
	}); err != nil {
		return err
	}
	if err := mcp.AddReceivingCustomMethod(server.Server, "skills/get", func(_ context.Context, _ *mcp.ServerSession, params *getSkillParams) (*getSkillResult, error) {
		if params == nil {
			return nil, mcp.ResourceNotFoundError("")
		}
		skill, ok := byURI[params.URI]
		if !ok {
			return nil, mcp.ResourceNotFoundError(params.URI)
		}
		return &getSkillResult{ResultType: "complete", Skill: skill, TTLMs: 0, CacheScope: "public"}, nil
	}); err != nil {
		return err
	}
	server.Server.AddReceivingMiddleware(skillsCapabilitiesMiddleware)
	return nil
}

func skillsCapabilitiesMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if initialized, ok := req.(*mcp.ServerRequest[*mcp.InitializedParams]); ok && initialized.Params == nil {
			req = &mcp.ServerRequest[*mcp.InitializedParams]{
				Session: initialized.Session,
				Params:  &mcp.InitializedParams{},
				Extra:   initialized.Extra,
				ID:      initialized.ID,
			}
		}
		result, err := next(ctx, method, req)
		if err != nil {
			return result, err
		}
		var capabilities *mcp.ServerCapabilities
		switch r := result.(type) {
		case *mcp.InitializeResult:
			capabilities = r.Capabilities
		case *mcp.DiscoverResult:
			capabilities = r.Capabilities
		}
		if capabilities != nil {
			if capabilities.Resources == nil {
				capabilities.Resources = &mcp.ResourceCapabilities{}
			}
			capabilities.AddExtension(skillsExtension, nil)
		}
		return result, nil
	}
}

func loadSkillCatalog(filter toolsets.Filter) ([]skillEntry, error) {
	dirs, err := fs.ReadDir(last9skills.Files, ".")
	if err != nil {
		return nil, err
	}
	catalog := make([]skillEntry, 0)
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		root := dir.Name()
		data, err := last9skills.Files.ReadFile(root + "/SKILL.md")
		if err != nil {
			return nil, err
		}
		frontmatter, err := parseSkillFrontmatter(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", root, err)
		}
		if !skillAllowed(frontmatter, filter) {
			continue
		}
		entry := skillEntry{URI: "skill://" + root + "/SKILL.md", Frontmatter: frontmatter}
		err = fs.WalkDir(last9skills.Files, root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			contents, err := readSkillPath(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(contents)
			entry.Resources = append(entry.Resources, skillResource{URI: "skill://" + path, Digest: fmt.Sprintf("sha256:%x", sum), Size: len(contents)})
			return nil
		})
		if err != nil {
			return nil, err
		}
		catalog = append(catalog, entry)
	}
	sort.Slice(catalog, func(i, j int) bool { return catalog[i].URI < catalog[j].URI })
	return catalog, nil
}

func parseSkillFrontmatter(data []byte) (skillFrontmatter, error) {
	parts := strings.SplitN(string(data), "---\n", 3)
	if len(parts) != 3 || parts[0] != "" {
		return skillFrontmatter{}, fmt.Errorf("missing YAML frontmatter")
	}
	var frontmatter skillFrontmatter
	if err := yaml.Unmarshal([]byte(parts[1]), &frontmatter); err != nil {
		return skillFrontmatter{}, err
	}
	if frontmatter.Name == "" || frontmatter.Description == "" {
		return skillFrontmatter{}, fmt.Errorf("name and description are required")
	}
	return frontmatter, nil
}

var toolsetProbes = map[string][]string{
	"logs":        {"get_logs"},
	"traces":      {"get_traces"},
	"metrics":     {"get_databases"},
	"alerts":      {"get_alerts"},
	"dashboards":  {"list_dashboards"},
	"profiles":    {"get_profile_summary"},
	"grafana":     {"grafana_get_dashboard"},
	"investigate": {"get_logs", "get_traces", "get_databases", "get_profile_summary", "get_alert_coverage"},
}

func skillAllowed(frontmatter skillFrontmatter, filter toolsets.Filter) bool {
	required, _ := frontmatter.Metadata["last9-toolsets"].(string)
	if strings.Contains(" "+required+" ", " investigate ") && toolsetAllowed("investigate", filter) {
		return frontmatter.Name != "author-alert" || !filter.ReadOnly
	}
	for _, name := range strings.Fields(required) {
		if !toolsetAllowed(name, filter) {
			return false
		}
	}
	return frontmatter.Name != "author-alert" || !filter.ReadOnly
}

func toolsetAllowed(name string, filter toolsets.Filter) bool {
	probes, ok := toolsetProbes[name]
	if !ok {
		return false
	}
	for _, probe := range probes {
		if !filter.Tools.Allows(probe) {
			return false
		}
	}
	return true
}

func readSkillResource(uri string) ([]byte, error) {
	if !strings.HasPrefix(uri, "skill://") {
		return nil, fs.ErrNotExist
	}
	path := strings.TrimPrefix(uri, "skill://")
	if !fs.ValidPath(path) {
		return nil, fs.ErrNotExist
	}
	return readSkillPath(path)
}

func readSkillPath(path string) ([]byte, error) {
	contents, err := last9skills.Files.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values := map[string]string{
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
	rendered, err := renderSkillTemplate(path, contents, values)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, "/SKILL.md") {
		return rendered, nil
	}
	seen := make(map[string]bool)
	for _, line := range strings.Split(string(rendered), "\n") {
		seen[line] = true
	}
	var alternatives strings.Builder
	for _, key := range []string{"alert_group", "dashboard_id", "db_system", "env", "host", "panel", "service"} {
		variant := cloneSkillValues(values)
		variant[key] = ""
		if err := appendSkillVariant(&alternatives, seen, path, contents, variant); err != nil {
			return nil, err
		}
	}
	for _, symptom := range []string{"latency", "errors", "database"} {
		variant := cloneSkillValues(values)
		variant["symptom"] = symptom
		if err := appendSkillVariant(&alternatives, seen, path, contents, variant); err != nil {
			return nil, err
		}
	}
	if alternatives.Len() > 0 {
		rendered = append(rendered, []byte("\nAdditional rendered branches:\n")...)
		rendered = append(rendered, []byte(alternatives.String())...)
	}
	return rendered, nil
}

func renderSkillTemplate(path string, contents []byte, values map[string]string) ([]byte, error) {
	tmpl, err := template.New(path).Option("missingkey=zero").Parse(prompts.WorkflowPartials)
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

func cloneSkillValues(values map[string]string) map[string]string {
	clone := make(map[string]string, len(values))
	for key, value := range values {
		clone[key] = value
	}
	return clone
}

func appendSkillVariant(out *strings.Builder, seen map[string]bool, path string, contents []byte, values map[string]string) error {
	rendered, err := renderSkillTemplate(path, contents, values)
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

func resourceName(uri string) string {
	parts := strings.Split(uri, "/")
	return parts[len(parts)-1]
}

func decodeSkillCursor(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(string(decoded))
}
