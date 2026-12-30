package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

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

type skillCatalogContext struct {
	served toolsets.Set
	known  toolsets.Set
}

func registerSkills(server *last9mcp.Last9MCPServer, filter toolsets.Filter, registry skillCatalogContext) error {
	catalog, err := loadSkillCatalog(filter, registry.served, registry.known)
	if err != nil {
		return err
	}
	byURI := make(map[string]skillEntry, len(catalog))
	for _, skill := range catalog {
		byURI[skill.URI] = skill
		for _, resource := range skill.Resources {
			resource := resource
			mimeType := skillResourceMIMEType(resource.URI)
			server.Server.AddResource(&mcp.Resource{URI: resource.URI, Name: resourceName(resource.URI), MIMEType: mimeType}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				data, err := readSkillResourceText(req.Params.URI)
				if err != nil {
					return nil, mcp.ResourceNotFoundError(req.Params.URI)
				}
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: mimeType, Text: data}}}, nil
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
		result := &listSkillsResult{ResultType: "complete", Skills: catalog[start:end], TTLMs: 0, CacheScope: "private"}
		if end < len(catalog) {
			result.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
		}
		return result, nil
	}); err != nil {
		return err
	}
	if err := mcp.AddReceivingCustomMethod(server.Server, "skills/get", func(_ context.Context, _ *mcp.ServerSession, params *getSkillParams) (*getSkillResult, error) {
		if params == nil || params.URI == "" {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing uri"}
		}
		skill, ok := byURI[params.URI]
		if !ok {
			return nil, mcp.ResourceNotFoundError(params.URI)
		}
		return &getSkillResult{ResultType: "complete", Skill: skill, TTLMs: 0, CacheScope: "private"}, nil
	}); err != nil {
		return err
	}
	server.Server.AddReceivingMiddleware(skillsCapabilitiesMiddleware)
	return nil
}

func skillsCapabilitiesMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if initialized, ok := req.(*mcp.ServerRequest[*mcp.InitializedParams]); ok && !mcp.HasParams(req) {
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

type cachedSkill struct {
	entry    skillEntry
	toolRefs []string
}

type cachedSkillCatalog struct {
	skills    []cachedSkill
	resources map[string]string
}

var loadStaticSkillCatalog = sync.OnceValues(buildStaticSkillCatalog)

func buildStaticSkillCatalog() (*cachedSkillCatalog, error) {
	dirs, err := fs.ReadDir(last9skills.Files, ".")
	if err != nil {
		return nil, err
	}
	cached := &cachedSkillCatalog{
		skills:    make([]cachedSkill, 0),
		resources: make(map[string]string),
	}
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
		entry := skillEntry{URI: "skill://" + root + "/SKILL.md", Frontmatter: frontmatter}
		seenRefs := make(map[string]struct{})
		var toolRefs []string
		err = fs.WalkDir(last9skills.Files, root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			contents, err := readSkillPath(path)
			if err != nil {
				return err
			}
			text := string(contents)
			if strings.HasSuffix(path, ".md") {
				for _, name := range skillToolReferencePattern.FindAllString(text, -1) {
					if _, ok := seenRefs[name]; ok {
						continue
					}
					seenRefs[name] = struct{}{}
					toolRefs = append(toolRefs, name)
				}
			}
			uri := "skill://" + path
			cached.resources[uri] = text
			sum := sha256.Sum256(contents)
			entry.Resources = append(entry.Resources, skillResource{URI: uri, Digest: fmt.Sprintf("sha256:%x", sum), Size: len(contents)})
			return nil
		})
		if err != nil {
			return nil, err
		}
		cached.skills = append(cached.skills, cachedSkill{entry: entry, toolRefs: toolRefs})
	}
	sort.Slice(cached.skills, func(i, j int) bool { return cached.skills[i].entry.URI < cached.skills[j].entry.URI })
	return cached, nil
}

func loadSkillCatalog(filter toolsets.Filter, served, known toolsets.Set) ([]skillEntry, error) {
	cached, err := loadStaticSkillCatalog()
	if err != nil {
		return nil, err
	}
	catalog := make([]skillEntry, 0, len(cached.skills))
	for _, skill := range cached.skills {
		if !skillAllowed(skill.entry.Frontmatter, filter) {
			continue
		}
		if !cachedSkillReferencesAllowed(skill.toolRefs, served, known) {
			continue
		}
		catalog = append(catalog, cloneSkillEntry(skill.entry))
	}
	return catalog, nil
}

func cloneSkillEntry(entry skillEntry) skillEntry {
	return skillEntry{
		URI: entry.URI,
		Frontmatter: skillFrontmatter{
			Name:        entry.Frontmatter.Name,
			Description: entry.Frontmatter.Description,
			Metadata:    cloneMap(entry.Frontmatter.Metadata),
			Extra:       cloneMap(entry.Frontmatter.Extra),
		},
		Resources: slices.Clone(entry.Resources),
	}
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneAny(v)
	}
	return dst
}

func cloneAny(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneAny(item)
		}
		return out
	default:
		return v
	}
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

func skillAllowed(frontmatter skillFrontmatter, filter toolsets.Filter) bool {
	required, _ := frontmatter.Metadata["last9-toolsets"].(string)
	if strings.TrimSpace(required) == "none" {
		return true
	}
	for _, name := range strings.Fields(required) {
		if filter.Tools.Includes(name) {
			return true
		}
	}
	return false
}

var skillToolReferencePattern = regexp.MustCompile(`\b[a-z][a-z0-9]*_[a-z0-9_]+\b`)

func cachedSkillReferencesAllowed(refs []string, served, known toolsets.Set) bool {
	for _, name := range refs {
		if known.Allows(name) && !served.Allows(name) {
			return false
		}
	}
	return true
}

func readSkillResourceText(uri string) (string, error) {
	if !strings.HasPrefix(uri, "skill://") {
		return "", fs.ErrNotExist
	}
	path := strings.TrimPrefix(uri, "skill://")
	if !fs.ValidPath(path) {
		return "", fs.ErrNotExist
	}
	cached, err := loadStaticSkillCatalog()
	if err != nil {
		return "", err
	}
	text, ok := cached.resources[uri]
	if !ok {
		return "", fs.ErrNotExist
	}
	return text, nil
}

func readSkillResource(uri string) ([]byte, error) {
	text, err := readSkillResourceText(uri)
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

func readSkillPath(path string) ([]byte, error) {
	contents, err := last9skills.Files.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".md") {
		return contents, nil
	}
	return last9skills.Render(path, contents)
}

func skillResourceMIMEType(uri string) string {
	switch {
	case strings.HasSuffix(uri, ".md"):
		return "text/markdown"
	case strings.HasSuffix(uri, ".py"):
		return "text/x-python"
	case strings.HasSuffix(uri, ".sh"):
		return "text/x-shellscript"
	default:
		return "text/plain"
	}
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
