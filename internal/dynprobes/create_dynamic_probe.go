package dynprobes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type CreateDynamicProbeArgs struct {
	ServiceName   string  `json:"service_name,omitempty" jsonschema:"Optional service name filter"`
	PathPrefix    string  `json:"path_prefix,omitempty" jsonschema:"Optional HTTP path prefix filter (e.g. /v1/orders)"`
	Method        string  `json:"method,omitempty" jsonschema:"Optional HTTP method filter (e.g. GET, POST)"`
	MinStatus     int     `json:"min_status,omitempty" jsonschema:"Optional minimum HTTP status code filter (e.g. 500)"`
	MinDurationMs float64 `json:"min_duration_ms,omitempty" jsonschema:"Optional minimum latency filter in milliseconds"`
	MaxCaptures   int     `json:"max_captures,omitempty" jsonschema:"Maximum exchanges to capture before auto-disarm (default 25, server max 100)"`
	TTLSeconds    int     `json:"ttl_seconds,omitempty" jsonschema:"Probe lifetime in seconds (default 120, server max 600)"`
	CaptureBodies bool    `json:"capture_bodies,omitempty" jsonschema:"Opt-in redacted request/response body prefix capture (default false)"`
}

// Caps the sensor documents; zero means "use the sensor default" for both.
const (
	maxProbeCaptures   = 100
	maxProbeTTLSeconds = 600
)

// validate rejects out-of-range filters and limits before the probe is armed, so an
// agent gets a per-argument error instead of whatever the sensor does with them.
func (a CreateDynamicProbeArgs) validate() error {
	var errs []error
	if a.MinStatus != 0 && (a.MinStatus < 100 || a.MinStatus > 599) {
		errs = append(errs, fmt.Errorf("min_status must be an HTTP status code from 100 to 599, got %d", a.MinStatus))
	}
	if a.MinDurationMs < 0 {
		errs = append(errs, fmt.Errorf("min_duration_ms must not be negative, got %v", a.MinDurationMs))
	}
	if a.MaxCaptures < 0 || a.MaxCaptures > maxProbeCaptures {
		errs = append(errs, fmt.Errorf("max_captures must be from 1 to %d (omit for the default), got %d", maxProbeCaptures, a.MaxCaptures))
	}
	if a.TTLSeconds < 0 || a.TTLSeconds > maxProbeTTLSeconds {
		errs = append(errs, fmt.Errorf("ttl_seconds must be from 1 to %d (omit for the default), got %d", maxProbeTTLSeconds, a.TTLSeconds))
	}
	return errors.Join(errs...)
}

func NewCreateDynamicProbeHandler(client *http.Client, cfg models.Config) mcp.ToolHandlerFor[CreateDynamicProbeArgs, any] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args CreateDynamicProbeArgs) (*mcp.CallToolResult, any, error) {
		if err := args.validate(); err != nil {
			return errResult(err), nil, nil
		}
		api, err := newAPIClient(client, cfg)
		if err != nil {
			return errResult(err), nil, nil
		}
		data, _, err := api.do(ctx, http.MethodPost, "/debug/probes", args)
		if err != nil {
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &unknown) {
				return nil, nil, err
			}
			return errResult(err), nil, nil
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(data, &created); err != nil {
			return nil, nil, utils.MarkUnusableWriteResponse(fmt.Errorf("invalid create dynamic probe response: %w", err))
		}
		if strings.TrimSpace(created.ID) == "" {
			return nil, nil, utils.MarkUnusableWriteResponse(errors.New("invalid create dynamic probe response: API response is missing id"))
		}
		return textResult(bytes.TrimSpace(data)), nil, nil
	}
}
