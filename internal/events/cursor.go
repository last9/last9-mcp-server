package events

import (
	"bytes"
	"compress/flate"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/auth"
)

const (
	cursorVersion            = 1
	cursorRetention          = 24 * time.Hour
	maxSeenIDs               = 400
	maxStateEntries          = 400
	maxContinuation          = 1024 * 1024
	maxPooledContinuationBuf = 64 * 1024
)

var (
	continuationBufPool = sync.Pool{
		New: func() any { return new(bytes.Buffer) },
	}
	rawJSONBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 8*1024)
			return &b
		},
	}
	sortKeysPool = sync.Pool{
		New: func() any {
			k := make([]string, 0, maxStateEntries)
			return &k
		},
	}
	flateWriterPool = sync.Pool{
		New: func() any {
			w, err := flate.NewWriter(io.Discard, flate.BestSpeed)
			if err != nil {
				panic(err)
			}
			return w
		},
	}
	flateReaderPool = sync.Pool{
		New: func() any { return flate.NewReader(bytes.NewReader(nil)) },
	}
)

func appendJSONString(dst []byte, s string) ([]byte, error) {
	simple := true
	for i := range len(s) {
		b := s[i]
		if b < 0x20 || b >= 0x80 || b == '"' || b == '\\' || b == '<' || b == '>' || b == '&' {
			simple = false
			break
		}
	}
	if simple {
		dst = append(dst, '"')
		dst = append(dst, s...)
		return append(dst, '"'), nil
	}
	quoted, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	return append(dst, quoted...), nil
}

func appendJSONStringSlice(dst []byte, values []string) ([]byte, error) {
	dst = append(dst, '[')
	var err error
	for i, v := range values {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst, err = appendJSONString(dst, v)
		if err != nil {
			return nil, err
		}
	}
	return append(dst, ']'), nil
}

func appendCursorStateJSON(dst []byte, state cursorState) ([]byte, error) {
	dst = append(dst, `{"v":`...)
	dst = strconv.AppendInt(dst, int64(state.Version), 10)
	dst = append(dst, `,"e":`...)
	var err error
	if dst, err = appendJSONString(dst, state.Event); err != nil {
		return nil, err
	}
	if state.Owner != "" {
		dst = append(dst, `,"o":`...)
		if dst, err = appendJSONString(dst, state.Owner); err != nil {
			return nil, err
		}
	}
	dst = append(dst, `,"s":`...)
	dst = strconv.AppendInt(dst, state.SinceMs, 10)
	if state.LastTimestamp != "" {
		dst = append(dst, `,"ts":`...)
		if dst, err = appendJSONString(dst, state.LastTimestamp); err != nil {
			return nil, err
		}
	}
	if state.LastID != "" {
		dst = append(dst, `,"id":`...)
		if dst, err = appendJSONString(dst, state.LastID); err != nil {
			return nil, err
		}
	}
	if len(state.Seen) > 0 {
		dst = append(dst, `,"seen":`...)
		if dst, err = appendJSONStringSlice(dst, state.Seen); err != nil {
			return nil, err
		}
	}
	if len(state.BoundarySeen) > 0 {
		dst = append(dst, `,"boundary_seen":`...)
		if dst, err = appendJSONStringSlice(dst, state.BoundarySeen); err != nil {
			return nil, err
		}
	}
	if state.BoundaryHash != "" {
		dst = append(dst, `,"boundary_hash":`...)
		if dst, err = appendJSONString(dst, state.BoundaryHash); err != nil {
			return nil, err
		}
	}
	if state.BoundaryTarget != "" {
		dst = append(dst, `,"boundary_target":`...)
		if dst, err = appendJSONString(dst, state.BoundaryTarget); err != nil {
			return nil, err
		}
	}
	if len(state.State) > 0 {
		dst = append(dst, `,"st":{`...)
		keysPtr := sortKeysPool.Get().(*[]string)
		keys := (*keysPtr)[:0]
		for k := range state.State {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for i, k := range keys {
			if i > 0 {
				dst = append(dst, ',')
			}
			if dst, err = appendJSONString(dst, k); err != nil {
				*keysPtr = keys[:0]
				sortKeysPool.Put(keysPtr)
				return nil, err
			}
			dst = append(dst, ':')
			if dst, err = appendJSONString(dst, state.State[k]); err != nil {
				*keysPtr = keys[:0]
				sortKeysPool.Put(keysPtr)
				return nil, err
			}
		}
		clear(keys)
		*keysPtr = keys[:0]
		sortKeysPool.Put(keysPtr)
		dst = append(dst, '}')
	}
	if state.Overflow {
		dst = append(dst, `,"overflow":true`...)
	}
	if state.LowerBoundMs != 0 {
		dst = append(dst, `,"lb":`...)
		dst = strconv.AppendInt(dst, state.LowerBoundMs, 10)
	}
	if state.Continuation != "" {
		dst = append(dst, `,"c":`...)
		if dst, err = appendJSONString(dst, state.Continuation); err != nil {
			return nil, err
		}
	}
	if state.Deferred != nil {
		deferred, err := json.Marshal(state.Deferred)
		if err != nil {
			return nil, err
		}
		dst = append(dst, `,"deferred":`...)
		dst = append(dst, deferred...)
	}
	return append(dst, '}'), nil
}

func marshalCursorState(state cursorState) ([]byte, *[]byte, error) {
	bufPtr := rawJSONBufPool.Get().(*[]byte)
	raw, err := appendCursorStateJSON((*bufPtr)[:0], state)
	if err != nil {
		*bufPtr = (*bufPtr)[:0]
		rawJSONBufPool.Put(bufPtr)
		return nil, nil, err
	}
	return raw, bufPtr, nil
}

func releaseRawJSONBuf(raw []byte, bufPtr *[]byte) {
	if cap(raw) <= maxPooledContinuationBuf {
		*bufPtr = raw[:0]
		rawJSONBufPool.Put(bufPtr)
	}
}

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
	// LowerBoundMs is the since boundary of a cursor that has not yet
	// completed a poll; occurrences dated before it are absorbed, not emitted.
	LowerBoundMs int64          `json:"lb,omitempty"`
	Continuation string         `json:"c,omitempty"`
	Deferred     *deferredBatch `json:"deferred,omitempty"`
}

// deferredBatch holds the occurrences a size-capped events/poll page left out. Sources
// such as alerts report current state, so re-reading them on the next poll would lose
// transitions that have since reverted; the next poll serves these instead.
type deferredBatch struct {
	Events   []deferredOccurrence `json:"events"`
	Terminal cursorState          `json:"terminal"`
	// Capped records that the batch hit maxPollOccurrences, so its last page stays batch_capped.
	Capped bool `json:"capped,omitempty"`
}

type deferredOccurrence struct {
	Occurrence EventOccurrence   `json:"o"`
	State      map[string]string `json:"st,omitempty"`
}

func cursorOwner(token string, key []byte) string {
	mac := hmac.New(sha256.New, key)
	if claims, err := auth.ExtractClaimsFromToken(token); err == nil {
		if principalKind, principalValue := principalClaim(claims); principalKind != "" {
			_, _ = mac.Write([]byte("principal\x00"))
			writeCursorOwnerField(mac, trimmedStringClaim(claims, "iss"))
			writeCursorOwnerField(mac, trimmedStringClaim(claims, "organization_slug"))
			writeCursorOwnerField(mac, trimmedStringClaim(claims, "organization_id"))
			writeCursorOwnerField(mac, trimmedStringClaim(claims, "kind"))
			auds := canonicalAudienceClaims(claims["aud"])
			_, _ = fmt.Fprintf(mac, "%d\x00", len(auds))
			for _, aud := range auds {
				writeCursorOwnerField(mac, aud)
			}
			writeCursorOwnerField(mac, principalKind)
			writeCursorOwnerField(mac, principalValue)
			return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		}
	}
	_, _ = mac.Write([]byte("token\x00"))
	_, _ = mac.Write([]byte(token))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func principalClaim(claims map[string]any) (string, string) {
	if sub := trimmedStringClaim(claims, "sub"); sub != "" {
		return "sub", sub
	}
	if userID := trimmedStringClaim(claims, "user_id"); userID != "" {
		return "user_id", userID
	}
	if refreshTokenID := trimmedStringClaim(claims, "refresh_token_id"); refreshTokenID != "" {
		return "refresh_token_id", refreshTokenID
	}
	if email := trimmedStringClaim(claims, "email"); email != "" {
		return "email", strings.ToLower(email)
	}
	return "", ""
}

func trimmedStringClaim(claims map[string]any, name string) string {
	raw, ok := claims[name].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(raw)
}

func canonicalAudienceClaims(raw any) []string {
	var auds []string
	switch v := raw.(type) {
	case string:
		if s := strings.TrimSpace(v); s != "" {
			auds = append(auds, s)
		}
	case []any:
		for _, item := range v {
			if str, ok := item.(string); ok {
				if s := strings.TrimSpace(str); s != "" {
					auds = append(auds, s)
				}
			}
		}
	}
	slices.Sort(auds)
	return slices.Compact(auds)
}

func writeCursorOwnerField(mac hash.Hash, value string) {
	_, _ = fmt.Fprintf(mac, "%d:%s\x00", len(value), value)
}

func encodeCursorContinuation(state cursorState) (string, error) {
	raw, bufPtr, err := marshalCursorState(state)
	if err != nil {
		return "", err
	}
	defer releaseRawJSONBuf(raw, bufPtr)
	compressed := continuationBufPool.Get().(*bytes.Buffer)
	compressed.Reset()
	defer func() {
		if compressed.Cap() <= maxPooledContinuationBuf {
			continuationBufPool.Put(compressed)
		}
	}()
	w := flateWriterPool.Get().(*flate.Writer)
	w.Reset(compressed)
	_, writeErr := w.Write(raw)
	closeErr := w.Close()
	w.Reset(io.Discard)
	flateWriterPool.Put(w)
	if writeErr != nil {
		return "", writeErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return base64.RawURLEncoding.EncodeToString(compressed.Bytes()), nil
}

func decodeCursorContinuation(raw string) (cursorState, error) {
	compressed, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return cursorState{}, err
	}
	r := flateReaderPool.Get().(io.ReadCloser)
	if err := r.(flate.Resetter).Reset(bytes.NewReader(compressed), nil); err != nil {
		_ = r.Close()
		flateReaderPool.Put(flate.NewReader(bytes.NewReader(nil)))
		return cursorState{}, err
	}
	decoded, readErr := io.ReadAll(io.LimitReader(r, maxContinuation+1))
	_ = r.Close()
	// Clear the reference to compressed before returning the reader to the pool.
	_ = r.(flate.Resetter).Reset(bytes.NewReader(nil), nil)
	flateReaderPool.Put(r)
	if readErr != nil {
		return cursorState{}, readErr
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
	raw, bufPtr, err := marshalCursorState(state)
	if err != nil {
		return "", err
	}
	defer releaseRawJSONBuf(raw, bufPtr)
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// invalidCursorError names the backfill tool of the event being polled, so
// the agent can recover without looking up its descriptor.
func invalidCursorError(eventName, message string) error {
	if descriptor, ok := baseDescriptor(eventName); ok {
		data := map[string]any{
			"hint": fmt.Sprintf(
				"Omit cursor to establish a fresh watermark, and %s to backfill missed events.",
				descriptor.backfillAction(),
			),
		}
		if descriptor.RequiredTool != "" {
			data["backfillTool"] = descriptor.RequiredTool
		}
		return NewEventsError(CodeInvalidParams, message, data)
	}
	return NewEventsError(CodeInvalidParams, message, map[string]any{
		"hint": "Omit cursor to establish a fresh watermark, and use the event's dedicated read tool to backfill missed events.",
	})
}

func decodeCursor(raw string, expectedEvent string, now time.Time, key []byte) (cursorState, bool, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 2 {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(parts[0]))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	var state cursorState
	if err := json.Unmarshal(decoded, &state); err != nil {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	if state.Version != cursorVersion || state.Event != expectedEvent || state.SinceMs <= 0 {
		return cursorState{}, false, invalidCursorError(expectedEvent, fmt.Sprintf("cursor does not match event %q", expectedEvent))
	}
	issuedAt := time.UnixMilli(state.SinceMs)
	retention := cursorRetention
	if expectedEvent == EventChangelogPublished {
		retention = changelogLookback
	}
	if now.Sub(issuedAt) > retention {
		return cursorState{}, true, nil
	}
	if state.State == nil {
		state.State = map[string]string{}
	}
	return state, false, nil
}

type seenTracker struct {
	order []string
	head  int
	set   map[string]struct{}
	limit int
}

func newSeenTracker(initial []string, limit int) seenTracker {
	order := append([]string(nil), initial...)
	set := make(map[string]struct{}, len(order))
	for _, id := range order {
		set[id] = struct{}{}
	}
	return seenTracker{order: order, set: set, limit: limit}
}

func (t *seenTracker) add(id string) bool {
	if id == "" {
		return false
	}
	if _, ok := t.set[id]; ok {
		return false
	}
	t.set[id] = struct{}{}
	t.order = append(t.order, id)
	for t.limit > 0 && len(t.order)-t.head > t.limit {
		evicted := t.order[t.head]
		t.order[t.head] = ""
		t.head++
		delete(t.set, evicted)
		if t.head >= t.limit {
			n := copy(t.order, t.order[t.head:])
			clear(t.order[n:])
			t.order = t.order[:n]
			t.head = 0
		}
	}
	return true
}

func (t *seenTracker) reset() {
	clear(t.set)
	clear(t.order)
	t.order = t.order[:0]
	t.head = 0
}

func (t *seenTracker) slice() []string {
	return t.order[t.head:]
}

func (t *seenTracker) len() int {
	return len(t.order) - t.head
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
