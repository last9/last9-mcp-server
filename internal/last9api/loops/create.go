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

const (
	createStatus     = "draft"
	createActionMode = "simulated"
)

// ClientRequestIDField is the wire name of the optional create idempotency key.
const ClientRequestIDField = "clientRequestId"

// CreateLoopInput is the caller-controlled part of a create; safe defaults are fixed.
type CreateLoopInput struct {
	Name            string
	TemplateSlug    string
	Inputs          map[string]any
	ClientRequestID string
}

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
	detail, err := decodeDetail(raw)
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

// RejectionOf extracts the API's error envelope from a 4xx write failure. Decoding undoes
// JSON escapes that hid URLs and tokens from the body's own sanitizing, so it sanitizes again.
func RejectionOf(err error) (Rejection, bool) {
	var upstream *utils.UpstreamHTTPError
	if !errors.As(err, &upstream) || upstream.StatusCode < 400 || upstream.StatusCode >= 500 {
		return Rejection{}, false
	}
	var envelope struct {
		Code    string          `json:"code"`
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal([]byte(upstream.Body), &envelope)
	// "error" is either a bare message string or an object carrying code, message and field.
	var errorText string
	var errorObject struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Field   string `json:"field"`
	}
	if json.Unmarshal(envelope.Error, &errorText) != nil {
		_ = json.Unmarshal(envelope.Error, &errorObject)
	}
	message := cmp.Or(errorObject.Message, errorText, envelope.Message, upstream.Body, http.StatusText(upstream.StatusCode))
	code := cmp.Or(errorObject.Code, envelope.Code)
	return Rejection{
		StatusCode: upstream.StatusCode,
		Code:       code,
		Message:    utils.SanitizeUpstreamBody(message),
		Field:      utils.SanitizeUpstreamBody(errorObject.Field),
	}, true
}
