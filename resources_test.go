package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReferenceResourcesAvailableUnderMetricsToolset(t *testing.T) {
	allowed, err := toolsets.Parse("metrics")
	if err != nil {
		t.Fatal(err)
	}

	server, err := last9mcp.NewServerWithOptions("last9-mcp", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	registerReferenceResources(server)

	cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: toolsets.Filter{Tools: allowed}}
	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "resources-test", Version: Version}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	found := map[string]bool{}
	for res, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		found[res.URI] = true
	}
	for _, uri := range []string{resourceURILogjson, resourceURITracejson, resourceURISQL, resourceURIServiceLogs, resourceURIMetrics, resourceURIInvestigation, resourceURIAlerting} {
		if !found[uri] {
			t.Errorf("resource %q missing under metrics toolset", uri)
		}
	}

	read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURILogjson})
	if err != nil {
		t.Fatalf("resources/read logjson: %v", err)
	}
	if len(read.Contents) == 0 || len(read.Contents[0].Text) < 1000 {
		t.Fatalf("logjson resource body too short: %#v", read.Contents)
	}

	metricsRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIMetrics})
	if err != nil {
		t.Fatalf("resources/read metrics: %v", err)
	}
	if len(metricsRead.Contents) == 0 || len(metricsRead.Contents[0].Text) < 500 {
		t.Fatalf("metrics resource body too short: %#v", metricsRead.Contents)
	}

	traceRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURITracejson})
	if err != nil {
		t.Fatalf("resources/read tracejson: %v", err)
	}

	sqlRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURISQL})
	if err != nil {
		t.Fatalf("resources/read sql: %v", err)
	}
	if len(sqlRead.Contents) == 0 || sqlRead.Contents[0].Text != prompts.SQLReference {
		t.Fatalf("sql resource body does not match the embedded manual: %#v", sqlRead.Contents)
	}
	if len(traceRead.Contents) == 0 || len(traceRead.Contents[0].Text) < 1000 {
		t.Fatalf("tracejson resource body too short: %#v", traceRead.Contents)
	}

	serviceLogsRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIServiceLogs})
	if err != nil {
		t.Fatalf("resources/read service_logs: %v", err)
	}
	if len(serviceLogsRead.Contents) == 0 || len(serviceLogsRead.Contents[0].Text) < 500 {
		t.Fatalf("service_logs resource body too short: %#v", serviceLogsRead.Contents)
	}

	investigationRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIInvestigation})
	if err != nil {
		t.Fatalf("resources/read investigation: %v", err)
	}
	if len(investigationRead.Contents) == 0 || len(investigationRead.Contents[0].Text) < 500 {
		t.Fatalf("investigation resource body too short: %#v", investigationRead.Contents)
	}

	alertingRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIAlerting})
	if err != nil {
		t.Fatalf("resources/read alerting: %v", err)
	}
	if len(alertingRead.Contents) == 0 || alertingRead.Contents[0].Text != prompts.AlertingReference {
		t.Fatalf("alerting resource body does not match the embedded manual: %#v", alertingRead.Contents)
	}

	_, err = session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "last9://reference/nope"})
	if err == nil {
		t.Fatal("expected error for unknown resource URI")
	}
	var wireErr *jsonrpc.Error
	if !errors.As(err, &wireErr) || wireErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("unknown resource error = %v, want JSON-RPC %d", err, jsonrpc.CodeInvalidParams)
	}
}
