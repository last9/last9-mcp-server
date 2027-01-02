package rum

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"text/template"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed setup/*.tmpl
var setupFiles embed.FS

var setupTemplates = template.Must(template.ParseFS(setupFiles, "setup/*.tmpl"))

type GetRUMSetupArgs struct {
	Framework string `json:"framework" jsonschema:"(Required) One of: web (plain HTML/JS), react, vue, angular, nextjs, react-native, flutter, ios, android"`
	App       string `json:"app,omitempty" jsonschema:"Application name to report as serviceName (default: my-app). Becomes the app name list_rum_applications shows."`
	Env       string `json:"env,omitempty" jsonschema:"Deployment environment to report (default: production)"`
}

type snippet struct {
	File     string `json:"file"`
	Language string `json:"language"`
	Code     string `json:"code"`
}

type setupGuide struct {
	Framework     string    `json:"framework"`
	Platform      string    `json:"platform"`
	BaseURL       string    `json:"base_url"`
	BaseURLSource string    `json:"base_url_source"`
	Snippets      []snippet `json:"snippets"`
	Steps         []string  `json:"steps"`
	Verify        []string  `json:"verify"`
	DocsURL       string    `json:"docs_url"`
	URL           string    `json:"url"`
}

type frameworkSetup struct {
	platform, docs string
	versionExpr    string
	files          []snippet
}

const webDocs = "https://last9.io/docs/real-user-monitoring/web/"

var webEntry = func(entryFile, versionExpr string) frameworkSetup {
	return frameworkSetup{platform: "web", docs: webDocs, versionExpr: versionExpr, files: []snippet{
		{File: "index.html", Language: "html", Code: "head.html.tmpl"},
		{File: entryFile, Language: "javascript", Code: "entry.js.tmpl"},
	}}
}

var frameworks = map[string]frameworkSetup{
	"web":          {platform: "web", docs: webDocs, files: []snippet{{File: "index.html", Language: "html", Code: "web.html.tmpl"}}},
	"react":        webEntry("src/main.tsx (or src/index.js)", "import.meta.env.VITE_APP_VERSION"),
	"vue":          webEntry("src/main.ts, before app.mount()", "import.meta.env.VITE_APP_VERSION"),
	"angular":      webEntry("src/main.ts, before bootstrapApplication()", "environment.appVersion"),
	"nextjs":       {platform: "web", docs: webDocs, files: []snippet{{File: "app/layout.tsx", Language: "tsx", Code: "nextjs.tsx.tmpl"}}},
	"react-native": {platform: "react-native", docs: "https://last9.io/docs/real-user-monitoring/react-native/", files: []snippet{{File: "App entry (index.js or App.tsx)", Language: "typescript", Code: "react-native.ts.tmpl"}}},
	"flutter":      {platform: "flutter", docs: "https://last9.io/docs/real-user-monitoring/flutter/", files: []snippet{{File: "lib/main.dart", Language: "dart", Code: "flutter.dart.tmpl"}}},
	"ios":          {platform: "ios", docs: "https://last9.io/docs/real-user-monitoring/ios/", files: []snippet{{File: "App entry (the @main App struct)", Language: "swift", Code: "ios.swift.tmpl"}}},
	"android":      {platform: "android", docs: "https://last9.io/docs/real-user-monitoring/android/", files: []snippet{{File: "MyApplication.kt", Language: "kotlin", Code: "android.kt.tmpl"}}},
}

// collectorHosts maps a configured region to the public RUM ingestion host
// that the Last9 RUM docs name for it.
var collectorHosts = map[string]string{
	"ap-south-1": "otlp-ext-aps1.last9.io",
	"us-east-1":  "otlp-ext-use1.last9.io",
}

func NewGetRUMSetupHandler(_ *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRUMSetupArgs) (*mcp.CallToolResult, any, error) {
	return func(_ context.Context, _ *mcp.CallToolRequest, args GetRUMSetupArgs) (*mcp.CallToolResult, any, error) {
		guide, err := buildSetupGuide(args, cfg)
		if err != nil {
			return nil, nil, err
		}
		body, err := json.Marshal(guide)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Meta: deeplink.ToMeta(guide.URL), Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

func buildSetupGuide(args GetRUMSetupArgs, cfg models.Config) (setupGuide, error) {
	framework := strings.ToLower(strings.TrimSpace(args.Framework))
	fw, ok := frameworks[framework]
	if !ok {
		names := make([]string, 0, len(frameworks))
		for name := range frameworks {
			names = append(names, name)
		}
		sort.Strings(names)
		return setupGuide{}, fmt.Errorf("framework %q is not supported; use one of: %s", args.Framework, strings.Join(names, ", "))
	}
	app, env := defaultTo(args.App, "my-app"), defaultTo(args.Env, "production")
	for _, field := range []struct{ name, value string }{{"app", app}, {"env", env}} {
		if strings.ContainsAny(field.value, "\"'`\\<>$\n\r") {
			return setupGuide{}, fmt.Errorf("%s %q contains a quote, backslash, dollar sign, angle bracket or line break; pass a plain name", field.name, field.value)
		}
	}
	baseURL, source := collectorURL(cfg)
	guide := setupGuide{
		Framework: framework, Platform: fw.platform, BaseURL: baseURL, BaseURLSource: source, DocsURL: fw.docs,
		Steps: setupSteps(fw.platform), Verify: verifySteps(fw.platform),
		URL: deeplink.NewBuilderForConfig(cfg).BuildRUMApplicationsLink(0, 0),
	}
	data := map[string]string{"App": app, "Env": env, "BaseURL": baseURL, "VersionExpr": defaultTo(fw.versionExpr, `"<build-time version>"`)}
	for _, f := range fw.files {
		var buf bytes.Buffer
		if err := setupTemplates.ExecuteTemplate(&buf, f.Code, data); err != nil {
			return setupGuide{}, err
		}
		guide.Snippets = append(guide.Snippets, snippet{File: f.File, Language: f.Language, Code: buf.String()})
	}
	return guide, nil
}

func collectorURL(cfg models.Config) (string, string) {
	if strings.TrimSpace(cfg.OrgSlug) == "" {
		return "<base URL from the Applications integration page>", "org slug not configured: copy the base URL from the Applications integration page in Last9"
	}
	host, ok := collectorHosts[cfg.Region]
	if !ok {
		return "<base URL from the Applications integration page>", "unknown region: copy the base URL from the Applications integration page in Last9"
	}
	return fmt.Sprintf("https://%s/v1/otlp/organizations/%s", host, cfg.OrgSlug),
		"derived from this workspace's region; confirm it matches the base URL on the Applications integration page"
}

func defaultTo(value, fallback string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return fallback
	}
	return trimmed
}

func setupSteps(platform string) []string {
	if platform == "web" {
		return []string{
			"Create a token of type Client — Web Browser in Last9 Settings → Ingestion Tokens, and allow your site's origin (e.g. https://app.example.com) on it. Never put server-side ingestion credentials in browser code.",
			"Load the SDK script in <head> and call L9RUM.init in the app entry before rendering, not on window load, so early errors and long tasks are captured.",
			"Set appVersion from a build-time variable (git SHA or package version), never a constant; release comparisons depend on it.",
			"To join browser and backend traces, set network.backendCorrelation.enabled and list cross-origin API origins in corsAllowedOrigins; those APIs must allow the traceparent header.",
			"Call L9RUM.identify({ id, email }) after login and L9RUM.clearUser() on logout.",
			"To enable Session Replay, add sessionReplay: { enabled: true, privacyLevel: \"mask\", sampleRate: 100 } (or remoteConfig: true to manage policy from Last9 Replay Settings) and run L9RUM.previewSessionReplayPrivacy() on a test page before lowering sampleRate.",
		}
	}
	return []string{
		"Create one Client token per platform in Last9 Settings → Ingestion Tokens: allowed origin android://<package-name> for Android and ios://<bundle-id> for iOS. Pass the matching token and origin pair at startup; a mismatched origin is rejected.",
		"Add the SDK dependency as the docs page describes (CDN Maven for Android, CDN podspec for iOS).",
		"Initialize at app entry, before the first screen renders.",
		"Set serviceVersion from the build (version name or build number), never a constant.",
	}
}

func verifySteps(platform string) []string {
	if platform == "web" {
		return []string{
			"Keep sampleRate: 100 while verifying; the SDK default is 40, so a test session may not be sampled.",
			"In the browser console run: await L9RUM.sendTestEvent(). ok: true means Last9 accepted it; an error such as \"token origin not allowed\" names the fix, and \"session_not_sampled\" means sampling dropped the session.",
			"Then call list_rum_applications: the app should show setup_state active within a few minutes.",
			"If Session Replay is enabled, call get_session_replay (omit session_id) to confirm recordings arrive; an unavailable error indicates missing replay viewer access, replay not enabled for this workspace, or an invalid time range.",
		}
	}
	return []string{
		"Call L9Rum.sendTestEvent after initialize (SDK 1.14.0 and later) and check its result.",
		"Then call list_rum_applications: the app should show setup_state active within a few minutes.",
	}
}
