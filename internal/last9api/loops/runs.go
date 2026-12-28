package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const (
	pathLoopRuns = pathLoopByID + "/runs"
	pathRuns     = "/loops/runs"

	// The service fits run responses under 3 MiB, and nothing above 4 MiB gets
	// through upstream, so a full step drilldown needs more than the 1 MiB default.
	maxRunResponseBytes = 4 << 20
)

// RunLoopInput is the POST body; Event is the trigger payload the run starts from.
type RunLoopInput struct {
	DryRun bool           `json:"dryRun"`
	Event  map[string]any `json:"event,omitempty"`
}

// RunStep is one node's outcome in a run (agent-facing snake_case).
type RunStep struct {
	NodeID        string `json:"node_id"`
	Label         string `json:"label,omitempty"`
	Status        string `json:"status,omitempty"`
	Error         string `json:"error,omitempty"`
	Warning       string `json:"warning,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
}

// RunLoopResponse is run_loop output: the run and its step summaries, never node config.
type RunLoopResponse struct {
	RunID  string    `json:"run_id"`
	Status string    `json:"status,omitempty"`
	DryRun bool      `json:"dry_run"`
	Steps  []RunStep `json:"steps"`
}

// RunLoop calls POST /loops/loops/{id}/runs.
func RunLoop(ctx context.Context, c *last9api.Client, id string, in RunLoopInput) (*RunLoopResponse, error) {
	const op = "run loop"
	path := fmt.Sprintf(pathLoopRuns, url.PathEscape(id))
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPost, Path: path, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	raw = unwrapObject(raw, "run")
	var wire struct {
		ID          string `json:"id"`
		RunID       string `json:"run_id"`
		RunIDCamel  string `json:"runId"`
		Status      string `json:"status"`
		DryRun      *bool  `json:"dryRun"`
		DryRunSnake *bool  `json:"dry_run"`
		Steps       []struct {
			NodeID      string  `json:"nodeId"`
			NodeIDSnake string  `json:"node_id"`
			Label       string  `json:"label"`
			Status      string  `json:"status"`
			Error       *string `json:"error"`
			Warning     string  `json:"warning"`
		} `json:"steps"`
	}
	if json.Unmarshal(raw, &wire) != nil || (wire.RunID == "" && wire.RunIDCamel == "" && wire.ID == "") {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain a run id"))
	}
	out := &RunLoopResponse{
		RunID:  wire.RunID,
		Status: wire.Status,
		DryRun: in.DryRun,
		Steps:  make([]RunStep, 0, len(wire.Steps)),
	}
	if out.RunID == "" {
		out.RunID = wire.RunIDCamel
	}
	if out.RunID == "" {
		out.RunID = wire.ID
	}
	if wire.DryRun != nil {
		out.DryRun = *wire.DryRun
	} else if wire.DryRunSnake != nil {
		out.DryRun = *wire.DryRunSnake
	}
	for _, s := range wire.Steps {
		nodeID := s.NodeID
		if nodeID == "" {
			nodeID = s.NodeIDSnake
		}
		step := RunStep{
			NodeID:  nodeID,
			Label:   s.Label,
			Status:  s.Status,
			Warning: utils.SanitizeUpstreamBody(s.Warning),
		}
		if s.Error != nil {
			step.Error = utils.SanitizeUpstreamBody(*s.Error)
		}
		out.Steps = append(out.Steps, step)
	}
	return out, nil
}

// LoopRunSummaryStep is one step in a token-budgeted run summary.
type LoopRunSummaryStep struct {
	ID            string `json:"id,omitempty"`
	Seq           int    `json:"seq,omitempty"`
	NodeID        string `json:"node_id"`
	NodeKind      string `json:"node_kind,omitempty"`
	Label         string `json:"label,omitempty"`
	Status        string `json:"status,omitempty"`
	DurationMs    int64  `json:"duration_ms,omitempty"`
	Error         string `json:"error,omitempty"`
	Warning       string `json:"warning,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
}

// LoopRunDetail is returned by get_loop_run (compact summary or single-step drilldown).
type LoopRunDetail struct {
	RunID        string               `json:"run_id"`
	TemplateName string               `json:"template_name,omitempty"`
	Status       string               `json:"status,omitempty"`
	DryRun       bool                 `json:"dry_run"`
	Error        string               `json:"error,omitempty"`
	StartedAt    string               `json:"started_at,omitempty"`
	FinishedAt   string               `json:"finished_at,omitempty"`
	DurationMs   int64                `json:"duration_ms,omitempty"`
	Steps        []LoopRunSummaryStep `json:"steps,omitempty"`
	Step         *LoopRunStepDetail   `json:"step,omitempty"`
}

// LoopRunStepDetail holds one step's full sanitized input/output for drilldown.
type LoopRunStepDetail struct {
	ID         string          `json:"id,omitempty"`
	Seq        int             `json:"seq,omitempty"`
	NodeID     string          `json:"node_id"`
	NodeKind   string          `json:"node_kind,omitempty"`
	Label      string          `json:"label,omitempty"`
	Status     string          `json:"status,omitempty"`
	DurationMs int64           `json:"duration_ms,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	Warning    string          `json:"warning,omitempty"`
}

// GetLoopRun calls GET /loops/runs?id=<runID>&view=summary or &stepId=<stepID>.
func GetLoopRun(ctx context.Context, c *last9api.Client, runID, stepID string) (*LoopRunDetail, error) {
	const op = "get loop run"
	q := url.Values{}
	q.Set("id", runID)
	if stepID != "" {
		q.Set("stepId", stepID)
	} else {
		q.Set("view", "summary")
	}
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodGet, Path: pathRuns + "?" + q.Encode()}, &raw, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(maxRunResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	var wire struct {
		TemplateName string `json:"templateName"`
		Run          struct {
			ID         string  `json:"id"`
			Status     string  `json:"status"`
			DryRun     bool    `json:"dryRun"`
			Error      *string `json:"error"`
			StartedAt  string  `json:"startedAt"`
			FinishedAt string  `json:"finishedAt"`
			DurationMs int64   `json:"durationMs"`
		} `json:"run"`
		Steps []struct {
			ID            string  `json:"id"`
			Seq           int     `json:"seq"`
			NodeID        string  `json:"nodeId"`
			NodeKind      string  `json:"nodeKind"`
			Label         string  `json:"label"`
			Status        string  `json:"status"`
			DurationMs    int64   `json:"durationMs"`
			Error         *string `json:"error"`
			Warning       *string `json:"warning"`
			OutputPreview *string `json:"outputPreview"`
		} `json:"steps"`
		Step *struct {
			ID         string          `json:"id"`
			Seq        int             `json:"seq"`
			NodeID     string          `json:"nodeId"`
			NodeKind   string          `json:"nodeKind"`
			Label      string          `json:"label"`
			Status     string          `json:"status"`
			DurationMs int64           `json:"durationMs"`
			Input      json.RawMessage `json:"input"`
			Output     json.RawMessage `json:"output"`
			Error      *string         `json:"error"`
			Warning    *string         `json:"warning"`
		} `json:"step"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || wire.Run.ID == "" {
		return nil, errors.New(op + ": response did not contain a run id")
	}
	out := &LoopRunDetail{
		RunID:        wire.Run.ID,
		TemplateName: wire.TemplateName,
		Status:       wire.Run.Status,
		DryRun:       wire.Run.DryRun,
		StartedAt:    wire.Run.StartedAt,
		FinishedAt:   wire.Run.FinishedAt,
		DurationMs:   wire.Run.DurationMs,
	}
	if wire.Run.Error != nil {
		out.Error = utils.SanitizeUpstreamBody(*wire.Run.Error)
	}
	// A backend without step drilldown ignores stepId and returns the summary.
	if stepID != "" && wire.Step == nil {
		return nil, fmt.Errorf("%s: response did not contain step %q; omit step_id to get the run summary", op, stepID)
	}
	if wire.Step != nil {
		st := &LoopRunStepDetail{
			ID:         wire.Step.ID,
			Seq:        wire.Step.Seq,
			NodeID:     wire.Step.NodeID,
			NodeKind:   wire.Step.NodeKind,
			Label:      wire.Step.Label,
			Status:     wire.Step.Status,
			DurationMs: wire.Step.DurationMs,
			Input:      wire.Step.Input,
			Output:     wire.Step.Output,
		}
		if wire.Step.Error != nil {
			st.Error = utils.SanitizeUpstreamBody(*wire.Step.Error)
		}
		if wire.Step.Warning != nil {
			st.Warning = utils.SanitizeUpstreamBody(*wire.Step.Warning)
		}
		out.Step = st
	} else {
		out.Steps = make([]LoopRunSummaryStep, 0, len(wire.Steps))
		for _, s := range wire.Steps {
			item := LoopRunSummaryStep{
				ID:         s.ID,
				Seq:        s.Seq,
				NodeID:     s.NodeID,
				NodeKind:   s.NodeKind,
				Label:      s.Label,
				Status:     s.Status,
				DurationMs: s.DurationMs,
			}
			if s.Error != nil {
				item.Error = utils.SanitizeUpstreamBody(*s.Error)
			}
			if s.Warning != nil {
				item.Warning = utils.SanitizeUpstreamBody(*s.Warning)
			}
			if s.OutputPreview != nil {
				item.OutputPreview = utils.SanitizeUpstreamBody(*s.OutputPreview)
			}
			out.Steps = append(out.Steps, item)
		}
	}
	return out, nil
}
