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
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/telemetry/logs"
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
	return hasZeroCount(text.Text)
}

func hasZeroCount(s string) bool {
	sc := countScanner{s: s}
	sc.skipWS()
	if sc.i >= len(sc.s) {
		return false
	}
	if sc.consumeLiteral("null") {
		sc.skipWS()
		return sc.i == len(sc.s)
	}
	if sc.s[sc.i] != '{' {
		return false
	}
	sc.i++
	sc.skipWS()
	count := 0
	if sc.i < len(sc.s) && sc.s[sc.i] == '}' {
		sc.i++
		sc.skipWS()
		return sc.i == len(sc.s)
	}
	for {
		rawKey, hasEscape, ok := sc.scanString()
		if !ok {
			return false
		}
		sc.skipWS()
		if sc.i >= len(sc.s) || sc.s[sc.i] != ':' {
			return false
		}
		sc.i++
		sc.skipWS()
		if isCountKey(rawKey, hasEscape) {
			// encoding/json leaves an int unchanged on null, so a later
			// duplicate null keeps the earlier count.
			if !sc.consumeLiteral("null") {
				tok, isInt, ok := sc.scanNumber()
				if !ok || !isInt {
					return false
				}
				n, err := strconv.ParseInt(tok, 10, strconv.IntSize)
				if err != nil {
					return false
				}
				count = int(n)
			}
		} else if !sc.skipValue(1) {
			return false
		}
		sc.skipWS()
		if sc.i >= len(sc.s) {
			return false
		}
		if sc.s[sc.i] == '}' {
			sc.i++
			sc.skipWS()
			return sc.i == len(sc.s) && count == 0
		}
		if sc.s[sc.i] != ',' {
			return false
		}
		sc.i++
		sc.skipWS()
	}
}

func isCountKey(raw string, hasEscape bool) bool {
	if !hasEscape {
		return len(raw) == len("count") && strings.EqualFold(raw, "count")
	}
	var decoded string
	return json.Unmarshal([]byte(`"`+raw+`"`), &decoded) == nil && strings.EqualFold(decoded, "count")
}

type countScanner struct {
	s string
	i int
}

func (sc *countScanner) skipWS() {
	for sc.i < len(sc.s) {
		switch sc.s[sc.i] {
		case ' ', '\t', '\r', '\n':
			sc.i++
		default:
			return
		}
	}
}

func (sc *countScanner) consumeLiteral(lit string) bool {
	if strings.HasPrefix(sc.s[sc.i:], lit) {
		sc.i += len(lit)
		return true
	}
	return false
}

func (sc *countScanner) scanString() (inner string, hasEscape, ok bool) {
	if sc.i >= len(sc.s) || sc.s[sc.i] != '"' {
		return "", false, false
	}
	sc.i++
	start := sc.i
	for sc.i < len(sc.s) {
		c := sc.s[sc.i]
		if c == '"' {
			inner = sc.s[start:sc.i]
			sc.i++
			return inner, hasEscape, true
		}
		if c == '\\' {
			hasEscape = true
			sc.i++
			if sc.i >= len(sc.s) {
				return "", false, false
			}
			switch sc.s[sc.i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				sc.i++
			case 'u':
				if sc.i+5 > len(sc.s) {
					return "", false, false
				}
				for j := 1; j <= 4; j++ {
					if !isHexDigit(sc.s[sc.i+j]) {
						return "", false, false
					}
				}
				sc.i += 5
			default:
				return "", false, false
			}
			continue
		}
		if c < 0x20 {
			return "", false, false
		}
		sc.i++
	}
	return "", false, false
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func (sc *countScanner) scanNumber() (tok string, isInt, ok bool) {
	start := sc.i
	isInt = true
	if sc.i < len(sc.s) && sc.s[sc.i] == '-' {
		sc.i++
	}
	if sc.i >= len(sc.s) {
		return "", false, false
	}
	if sc.s[sc.i] == '0' {
		sc.i++
	} else if sc.s[sc.i] >= '1' && sc.s[sc.i] <= '9' {
		sc.i++
		for sc.i < len(sc.s) && sc.s[sc.i] >= '0' && sc.s[sc.i] <= '9' {
			sc.i++
		}
	} else {
		return "", false, false
	}
	if sc.i < len(sc.s) && sc.s[sc.i] == '.' {
		isInt = false
		sc.i++
		if sc.i >= len(sc.s) || sc.s[sc.i] < '0' || sc.s[sc.i] > '9' {
			return "", false, false
		}
		for sc.i < len(sc.s) && sc.s[sc.i] >= '0' && sc.s[sc.i] <= '9' {
			sc.i++
		}
	}
	if sc.i < len(sc.s) && (sc.s[sc.i] == 'e' || sc.s[sc.i] == 'E') {
		isInt = false
		sc.i++
		if sc.i < len(sc.s) && (sc.s[sc.i] == '+' || sc.s[sc.i] == '-') {
			sc.i++
		}
		if sc.i >= len(sc.s) || sc.s[sc.i] < '0' || sc.s[sc.i] > '9' {
			return "", false, false
		}
		for sc.i < len(sc.s) && sc.s[sc.i] >= '0' && sc.s[sc.i] <= '9' {
			sc.i++
		}
	}
	return sc.s[start:sc.i], isInt, true
}

func (sc *countScanner) skipValue(depth int) bool {
	if depth > 10000 || sc.i >= len(sc.s) {
		return false
	}
	switch sc.s[sc.i] {
	case '"':
		_, _, ok := sc.scanString()
		return ok
	case '{':
		sc.i++
		sc.skipWS()
		if sc.i < len(sc.s) && sc.s[sc.i] == '}' {
			sc.i++
			return true
		}
		for {
			if _, _, ok := sc.scanString(); !ok {
				return false
			}
			sc.skipWS()
			if sc.i >= len(sc.s) || sc.s[sc.i] != ':' {
				return false
			}
			sc.i++
			sc.skipWS()
			if !sc.skipValue(depth + 1) {
				return false
			}
			sc.skipWS()
			if sc.i >= len(sc.s) {
				return false
			}
			if sc.s[sc.i] == '}' {
				sc.i++
				return true
			}
			if sc.s[sc.i] != ',' {
				return false
			}
			sc.i++
			sc.skipWS()
		}
	case '[':
		sc.i++
		sc.skipWS()
		if sc.i < len(sc.s) && sc.s[sc.i] == ']' {
			sc.i++
			return true
		}
		for {
			if !sc.skipValue(depth + 1) {
				return false
			}
			sc.skipWS()
			if sc.i >= len(sc.s) {
				return false
			}
			if sc.s[sc.i] == ']' {
				sc.i++
				return true
			}
			if sc.s[sc.i] != ',' {
				return false
			}
			sc.i++
			sc.skipWS()
		}
	case 't':
		return sc.consumeLiteral("true")
	case 'f':
		return sc.consumeLiteral("false")
	case 'n':
		return sc.consumeLiteral("null")
	default:
		_, _, ok := sc.scanNumber()
		return ok
	}
}

func replaceServiceName[In any](in In, choice string) (In, error) {
	if args, ok := any(in).(logs.GetServiceLogsArgs); ok {
		args.ServiceName = choice
		return any(args).(In), nil
	}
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
