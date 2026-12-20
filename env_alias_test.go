package main

import (
	"context"
	"encoding/json"
	"testing"

	"last9-mcp/internal/toolsets"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEnvAliasPair(t *testing.T) {
	tests := []struct {
		name      string
		props     map[string]*jsonschema.Schema
		canonical string
		alias     string
		ok        bool
	}{
		{name: "env only", props: map[string]*jsonschema.Schema{"env": {}}, canonical: "env", alias: "environment", ok: true},
		{name: "environment only", props: map[string]*jsonschema.Schema{"environment": {}}, canonical: "environment", alias: "env", ok: true},
		{name: "both", props: map[string]*jsonschema.Schema{"env": {}, "environment": {}}, ok: false},
		{name: "neither", props: map[string]*jsonschema.Schema{"service": {}}, ok: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotCanon, gotAlias, gotOK := envAliasPair(&jsonschema.Schema{Properties: tc.props})
			if gotCanon != tc.canonical || gotAlias != tc.alias || gotOK != tc.ok {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", gotCanon, gotAlias, gotOK, tc.canonical, tc.alias, tc.ok)
			}
		})
	}
}

func TestNormalizeEnvAlias(t *testing.T) {
	tests := []struct {
		name      string
		canonical string
		alias     string
		in        string
		want      string
	}{
		{name: "env accepts environment", canonical: "env", alias: "environment", in: `{"environment":"prod"}`, want: `{"env":"prod"}`},
		{name: "environment accepts env", canonical: "environment", alias: "env", in: `{"env":"prod"}`, want: `{"environment":"prod"}`},
		{name: "canonical env wins on conflict", canonical: "env", alias: "environment", in: `{"env":"prod","environment":"staging"}`, want: `{"env":"prod"}`},
		{name: "canonical environment wins on conflict", canonical: "environment", alias: "env", in: `{"env":"staging","environment":"prod"}`, want: `{"environment":"prod"}`},
		{name: "blank canonical falls back to alias", canonical: "env", alias: "environment", in: `{"env":"  ","environment":"prod"}`, want: `{"env":"prod"}`},
		{name: "null canonical falls back to alias", canonical: "environment", alias: "env", in: `{"environment":null,"env":"prod"}`, want: `{"environment":"prod"}`},
		{name: "non-string alias left for validator", canonical: "env", alias: "environment", in: `{"environment":123}`, want: `{"environment":123}`},
		{name: "non-string alias with canonical left for validator", canonical: "env", alias: "environment", in: `{"env":"prod","environment":123}`, want: `{"env":"prod","environment":123}`},
		{name: "null alias left for validator", canonical: "env", alias: "environment", in: `{"env":"prod","environment":null}`, want: `{"env":"prod","environment":null}`},
		{name: "no alias untouched", canonical: "env", alias: "environment", in: `{"limit":10}`, want: `{"limit":10}`},
		{name: "preserves large integer", canonical: "env", alias: "environment", in: `{"id":9007199254740993,"environment":"prod"}`, want: `{"env":"prod","id":9007199254740993}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := string(normalizeEnvAlias(tc.canonical, tc.alias, json.RawMessage(tc.in)))
			if got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestCodeModeNormalizesEnvAlias(t *testing.T) {
	type args struct {
		Env string `json:"env,omitempty"`
	}

	var got string
	entry, err := buildCodeModeEntry(
		&mcp.Tool{Name: "get_env_tool"},
		func(_ context.Context, _ *mcp.CallToolRequest, in args) (*mcp.CallToolResult, any, error) {
			got = in.Env
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: in.Env}}}, nil, nil
		},
		func(string) bool { return true },
	)
	if err != nil {
		t.Fatalf("buildCodeModeEntry: %v", err)
	}

	if _, err := entry.Call(context.Background(), map[string]any{"environment": "prod"}); err != nil {
		t.Fatalf("call with environment alias: %v", err)
	}
	if got != "prod" {
		t.Fatalf("got env %q, want prod", got)
	}
}

func TestEnvAliasEndToEnd(t *testing.T) {
	type envArgs struct {
		Env string `json:"env,omitempty"`
	}
	type environmentArgs struct {
		Environment string `json:"environment,omitempty"`
	}

	var gotEnv, gotEnvironment string
	srv := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	if err := registerIfAllowed(srv, gate, &mcp.Tool{Name: "get_env_tool", Annotations: readOnlyTool("Env Tool")},
		func(_ context.Context, _ *mcp.CallToolRequest, args envArgs) (*mcp.CallToolResult, any, error) {
			gotEnv = args.Env
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: args.Env}}}, nil, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := registerIfAllowed(srv, gate, &mcp.Tool{Name: "get_environment_tool", Annotations: readOnlyTool("Environment Tool")},
		func(_ context.Context, _ *mcp.CallToolRequest, args environmentArgs) (*mcp.CallToolResult, any, error) {
			gotEnvironment = args.Environment
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: args.Environment}}}, nil, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Server.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_env_tool", Arguments: map[string]any{"environment": "prod"}}); err != nil {
		t.Fatalf("get_env_tool with environment alias failed: %v", err)
	}
	if gotEnv != "prod" {
		t.Fatalf("got env %q, want prod", gotEnv)
	}

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_environment_tool", Arguments: map[string]any{"env": "staging"}}); err != nil {
		t.Fatalf("get_environment_tool with env alias failed: %v", err)
	}
	if gotEnvironment != "staging" {
		t.Fatalf("got environment %q, want staging", gotEnvironment)
	}

	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_env_tool", Arguments: map[string]any{"env": "prod", "environment": "staging"}}); err != nil {
		t.Fatalf("get_env_tool with conflict failed: %v", err)
	}
	if gotEnv != "prod" {
		t.Fatalf("conflict: got env %q, want canonical prod", gotEnv)
	}

	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "get_env_tool", Arguments: map[string]any{"environment": 42}}); err == nil && (res == nil || !res.IsError) {
		t.Fatalf("expected non-string alias to be rejected, got res=%+v err=%v", res, err)
	}
}
