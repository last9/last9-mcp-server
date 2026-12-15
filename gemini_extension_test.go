package main

import (
	"encoding/json"
	"os"
	"testing"
)

func TestGeminiExtensionManifest(t *testing.T) {
	raw, err := os.ReadFile("gemini-extension.json")
	if err != nil {
		t.Fatal(err)
	}

	var ext struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
		MCPServers  map[string]struct {
			URL     string            `json:"url"`
			Type    string            `json:"type"`
			HTTPURL string            `json:"httpUrl"`
			Command string            `json:"command"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &ext); err != nil {
		t.Fatalf("gemini-extension.json: %v", err)
	}

	pkgRaw, err := os.ReadFile("package.json")
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pkgRaw, &pkg); err != nil {
		t.Fatalf("package.json: %v", err)
	}

	if ext.Name != "last9" {
		t.Fatalf("name = %q, want last9", ext.Name)
	}
	if ext.Version == "" || ext.Version != pkg.Version {
		t.Fatalf("version = %q, want package.json version %q", ext.Version, pkg.Version)
	}
	if ext.Description == "" {
		t.Fatal("description must be set for the Gemini gallery")
	}

	server, ok := ext.MCPServers["last9"]
	if !ok {
		t.Fatal("mcpServers must define last9")
	}
	if server.HTTPURL != "" {
		t.Fatal(`httpUrl is deprecated; use url with type "http"`)
	}
	if server.Command != "" {
		t.Fatal("hosted Gemini extension must not ship a local command")
	}
	if len(server.Headers) != 0 {
		t.Fatal("hosted Gemini extension must not embed auth headers")
	}
	if server.Type != "http" {
		t.Fatalf("type = %q, want http", server.Type)
	}
	if server.URL != "https://app.last9.io/api/mcp?toolsets=investigate&ref=gemini-ext" {
		t.Fatalf("url = %q, want investigate toolset with gemini-ext attribution", server.URL)
	}
}
