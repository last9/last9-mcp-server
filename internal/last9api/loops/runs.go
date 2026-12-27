package loops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const (
	pathLoopRuns          = pathLoopByID + "/runs"
	pathLoopsTest         = pathLoops + "/test"
	maxOutputPreviewRunes = 1000
)

// RunLoopInput is the POST body; Event is the trigger payload the run starts from.
type RunLoopInput struct {
	DryRun bool           `json:"dryRun"`
	Event  map[string]any `json:"event,omitempty"`
}

// PreviewLoopInput is the POST body for POST /loops/loops/test.
type PreviewLoopInput struct {
	TemplateSlug string         `json:"templateSlug,omitempty"`
	Inputs       map[string]any `json:"inputs,omitempty"`
	Graph        map[string]any `json:"graph,omitempty"`
	Event        map[string]any `json:"event,omitempty"`
	Name         string         `json:"name,omitempty"`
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

// PreviewLoop calls POST /loops/loops/test to dry-run a starter template or unsaved graph
// without persisting any draft loop or run rows.
func PreviewLoop(ctx context.Context, c *last9api.Client, in PreviewLoopInput) (*RunLoopResponse, error) {
	const op = "preview loop"
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPost, Path: pathLoopsTest, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	type wireStep struct {
		NodeID      string          `json:"nodeId"`
		NodeIDSnake string          `json:"node_id"`
		Label       string          `json:"label"`
		Status      string          `json:"status"`
		Error       *string         `json:"error"`
		Warning     string          `json:"warning"`
		Output      json.RawMessage `json:"output"`
	}
	var envelope struct {
		Run   json.RawMessage `json:"run"`
		Steps []wireStep      `json:"steps"`
	}
	_ = json.Unmarshal(raw, &envelope)
	inner := raw
	if len(envelope.Run) > 0 && string(envelope.Run) != "null" {
		inner = envelope.Run
	}
	var wire struct {
		ID          string     `json:"id"`
		RunID       string     `json:"run_id"`
		RunIDCamel  string     `json:"runId"`
		Status      string     `json:"status"`
		DryRun      *bool      `json:"dryRun"`
		DryRunSnake *bool      `json:"dry_run"`
		Steps       []wireStep `json:"steps"`
	}
	if json.Unmarshal(inner, &wire) != nil || (wire.RunID == "" && wire.RunIDCamel == "" && wire.ID == "") {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain a run id"))
	}
	steps := envelope.Steps
	if len(steps) == 0 {
		steps = wire.Steps
	}
	out := &RunLoopResponse{
		RunID:  wire.RunID,
		Status: wire.Status,
		DryRun: true,
		Steps:  make([]RunStep, 0, len(steps)),
	}
	if out.RunID == "" {
		out.RunID = wire.RunIDCamel
	}
	if out.RunID == "" {
		out.RunID = wire.ID
	}
	// The preview contract is dry-run only: the API always affirms dryRun, so a false or
	// missing flag fails closed rather than relabelling an unconfirmed run as a preview.
	confirmed := (wire.DryRun != nil || wire.DryRunSnake != nil) &&
		(wire.DryRun == nil || *wire.DryRun) && (wire.DryRunSnake == nil || *wire.DryRunSnake)
	if !confirmed {
		return nil, fmt.Errorf("%s: the API did not confirm run %s was a dry run; its steps may have taken real actions, so check its runs before retrying", op, out.RunID)
	}
	for _, s := range steps {
		nodeID := s.NodeID
		if nodeID == "" {
			nodeID = s.NodeIDSnake
		}
		step := RunStep{
			NodeID:        nodeID,
			Label:         s.Label,
			Status:        s.Status,
			Warning:       utils.SanitizeUpstreamBody(s.Warning),
			OutputPreview: compactOutputPreview(s.Output),
		}
		if s.Error != nil {
			step.Error = utils.SanitizeUpstreamBody(*s.Error)
		}
		out.Steps = append(out.Steps, step)
	}
	return out, nil
}

// compactOutputPreview redacts a step output and bounds it to maxOutputPreviewRunes,
// counting the truncation marker.
// A string output is decoded first, so it reads as text and escapes cannot hide secrets.
func compactOutputPreview(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		trimmed = text
	}
	sanitized := utils.RedactUpstreamText(trimmed)
	if utf8.RuneCountInString(sanitized) <= maxOutputPreviewRunes {
		return sanitized
	}
	runes := []rune(sanitized)
	return string(runes[:maxOutputPreviewRunes-1]) + "…"
}
