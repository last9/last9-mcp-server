package loops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

// Every create is a simulating draft whatever the caller asks; going live is a separate,
// user-confirmed lifecycle change.
const (
	createStatus     = "draft"
	createActionMode = "simulated"
)

// CreateLoopInput is the caller-controlled part of a create; the safe defaults are fixed.
type CreateLoopInput struct {
	Name            string
	TemplateSlug    string
	Inputs          map[string]any
	ClientRequestID string
}

// ClientRequestIDField is the wire name of the idempotency key. POST /loops/loops validates its
// body strictly, so until the API accepts this key it rejects it with this field named.
const ClientRequestIDField = "clientRequestId"

type createLoopBody struct {
	Name            string         `json:"name,omitempty"`
	TemplateSlug    string         `json:"templateSlug,omitempty"`
	Inputs          map[string]any `json:"inputs,omitempty"`
	ClientRequestID string         `json:"clientRequestId,omitempty"`
	Status          string         `json:"status"`
	ActionMode      string         `json:"actionMode"`
}

// CreateLoop calls POST /loops/loops.
func CreateLoop(ctx context.Context, c *last9api.Client, in CreateLoopInput) (*Detail, error) {
	const op = "create loop"
	body := createLoopBody{
		Name:            in.Name,
		TemplateSlug:    in.TemplateSlug,
		Inputs:          in.Inputs,
		ClientRequestID: in.ClientRequestID,
		Status:          createStatus,
		ActionMode:      createActionMode,
	}
	var raw json.RawMessage
	if err := c.Do(ctx, op, last9api.Request{Method: http.MethodPost, Path: pathLoops, Body: body}, &raw, last9api.WithMaxResponseBytes(maxResponseBytes)); err != nil {
		return nil, mapError(err)
	}
	detail, err := decodeDetail(unwrapObject(raw, "loop", "automation"))
	if err != nil {
		return nil, utils.MarkUnusableWriteResponse(fmt.Errorf("%s: %w", op, err))
	}
	if detail.ID == "" {
		return nil, utils.MarkUnusableWriteResponse(errors.New("created loop response has no id"))
	}
	return detail, nil
}

// Rejection is the structured reason the Loops API gave for refusing a write.
type Rejection struct {
	StatusCode int
	Code       string
	Message    string
	Field      string
}

// RejectionOf extracts the API's error envelope from a 4xx write failure. When the body
// has no error.message (another envelope shape, or not JSON), Message falls back to the
// sanitized, size-bounded body and then the status text, so a reason is never blank.
func RejectionOf(err error) (Rejection, bool) {
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode < 400 || upstream.StatusCode >= 500 {
		return Rejection{}, false
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Field   string `json:"field"`
		} `json:"error"`
	}
	_ = json.Unmarshal([]byte(upstream.Body), &envelope)
	message := cmp.Or(envelope.Error.Message, upstream.Body, http.StatusText(upstream.StatusCode))
	return Rejection{
		StatusCode: upstream.StatusCode,
		Code:       envelope.Error.Code,
		Message:    message,
		Field:      envelope.Error.Field,
	}, true
}

func unwrapObject(raw json.RawMessage, keys ...string) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	for _, key := range keys {
		if v, ok := obj[key]; ok && len(v) > 0 && string(v) != "null" {
			return v
		}
	}
	return raw
}
