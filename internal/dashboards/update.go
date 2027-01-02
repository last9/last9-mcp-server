package dashboards

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apidashboards "last9-mcp/internal/last9api/dashboards"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func NewUpdateDashboardHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, UpdateDashboardArgs) (*mcp.CallToolResult, any, error) {
	dlBuilder := deeplink.NewBuilderForConfig(cfg)
	return func(ctx context.Context, _ *mcp.CallToolRequest, args UpdateDashboardArgs) (*mcp.CallToolResult, any, error) {
		if err := validateID(args.ID); err != nil {
			return nil, nil, err
		}
		var changeNote string
		args.Dashboard, changeNote = bucketTimeCharts(args.Dashboard)
		if err := validateDashboardRequest(args.Dashboard); err != nil {
			return nil, nil, err
		}
		if err := validateMetadata(args.Metadata); err != nil {
			return nil, nil, err
		}

		payload, err := marshalDashboardRequest(args.DashboardRequest)
		if err != nil {
			return nil, nil, err
		}

		lock, err := readDashboardLock(ctx, client, cfg, args.ID)
		if err != nil {
			return nil, nil, err
		}
		if lock.locked() {
			return lockedResult(lock), nil, nil
		}

		api := last9api.NewClient(client, cfg)
		body, err := apidashboards.UpdateDashboard(ctx, api, args.ID, payload)
		if err != nil && upstreamLockedRefusal(err) {
			return lockedResult(lock), nil, nil
		}
		if err != nil && isForbidden(err) {
			return forbiddenWriteResult(err, upstreamBuiltInReadonlyRefusal(err)), nil, nil
		}
		if err != nil {
			return nil, nil, mapDashboardAPIError(err)
		}
		if err := requireDashboardInResponse(body); err != nil {
			return nil, nil, err
		}

		stored, err := apidashboards.GetDashboard(ctx, api, args.ID)
		if err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("updated dashboard could not be read back: %w", mapDashboardFetchError(args.ID, err)))
		}
		if stored == nil || stored.Dashboard == nil {
			return nil, nil, utils.MarkUnusableWriteResponse(errors.New("updated dashboard readback has no dashboard"))
		}
		storedBody, err := json.Marshal(stored)
		if err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("updated dashboard could not be encoded: %w", err))
		}
		return textResultWithDashboardLink(dlBuilder, withChangeNote(withDashboardLockState(storedBody, cfg.ToolFilter), changeNote), args.ID), nil, nil
	}
}
