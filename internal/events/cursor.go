package events

import (
	"bytes"
	"compress/flate"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	cursorVersion   = 1
	cursorRetention = 24 * time.Hour
	maxSeenIDs      = 400
	maxStateEntries = 400
	maxContinuation = 1024 * 1024
)

type cursorState struct {
	Version        int               `json:"v"`
	Event          string            `json:"e"`
	Owner          string            `json:"o,omitempty"`
	SinceMs        int64             `json:"s"`
	LastTimestamp  string            `json:"ts,omitempty"`
	LastID         string            `json:"id,omitempty"`
	Seen           []string          `json:"seen,omitempty"`
	BoundarySeen   []string          `json:"boundary_seen,omitempty"`
	BoundaryHash   string            `json:"boundary_hash,omitempty"`
	BoundaryTarget string            `json:"boundary_target,omitempty"`
	State          map[string]string `json:"st,omitempty"`
	Overflow       bool              `json:"overflow,omitempty"`
	Continuation   string            `json:"c,omitempty"`
}

func cursorOwner(token string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("caller\x00"))
	_, _ = mac.Write([]byte(token))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func encodeCursorContinuation(state cursorState) (string, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	var compressed bytes.Buffer
	w, err := flate.NewWriter(&compressed, flate.BestSpeed)
	if err != nil {
		return "", err
	}
	if _, err := w.Write(raw); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(compressed.Bytes()), nil
}

func decodeCursorContinuation(raw string) (cursorState, error) {
	compressed, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return cursorState{}, err
	}
	r := flate.NewReader(bytes.NewReader(compressed))
	defer r.Close()
	decoded, err := io.ReadAll(io.LimitReader(r, maxContinuation+1))
	if err != nil {
		return cursorState{}, err
	}
	if len(decoded) > maxContinuation {
		return cursorState{}, fmt.Errorf("event cursor continuation exceeds %d bytes", maxContinuation)
	}
	var state cursorState
	if err := json.Unmarshal(decoded, &state); err != nil {
		return cursorState{}, err
	}
	return state, nil
}

func encodeCursor(state cursorState, key []byte) (string, error) {
	state.Version = cursorVersion
	if len(state.Seen) > maxSeenIDs {
		state.Seen = append([]string(nil), state.Seen[len(state.Seen)-maxSeenIDs:]...)
	}
	if len(state.State) > maxStateEntries {
		state.Overflow = true
		state.State = trimStateMap(state.State, maxStateEntries)
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func decodeCursor(raw string, expectedEvent string, now time.Time, key []byte) (cursorState, bool, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, "invalid event cursor")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, "invalid event cursor")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, "invalid event cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, "invalid event cursor")
	}
	var state cursorState
	if err := json.Unmarshal(decoded, &state); err != nil {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, "invalid event cursor")
	}
	if state.Version != cursorVersion || state.Event != expectedEvent || state.SinceMs <= 0 {
		return cursorState{}, false, NewEventsError(CodeInvalidParams, fmt.Sprintf("cursor does not match event %q", expectedEvent))
	}
	issuedAt := time.UnixMilli(state.SinceMs)
	if now.Sub(issuedAt) > cursorRetention {
		return cursorState{}, true, nil
	}
	if state.State == nil {
		state.State = map[string]string{}
	}
	return state, false, nil
}

func hasSeenID(seen []string, id string) bool {
	return slices.Contains(seen, id)
}

func appendSeenID(seen []string, id string) []string {
	if id == "" || hasSeenID(seen, id) {
		return seen
	}
	seen = append(seen, id)
	if len(seen) > maxSeenIDs {
		seen = append([]string(nil), seen[len(seen)-maxSeenIDs:]...)
	}
	return seen
}

func trimStateMap(values map[string]string, limit int) map[string]string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if len(keys) > limit {
		keys = keys[:limit]
	}
	trimmed := make(map[string]string, limit)
	for _, key := range keys {
		trimmed[key] = values[key]
	}
	return trimmed
}
