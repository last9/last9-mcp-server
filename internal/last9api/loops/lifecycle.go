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

// UpdateLifecycleInput is the PATCH body; nil fields are left unchanged.
// Wire names match automations (camelCase); expectedVersion is required for behavioural changes.
type UpdateLifecycleInput struct {
	Status          *string `json:"status,omitempty"`
	Enabled         *bool   `json:"enabled,omitempty"`
	ActionMode      *string `json:"actionMode,omitempty"`
	ExpectedVersion int64   `json:"expectedVersion"`
}

// GraphIssue describes a single node-level validation failure from a 422 response.
type GraphIssue struct {
	NodeID      string `json:"node_id"`
	NodeIDCamel string `json:"nodeId"`
	Node        string `json:"node"`
	Field       string `json:"field"`
	Message     string `json:"message"`
}

// GraphValidationError preserves structured 422 validation issues parsed from
// the raw response body before UpstreamHTTPError truncates it at 512 bytes.
type GraphValidationError struct {
	Issues    []GraphIssue
	Message   string
	Truncated bool
}

func (e *GraphValidationError) Error() string {
	return "loop graph failed validation"
}

// ParseGraphValidationError parses a 422 validation body into structured issues.
// If the JSON cannot be parsed (for example, after truncation), Truncated is set.
func ParseGraphValidationError(body []byte) *GraphValidationError {
	var envelope struct {
		Message string       `json:"message"`
		Errors  []GraphIssue `json:"errors"`
		Error   struct {
			Message string       `json:"message"`
			Issues  []GraphIssue `json:"issues"`
			Node    string       `json:"node"`
			Field   string       `json:"field"`
		} `json:"error"`
		ErrorDetails struct {
			Message string       `json:"message"`
			Errors  []GraphIssue `json:"errors"`
		} `json:"error_details"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return &GraphValidationError{Truncated: true}
	}
	issues := append([]GraphIssue(nil), envelope.Errors...)
	issues = append(issues, envelope.ErrorDetails.Errors...)
	issues = append(issues, envelope.Error.Issues...)
	if envelope.Error.Node != "" || envelope.Error.Field != "" {
		issues = append(issues, GraphIssue{Node: envelope.Error.Node, Field: envelope.Error.Field, Message: envelope.Error.Message})
	}
	msg := envelope.Error.Message
	if msg == "" {
		msg = envelope.ErrorDetails.Message
	}
	if msg == "" {
		msg = envelope.Message
	}
	return &GraphValidationError{Issues: issues, Message: msg}
}

// UpdateLoopLifecycle calls PATCH /loops/loops/{id}, then re-reads the loop.
func UpdateLoopLifecycle(ctx context.Context, c *last9api.Client, id string, in UpdateLifecycleInput) (*Detail, error) {
	const op = "update loop lifecycle"
	path := fmt.Sprintf(pathLoopByID, url.PathEscape(id))
	var raw json.RawMessage
	errHandler := last9api.WithErrorHandler(func(status int, body []byte) error {
		if status != http.StatusUnprocessableEntity {
			return nil
		}
		if loopsErrorCode(string(body)) == loopsNotEnabled {
			return &NotEnabledError{}
		}
		return ParseGraphValidationError(body)
	})
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPatch, Path: path, Body: in}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes), errHandler); err != nil {
		return nil, mapError(err)
	}
	raw = unwrapObject(raw, "loop", "automation")
	var ack struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &ack) != nil || ack.ID == "" {
		return nil, utils.MarkUnusableWriteResponse(errors.New(op + ": response did not contain the loop"))
	}
	detail, err := GetLoop(ctx, c, id)
	if err != nil {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: updated loop but re-read failed: %w", op, err))
	}
	return detail, nil
}
