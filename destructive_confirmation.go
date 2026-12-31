package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"last9-mcp/internal/alerting"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const destructiveConfirmationRequest = "confirm"

const (
	destructiveConfirmationTTL  = 15 * time.Minute
	maxDestructiveConfirmations = 4096
)

type destructiveEntry struct {
	state   string
	expires time.Time
	prev    *destructiveEntry
	next    *destructiveEntry
}

type destructiveConfirmationStore struct {
	mu     sync.Mutex
	issued map[string]*destructiveEntry
	head   *destructiveEntry
	tail   *destructiveEntry
}

type destructiveConfirmer struct {
	key                 []byte
	states              *destructiveConfirmationStore
	disableElicitation  bool
	noElicitationRefuse map[string]func(json.RawMessage) *mcp.CallToolResult
}

// promptConfirmable is implemented by arguments that carry their own
// confirmation flag for clients without elicitation; an accepted prompt sets
// it, so the user is not asked a second time.
type promptConfirmable interface {
	ConfirmedByPrompt()
}

// promptedWrite is implemented by arguments of a non-delete tool that asks the
// user first; an empty message means this call needs no prompt.
type promptedWrite interface {
	ConfirmationMessage() string
}

type destructiveTargetResolver func(context.Context, json.RawMessage) (*mcp.CallToolResult, string, error)

func deleteNotificationChannelTargetResolver(client *http.Client, cfg models.Config) destructiveTargetResolver {
	return func(ctx context.Context, arguments json.RawMessage) (*mcp.CallToolResult, string, error) {
		var args alerting.DeleteNotificationChannelArgs
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, "", err
		}
		return alerting.ResolveDeleteNotificationChannelTarget(ctx, client, cfg, args.ChannelID)
	}
}

// processDestructiveConfirmations is shared by every registration in the
// process, so a state issued by one toolset's server is accepted by another
// serving the same tool. Replicas do not share it.
var processDestructiveConfirmations = newDestructiveConfirmationStore()

func newDestructiveConfirmationStore() *destructiveConfirmationStore {
	return &destructiveConfirmationStore{issued: make(map[string]*destructiveEntry)}
}

func newDestructiveConfirmer(key []byte, states *destructiveConfirmationStore) *destructiveConfirmer {
	return &destructiveConfirmer{key: key, states: states}
}

func confirmDestructiveWrite[In, Out any](confirmer *destructiveConfirmer, toolName string, next mcp.ToolHandlerFor[In, Out], resolvers ...destructiveTargetResolver) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		// A retry carrying confirmation state is never a legacy call, whatever
		// capabilities it now claims; otherwise a declined delete could run.
		retry := req.Params.RequestState != "" || req.Params.InputResponses != nil
		prompted, isPrompted := any(&in).(promptedWrite)
		if !retry && isPrompted && prompted.ConfirmationMessage() == "" {
			return next(ctx, req, in)
		}
		// Sign the validated arguments rather than the wire bytes, so member
		// order and number spelling cannot invalidate a confirmation.
		arguments, err := json.Marshal(in)
		if err != nil {
			return nil, *new(Out), fmt.Errorf("encode destructive-write arguments: %w", err)
		}
		if !retry && (confirmer.disableElicitation || !supportsFormElicitation(req)) {
			if refuse := confirmer.noElicitationRefuse[toolName]; refuse != nil {
				return refuse(arguments), *new(Out), nil
			}
			return next(ctx, req, in)
		}
		if !retry {
			state, err := newDestructiveState(toolName, arguments, confirmer.key)
			if err != nil {
				return nil, *new(Out), fmt.Errorf("create destructive-write confirmation state: %w", err)
			}
			target := ""
			if len(resolvers) != 0 {
				result, resolved, err := resolvers[0](ctx, req.Params.Arguments)
				if result != nil || err != nil {
					return result, *new(Out), err
				}
				target = resolved
			}
			confirmer.states.issue(state, utils.Now())
			if isPrompted {
				return confirmationResult(prompted.ConfirmationMessage(), "Confirm", state), *new(Out), nil
			}
			return destructiveConfirmationResult(toolName, arguments, state, target), *new(Out), nil
		}
		if !validDestructiveState(req.Params.RequestState, toolName, arguments, confirmer.key) || !confirmer.states.consume(req.Params.RequestState, utils.Now()) {
			return nil, *new(Out), errors.New("invalid destructive-write confirmation state")
		}
		response, ok := req.Params.InputResponses[destructiveConfirmationRequest].(*mcp.ElicitResult)
		if !ok {
			return nil, *new(Out), errors.New("missing destructive-write confirmation response")
		}
		confirmed, _ := response.Content[destructiveConfirmationRequest].(bool)
		if response.Action != "accept" || !confirmed {
			declined := "Deletion declined; nothing was changed."
			if isPrompted {
				declined = "The user declined; nothing was changed."
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: declined}}}, *new(Out), nil
		}
		if confirmable, ok := any(&in).(promptConfirmable); ok {
			confirmable.ConfirmedByPrompt()
		}
		return next(ctx, req, in)
	}
}

// supportsFormElicitation reads the capabilities sent with the request, as
// 2026-07-28 clients do; the SDK falls back to initialize for older clients.
// An empty elicitation capability means form, per the earlier spec.
func supportsFormElicitation(req *mcp.CallToolRequest) bool {
	if req == nil {
		return false
	}
	capabilities := req.ClientCapabilities()
	return capabilities != nil && capabilities.Elicitation != nil &&
		(capabilities.Elicitation.Form != nil || capabilities.Elicitation.URL == nil)
}

func newDestructiveState(toolName string, arguments json.RawMessage, key []byte) (string, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	encodedNonce := base64.RawURLEncoding.EncodeToString(nonce)
	return encodedNonce + "." + destructiveStateMAC(toolName, arguments, encodedNonce, key), nil
}

func validDestructiveState(state, toolName string, arguments json.RawMessage, key []byte) bool {
	nonce, mac, ok := strings.Cut(state, ".")
	if !ok || nonce == "" || mac == "" {
		return false
	}
	want := destructiveStateMAC(toolName, arguments, nonce, key)
	return hmac.Equal([]byte(mac), []byte(want))
}

func destructiveStateMAC(toolName string, arguments json.RawMessage, nonce string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(toolName))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(arguments)
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *destructiveConfirmationStore) issue(state string, now time.Time) {
	expires := now.Add(destructiveConfirmationTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.head != nil && !s.head.expires.After(now) {
		expired := s.head
		s.unlinkLocked(expired)
		delete(s.issued, expired.state)
	}
	entry, exists := s.issued[state]
	if exists {
		s.unlinkLocked(entry)
		entry.expires = expires
	} else {
		if len(s.issued) >= maxDestructiveConfirmations && s.head != nil {
			oldest := s.head
			s.unlinkLocked(oldest)
			delete(s.issued, oldest.state)
		}
		entry = &destructiveEntry{state: state, expires: expires}
		s.issued[state] = entry
	}
	s.insertByExpiryLocked(entry)
}

func (s *destructiveConfirmationStore) consume(state string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.issued[state]
	if !ok {
		return false
	}
	s.unlinkLocked(entry)
	delete(s.issued, state)
	return entry.expires.After(now)
}

func (s *destructiveConfirmationStore) unlinkLocked(entry *destructiveEntry) {
	if entry.prev != nil {
		entry.prev.next = entry.next
	} else {
		s.head = entry.next
	}
	if entry.next != nil {
		entry.next.prev = entry.prev
	} else {
		s.tail = entry.prev
	}
	entry.prev = nil
	entry.next = nil
}

func (s *destructiveConfirmationStore) insertByExpiryLocked(entry *destructiveEntry) {
	if s.tail == nil || !entry.expires.Before(s.tail.expires) {
		entry.prev = s.tail
		if s.tail != nil {
			s.tail.next = entry
		} else {
			s.head = entry
		}
		s.tail = entry
		return
	}
	after := s.tail
	for after.prev != nil && entry.expires.Before(after.prev.expires) {
		after = after.prev
	}
	entry.next = after
	entry.prev = after.prev
	if after.prev != nil {
		after.prev.next = entry
	} else {
		s.head = entry
	}
	after.prev = entry
}

func destructiveConfirmationResult(toolName string, arguments json.RawMessage, state, resolvedTarget string) *mcp.CallToolResult {
	var fields map[string]any
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber() // float64 would round IDs above 2^53
	_ = decoder.Decode(&fields)
	target := toolName
	if resolvedTarget != "" {
		target += " " + resolvedTarget
	}
	if name, ok := fields["name"].(string); ok && name != "" {
		target += fmt.Sprintf(" named %q", name)
	}
	if id, ok := fields["id"].(string); ok && id != "" {
		target += fmt.Sprintf(" (ID %s)", id)
	}
	if loopID, ok := fields["loop_id"].(string); ok && loopID != "" {
		target += fmt.Sprintf(" (loop_id %s)", loopID)
	}
	if entityID, ok := fields["entity_id"].(string); ok && entityID != "" {
		target += fmt.Sprintf(" (entity_id %s)", entityID)
	}
	if channelID, ok := fields["channel_id"].(json.Number); ok && channelID != "0" {
		target += fmt.Sprintf(" (channel_id %s)", channelID)
	}
	return confirmationResult("Permanently delete "+target+"?", "Confirm permanent deletion", state)
}

func confirmationResult(message, title, state string) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{destructiveConfirmationRequest: &mcp.ElicitParams{
			Mode:    "form",
			Message: message,
			RequestedSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{destructiveConfirmationRequest: map[string]any{"type": "boolean", "title": title}},
				"required":   []string{destructiveConfirmationRequest},
			},
		}},
		RequestState: state,
	}
}
