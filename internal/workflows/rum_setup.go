package workflows

import (
	"context"

	"last9-mcp/internal/prompts"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	rumSetupName        = "rum-setup"
	rumSetupTitle       = "Set Up Real User Monitoring"
	rumSetupDescription = "Install Last9 RUM in a web or mobile app or convert a Datadog RUM init configuration."
)

var rumSetupArgs = []*mcp.PromptArgument{
	{Name: "app", Description: "Application name to report as serviceName", Required: false},
	{Name: "framework", Description: "Target framework (react, nextjs, vue, angular, web, react-native, flutter, ios, android)", Required: false},
	{Name: "env", Description: "Deployment environment (default: production)", Required: false},
}

func rumSetupHandler(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
	var args map[string]string
	if req.Params != nil {
		args = req.Params.Arguments
	}
	return renderWorkflow(rumSetupName, rumSetupDescription, prompts.RUMSetupWorkflow, args, rumSetupArgs)
}

var RUMSetup = Workflow{
	Name:        rumSetupName,
	Title:       rumSetupTitle,
	Description: rumSetupDescription,
	Arguments:   rumSetupArgs,
	Handler:     rumSetupHandler,
}
