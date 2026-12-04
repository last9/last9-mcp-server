package main

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEnsureInitializedParamsMaterializesOmittedParams(t *testing.T) {
	req := &mcp.InitializedRequest{}
	called := false
	next := func(_ context.Context, _ string, got mcp.Request) (mcp.Result, error) {
		called = true
		if !mcp.HasParams(got) {
			t.Error("initialized request params remain omitted")
		}
		return nil, nil
	}

	if _, err := ensureInitializedParams(next)(context.Background(), "notifications/initialized", req); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("next middleware was not called")
	}
}

func TestEnsureInitializedParamsLeavesOtherRequestsUnchanged(t *testing.T) {
	req := &mcp.ListToolsRequest{}
	next := func(_ context.Context, _ string, got mcp.Request) (mcp.Result, error) {
		if got != req {
			t.Error("request was replaced")
		}
		if mcp.HasParams(got) {
			t.Error("omitted list params were materialized")
		}
		return nil, nil
	}

	if _, err := ensureInitializedParams(next)(context.Background(), "tools/list", req); err != nil {
		t.Fatal(err)
	}
}
