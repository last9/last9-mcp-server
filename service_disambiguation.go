package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/utils"
)

const (
	serviceChoiceRequest = "service_name"
	serviceChoiceNone    = "None of these"
)

var errInvalidServiceChoiceState = errors.New("invalid service-name disambiguation state")

type serviceCandidateResolver func(context.Context, string) ([]string, error)

type serviceDisambiguator[In, Out any] struct {
	confirmer *destructiveConfirmer
	toolName  string
	next      mcp.ToolHandlerFor[In, Out]
	resolve   serviceCandidateResolver
}

type serviceChoiceState struct {
	Tool       string          `json:"tool"`
	Arguments  json.RawMessage `json:"arguments"`
	Candidates []string        `json:"candidates"`
	Nonce      string          `json:"nonce"`
}

func disambiguateService[In, Out any](d serviceDisambiguator[In, Out]) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		retry := req.Params.RequestState != "" || req.Params.InputResponses != nil
		if retry {
			state, ok := parseServiceChoiceState(req.Params.RequestState, d.confirmer.key)
			arguments, err := json.Marshal(in)
			if err != nil || !ok || state.Tool != d.toolName || !hmac.Equal(state.Arguments, arguments) || !d.confirmer.states.consume(req.Params.RequestState, utils.Now()) {
				return nil, *new(Out), errInvalidServiceChoiceState
			}
			response, ok := req.Params.InputResponses[serviceChoiceRequest].(*mcp.ElicitResult)
			if !ok {
				return nil, *new(Out), errors.New("missing service-name choice response")
			}
			choice, _ := response.Content[serviceChoiceRequest].(string)
			if response.Action != "accept" || choice == serviceChoiceNone {
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "No service was selected; no additional query was run."}}}, *new(Out), nil
			}
			if !containsString(state.Candidates, choice) {
				return nil, *new(Out), errInvalidServiceChoiceState
			}
			selected, err := replaceServiceName(in, choice)
			if err != nil {
				return nil, *new(Out), err
			}
			return d.next(ctx, req, selected)
		}

		result, out, err := d.next(ctx, req, in)
		if err != nil || !supportsFormElicitation(req) || !emptyServiceResult(result) {
			return result, out, err
		}
		arguments, err := json.Marshal(in)
		if err != nil {
			return nil, *new(Out), err
		}
		var fields map[string]any
		if json.Unmarshal(arguments, &fields) != nil {
			return result, out, nil
		}
		requested, _ := fields[serviceChoiceRequest].(string)
		candidates, resolveErr := d.resolve(ctx, requested)
		if resolveErr != nil {
			slog.WarnContext(ctx, "service-name suggestion fallback failed",
				"tool", d.toolName,
				"error", utils.SanitizeUpstreamBody(resolveErr.Error()),
			)
			return result, out, nil
		}
		if len(candidates) < 2 || len(candidates) > 3 {
			return result, out, nil
		}
		state, err := newServiceChoiceState(serviceChoiceState{Tool: d.toolName, Arguments: arguments, Candidates: candidates}, d.confirmer.key)
		if err != nil {
			return nil, *new(Out), err
		}
		d.confirmer.states.issue(state, utils.Now())
		return serviceChoiceResult(requested, candidates, state), *new(Out), nil
	}
}

func emptyServiceResult(result *mcp.CallToolResult) bool {
	if result == nil || result.IsError || len(result.Content) == 0 {
		return false
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		return false
	}
	var body struct {
		Count int `json:"count"`
	}
	return json.Unmarshal([]byte(text.Text), &body) == nil && body.Count == 0
}

func replaceServiceName[In any](in In, choice string) (In, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return in, err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return in, err
	}
	fields[serviceChoiceRequest] = choice
	raw, err = json.Marshal(fields)
	if err != nil {
		return in, err
	}
	var selected In
	if err := json.Unmarshal(raw, &selected); err != nil {
		return in, err
	}
	return selected, nil
}

func newServiceChoiceState(state serviceChoiceState, key []byte) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	state.Nonce = base64.RawURLEncoding.EncodeToString(nonce)
	payload, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(encoded))
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func parseServiceChoiceState(state string, key []byte) (serviceChoiceState, bool) {
	encoded, signature, ok := strings.Cut(state, ".")
	if !ok {
		return serviceChoiceState{}, false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(encoded))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(signature), []byte(want)) {
		return serviceChoiceState{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return serviceChoiceState{}, false
	}
	var parsed serviceChoiceState
	if json.Unmarshal(payload, &parsed) != nil {
		return serviceChoiceState{}, false
	}
	return parsed, true
}

func serviceChoiceResult(requested string, candidates []string, state string) *mcp.CallToolResult {
	choices := append(append([]string{}, candidates...), serviceChoiceNone)
	return &mcp.CallToolResult{RequestState: state, InputRequests: mcp.InputRequestMap{
		serviceChoiceRequest: &mcp.ElicitParams{Mode: "form", Message: fmt.Sprintf("Which service did you mean by %q?", requested), RequestedSchema: map[string]any{
			"type": "object", "properties": map[string]any{serviceChoiceRequest: map[string]any{"type": "string", "title": "Service", "enum": choices}}, "required": []string{serviceChoiceRequest},
		}},
	}}
}

func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
