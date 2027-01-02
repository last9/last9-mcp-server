package events

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/change_events"
	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/last9api"
	apiloops "last9-mcp/internal/last9api/loops"
	"last9-mcp/internal/models"
	"last9-mcp/internal/telemetry/logs"
	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

const (
	eventsPageSize      = 20
	defaultNextPollMs   = int64(10000)
	maxPollOccurrences  = 100
	minStreamPollMs     = int64(250)
	defaultHeartbeatMs  = int64(30000)
	maxSanitizedTextLen = 512
	maxPollResultBytes  = 32 * 1024
	// Room for resultType, nextPollMs and the truncation hint.
	pollResultEnvelopeBytes = 1024
)

// Manager serves event discovery, polling, streaming, and webhook subscriptions.
type Manager struct {
	httpClient *http.Client
	cfg        models.Config
	served     toolsets.Set
	now        func() time.Time
	store      SubscriptionStore
	cursorKey  []byte
	webhookKey []byte
	changelog  changelogFeed

	defaultPollMs      int64
	defaultHeartbeatMs int64

	inflightMu     sync.Mutex
	inflight       map[string]*inflightPoll
	subMu          sync.Mutex
	subSeq         int64
	dispatchOnce   sync.Once
	dispatchCancel context.CancelFunc
	dispatchDone   chan struct{}
	dispatchWake   chan struct{}
	webhookPollMs  int64
}

type inflightPoll struct {
	done   chan struct{}
	result *PollEventsResult
	err    error
}

type pollSourceInput struct {
	name      string
	args      map[string]any
	previous  cursorState
	bootstrap bool
	now       time.Time
}

// NewManager constructs an events Manager backed by Last9 read helpers and subscription storage.
func NewManager(httpClient *http.Client, cfg models.Config, served toolsets.Set) *Manager {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	var store SubscriptionStore
	if strings.TrimSpace(cfg.APIBaseURL) != "" && cfg.TokenManager != nil {
		store = NewAPISubscriptionStore(httpClient, cfg)
	} else {
		store = NewMemorySubscriptionStore()
	}
	feedURL := changelogFeedURL
	if v := strings.TrimSpace(os.Getenv(ChangelogFeedURLEnv)); v != "" {
		feedURL = v
	}
	return &Manager{
		httpClient:         httpClient,
		cfg:                cfg,
		served:             served,
		now:                func() time.Time { return utils.Now().UTC() },
		store:              store,
		cursorKey:          cfg.SigningKeys.Cursor.Bytes,
		webhookKey:         cfg.SigningKeys.Webhook.Bytes,
		changelog:          changelogFeed{url: feedURL},
		defaultPollMs:      defaultNextPollMs,
		defaultHeartbeatMs: defaultHeartbeatMs,
		dispatchWake:       make(chan struct{}, 1),
		webhookPollMs:      defaultNextPollMs,
		inflight:           map[string]*inflightPoll{},
	}
}

// SetClockForTests overrides the manager clock for deterministic tests.
func (m *Manager) SetClockForTests(now func() time.Time) {
	m.now = now
}

// SetStreamTimingForTests overrides default poll and heartbeat intervals for fast stream tests.
func (m *Manager) SetStreamTimingForTests(pollMs, heartbeatMs int64) {
	m.defaultPollMs = pollMs
	m.defaultHeartbeatMs = heartbeatMs
}

// SetWebhookTimingForTests overrides the webhook polling interval.
func (m *Manager) SetWebhookTimingForTests(pollMs int64) {
	m.webhookPollMs = pollMs
}

// SetSubscriptionStoreForTests replaces the webhook subscription store.
func (m *Manager) SetSubscriptionStoreForTests(store SubscriptionStore) {
	m.store = store
}

// List returns paginated event descriptors allowed by the active toolset.
func (m *Manager) List(_ context.Context, cursor string) (*ListEventsResult, error) {
	catalog := CatalogFor(m.served, m.cfg.ToolFilter.ReadOnly)
	start, err := decodeListCursor(cursor)
	if err != nil || start < 0 || start > len(catalog) {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid events cursor"}
	}
	end := min(start+eventsPageSize, len(catalog))
	result := &ListEventsResult{
		ResultType: "complete",
		Events:     catalog[start:end],
	}
	if end < len(catalog) {
		next := base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
		result.NextCursor = &next
	}
	return result, nil
}

// Poll returns new occurrences since cursor, or seeds a baseline cursor when cursor is nil/empty.
func (m *Manager) Poll(ctx context.Context, params *PollEventsParams) (*PollEventsResult, error) {
	if params == nil || strings.TrimSpace(params.Name) == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing event name"}
	}
	descriptor, ok := LookupDescriptor(m.served, m.cfg.ToolFilter.ReadOnly, params.Name)
	if !ok {
		return nil, NewEventsError(CodeNotFound, fmt.Sprintf("unknown or disabled event %q", params.Name), map[string]string{"kind": "event"})
	}
	if !SupportsDelivery(descriptor, DeliveryModePoll) {
		return nil, NewEventsError(CodeUnsupported, fmt.Sprintf("event %q does not support poll delivery", params.Name), map[string]string{"feature": "deliveryMode", "value": DeliveryModePoll})
	}
	argsMap, err := ValidateEventArguments(descriptor, params.Arguments)
	if err != nil {
		return nil, NewEventsError(CodeInvalidParams, err.Error(), argumentValidationErrorData(descriptor))
	}
	if params.MaxEvents < 0 {
		return nil, NewEventsError(CodeInvalidParams, "maxEvents must be non-negative")
	}
	if params.MaxAgeMs < 0 {
		return nil, NewEventsError(CodeInvalidParams, "maxAgeMs must be non-negative")
	}
	batchLimit := maxPollOccurrences
	if params.MaxEvents > 0 && params.MaxEvents < batchLimit {
		batchLimit = params.MaxEvents
	}

	rawCursor := ""
	if params.Cursor != nil {
		rawCursor = strings.TrimSpace(*params.Cursor)
	}
	rawSince := strings.TrimSpace(params.Since)
	if rawCursor != "" && rawSince != "" {
		return nil, NewEventsError(CodeInvalidParams, "cursor and since cannot be used together")
	}
	now := m.now().UTC()
	owner, err := m.cursorOwner(ctx)
	if err != nil {
		return nil, err
	}
	var prev cursorState
	isBootstrap := rawCursor == ""
	truncated := false
	truncationReason := ""
	if isBootstrap {
		prev = cursorState{
			Version: cursorVersion,
			Event:   params.Name,
			Owner:   owner,
			SinceMs: now.UnixMilli(),
			State:   map[string]string{},
		}
		if rawSince != "" {
			sinceTime, sinceErr := parseBoundedSince(rawSince, now)
			if sinceErr != nil {
				return nil, sinceErr
			}
			prev = sinceCursorState(prev, sinceTime)
			isBootstrap = false
		}
	} else {
		var expired bool
		prev, expired, err = m.decodeCursorForOwner(rawCursor, params.Name, now, owner)
		if err != nil {
			return nil, err
		}
		if expired {
			isBootstrap = true
			truncated = true
			truncationReason = "cursor_expired"
			prev = cursorState{
				Version: cursorVersion,
				Event:   params.Name,
				Owner:   owner,
				SinceMs: now.UnixMilli(),
				State:   map[string]string{},
			}
		}
	}

	identity, _ := auth.CallerIdentityFromContext(ctx)
	flightKey := pollFlightKey(pollFlightInput{
		name: params.Name, args: argsMap, cursor: rawCursor, since: rawSince, identity: identity,
		maxEvents: params.MaxEvents, maxAgeMs: params.MaxAgeMs,
	})
	call, leader := m.acquireFlight(flightKey)
	if !leader {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			return call.result, call.err
		}
	}
	defer m.releaseFlight(flightKey, call)

	var skipBefore time.Time
	if params.MaxAgeMs > 0 && !isBootstrap {
		if floor := maxAgeFloor(now, params.MaxAgeMs); cursorPosition(prev).Before(floor) {
			skipBefore = floor
			truncated = true
			if truncationReason == "" {
				truncationReason = "max_age"
			}
		}
	}

	var occurrences []EventOccurrence
	var nextCursorStr string
	hasMore := false
	if prev.Deferred != nil {
		if prev.Overflow || prev.Deferred.Terminal.Overflow {
			truncated = true
			if truncationReason == "" {
				truncationReason = "state_overflow"
			}
		}
		occurrences, nextCursorStr, hasMore, err = m.resumeDeferred(prev, batchLimit, skipBefore)
	} else {
		input := pollSourceInput{name: params.Name, args: argsMap, previous: prev, bootstrap: isBootstrap, now: now}
		var nextState cursorState
		occurrences, nextState, err = m.pollSource(ctx, input)
		if err != nil {
			call.err = err
			return nil, err
		}
		if len(nextState.State) > maxStateEntries {
			nextState.Overflow = true
		}
		if prev.Overflow || nextState.Overflow {
			truncated = true
			if truncationReason == "" {
				truncationReason = "state_overflow"
			}
		}
		occurrences, nextCursorStr, hasMore, err = m.finalizePollBatch(occurrences, prev, nextState, batchLimit, skipBefore)
	}
	if err != nil {
		call.err = err
		return nil, err
	}
	res := &PollEventsResult{
		ResultType: "complete",
		Events:     occurrences,
		Cursor:     &nextCursorStr,
		Truncated:  truncated,
		HasMore:    hasMore,
		NextPollMs: m.defaultPollMs,
	}
	if params.Name == EventChangelogPublished {
		res.NextPollMs = changelogRefresh.Milliseconds()
	}
	if truncated {
		res.Meta = truncationMeta(descriptor, truncationReason)
	}
	if isBootstrap {
		res.acceptedCursor = res.Cursor
	} else {
		res.acceptedCursor = &rawCursor
	}
	call.result = res
	return res, nil
}

// PollBounded is Poll for the events/poll request: it ends the batch early so the result stays under the response bound.
func (m *Manager) PollBounded(ctx context.Context, params *PollEventsParams) (*PollEventsResult, error) {
	res, err := m.Poll(ctx, params)
	if err != nil {
		return nil, err
	}
	// sizes[i] is the encoded size of a page holding events [0, i], without its result cursor.
	sizes := make([]int, 0, len(res.Events))
	size := pollResultEnvelopeBytes
	for i, event := range res.Events {
		if event.Cursor == nil {
			return res, nil
		}
		encoded, err := json.Marshal(event)
		if err != nil {
			return nil, err
		}
		size += len(encoded) + 1
		// The result cursor is at least as long as the last kept event's cursor.
		if i > 0 && size+len(*event.Cursor) > maxPollResultBytes {
			break
		}
		sizes = append(sizes, size)
	}
	if len(sizes) == len(res.Events) {
		return res, nil
	}
	keep := len(sizes)
	cursor := *res.Events[keep-1].Cursor
	if !refetchesHistoricalOccurrences(params.Name) {
		// The source reports current state, so the next poll cannot re-read what this page leaves out.
		keep, cursor, err = m.deferRest(res, sizes)
		if err != nil {
			return nil, err
		}
	}

	// Poll shares res between concurrent callers, so cut a copy.
	out := *res
	out.Events = res.Events[:keep]
	out.Cursor = &cursor
	out.Truncated = true
	out.HasMore = true
	out.Meta = maps.Clone(res.Meta)
	if out.Meta == nil {
		// Only the size cut truncated this page; the cursor resumes after its last event, so nothing needs a backfill.
		out.Meta = map[string]any{
			"truncationReason": "size_capped",
			"hint":             "More events are waiting; poll again with the returned cursor.",
		}
	}
	return &out, nil
}

// deferRest cuts a page whose result cursor carries the rest of the batch, shrinking
// the page until its events and that cursor fit the bound. It returns the kept count and the cursor.
func (m *Manager) deferRest(res *PollEventsResult, sizes []int) (int, string, error) {
	cut, err := m.newBatchCut(res.Events, *res.Cursor, res.HasMore)
	if err != nil {
		return 0, "", err
	}
	for keep := len(sizes); ; keep-- {
		cursor, err := m.encodeOccurrenceCursor(cut.after(keep))
		if err != nil || keep == 1 || sizes[keep-1]+len(cursor) <= maxPollResultBytes {
			return keep, cursor, err
		}
	}
}

// batchCut is a polled batch with each event's decoded cursor state.
type batchCut struct {
	events   []EventOccurrence
	states   []cursorState
	terminal cursorState
	capped   bool
}

// newBatchCut decodes the cursors a batch was issued with: one per event and the terminal one.
func (m *Manager) newBatchCut(events []EventOccurrence, terminal string, capped bool) (batchCut, error) {
	cut := batchCut{events: events, states: make([]cursorState, len(events)), capped: capped}
	var err error
	event := events[0].Name
	if cut.terminal, err = m.decodeIssuedCursor(terminal, event); err != nil {
		return batchCut{}, err
	}
	for i := range events {
		if cut.states[i], err = m.decodeIssuedCursor(*events[i].Cursor, event); err != nil {
			return batchCut{}, err
		}
	}
	return cut, nil
}

// after resumes after events[keep-1] and carries events[keep:] with the batch's terminal
// state, so the next poll delivers exactly what this batch observed.
func (c batchCut) after(keep int) cursorState {
	progress := c.states[keep-1]
	progress.Deferred = nil
	terminal := c.terminal
	capped := c.capped
	var tail []deferredOccurrence
	for terminal.Deferred != nil {
		tail = append(tail, terminal.Deferred.Events...)
		capped = terminal.Deferred.Capped
		terminal = terminal.Deferred.Terminal
	}
	deferred := &deferredBatch{
		Terminal: terminal,
		Capped:   capped,
		Events:   make([]deferredOccurrence, 0, len(c.events)-keep+len(tail)),
	}
	prior := progress.State
	for i := keep; i < len(c.events); i++ {
		delta := map[string]string{}
		for key, value := range c.states[i].State {
			if prior[key] != value {
				delta[key] = value
			}
		}
		prior = c.states[i].State
		occurrence := c.events[i]
		occurrence.Cursor = nil
		deferred.Events = append(deferred.Events, deferredOccurrence{Occurrence: occurrence, State: delta})
	}
	deferred.Events = append(deferred.Events, tail...)
	progress.Deferred = deferred
	return progress
}

// resumeDeferred serves the events a size-capped page deferred, ending at that batch's terminal
// cursor. Each event's cursor also carries the events after it: stream and webhook delivery
// resume from per-event cursors, and the source may no longer report those events.
func (m *Manager) resumeDeferred(prev cursorState, limit int, skipBefore time.Time) ([]EventOccurrence, string, bool, error) {
	deferred := prev.Deferred
	prev.Deferred = nil
	events := make([]EventOccurrence, len(deferred.Events))
	deltas := make(map[string]map[string]string, len(deferred.Events))
	for i, d := range deferred.Events {
		events[i] = d.Occurrence
		deltas[d.Occurrence.EventID] = d.State
	}
	if !skipBefore.IsZero() {
		var kept []parsedOccurrence
		kept, prev, _ = skipOccurrencesBefore(parseOccurrences(events), prev, deltas, skipBefore)
		events = occurrencesFromParsed(kept, events)
	}
	terminal, err := m.encodeOccurrenceCursor(deferred.Terminal)
	if err != nil {
		return nil, "", false, err
	}
	hasMoreAfter := deferred.Capped || deferred.Terminal.Deferred != nil
	if len(events) == 0 {
		return []EventOccurrence{}, terminal, hasMoreAfter, nil
	}
	if _, err := m.assignOccurrenceCursorsWithDeltas(events, prev, deltas); err != nil {
		return nil, "", false, err
	}
	cut, err := m.newBatchCut(events, terminal, deferred.Capped)
	if err != nil {
		return nil, "", false, err
	}
	// The last event has nothing after it unless the terminal cursor itself defers more.
	for i := range len(events) - 1 {
		cursor, err := m.encodeOccurrenceCursor(cut.after(i + 1))
		if err != nil {
			return nil, "", false, err
		}
		events[i].Cursor = &cursor
	}
	if deferred.Terminal.Deferred != nil {
		last := terminal
		events[len(events)-1].Cursor = &last
	}
	if limit > 0 && len(events) > limit {
		return events[:limit], *events[limit-1].Cursor, true, nil
	}
	return events, terminal, hasMoreAfter, nil
}

// decodeIssuedCursor decodes a cursor this manager just issued, ignoring its age.
func (m *Manager) decodeIssuedCursor(raw, event string) (cursorState, error) {
	state, _, err := m.decodeCursor(raw, event, time.UnixMilli(0))
	return state, err
}

func truncationMeta(descriptor EventDescriptor, reason string) map[string]any {
	meta := map[string]any{
		"truncationReason": reason,
		"hint": fmt.Sprintf(
			"Events may have been omitted (%s); %s to backfill the gap and continue polling with the returned cursor.",
			reason, descriptor.backfillAction(),
		),
	}
	if descriptor.RequiredTool != "" {
		meta["backfillTool"] = descriptor.RequiredTool
	}
	return meta
}

// parsedTime is an RFC 3339 timestamp parsed once, kept with its raw text for
// ordering values that do not parse.
type parsedTime struct {
	raw string
	ts  time.Time
	ok  bool
}

func parseRFC3339Nano(raw string) parsedTime {
	ts, err := time.Parse(time.RFC3339Nano, raw)
	return parsedTime{raw: raw, ts: ts, ok: err == nil}
}

// compare orders by instant when both sides parse and by raw text otherwise.
func (a parsedTime) compare(b parsedTime) int {
	if a.ok && b.ok {
		return a.ts.Compare(b.ts)
	}
	return strings.Compare(a.raw, b.raw)
}

type parsedOccurrence struct {
	occ EventOccurrence
	at  parsedTime
}

func parseOccurrences(occurrences []EventOccurrence) []parsedOccurrence {
	parsed := make([]parsedOccurrence, len(occurrences))
	for i := range occurrences {
		parsed[i] = parsedOccurrence{occ: occurrences[i], at: parseRFC3339Nano(occurrences[i].Timestamp)}
	}
	return parsed
}

func maxAgeFloor(now time.Time, maxAgeMs int64) time.Time {
	return now.Add(-time.Duration(maxAgeMs) * time.Millisecond)
}

// cursorPosition is how far a cursor has delivered. A per-event cursor keeps
// its batch's SinceMs, so the last delivered event's timestamp can be later.
func cursorPosition(state cursorState) time.Time {
	position := time.UnixMilli(state.SinceMs)
	if last := parseRFC3339Nano(state.LastTimestamp); last.ok && last.ts.After(position) {
		return last.ts
	}
	return position
}

type cursorProgress struct {
	state    cursorState
	seen     seenTracker
	boundary seenTracker
}

func newCursorProgress(base cursorState) *cursorProgress {
	state := cloneCursorState(base, time.UnixMilli(base.SinceMs))
	state.SinceMs = base.SinceMs
	return &cursorProgress{
		state:    state,
		seen:     newSeenTracker(state.Seen, maxSeenIDs),
		boundary: newSeenTracker(state.BoundarySeen, 0),
	}
}

func (p *cursorProgress) advance(occ EventOccurrence, delta map[string]string) {
	for key, value := range delta {
		p.state.State[key] = value
	}
	p.seen.add(occ.EventID)
	p.state.Seen = p.seen.slice()
	if occ.Timestamp != p.state.LastTimestamp {
		p.boundary.reset()
	}
	if p.state.BoundaryTarget != "" {
		p.boundary.reset()
	} else if p.boundary.len() < maxSeenIDs {
		p.boundary.add(occ.EventID)
	} else {
		p.boundary.reset()
	}
	p.state.BoundarySeen = p.boundary.slice()
	p.state.LastTimestamp = occ.Timestamp
	p.state.LastID = occ.EventID
}

// skipOccurrencesBefore drops occurrences older than floor (a zero floor keeps
// all) and advances cursor progress past them so no cursor reports them again.
func skipOccurrencesBefore(
	parsed []parsedOccurrence, previous cursorState, deltas map[string]map[string]string, floor time.Time,
) ([]parsedOccurrence, cursorState, bool) {
	if floor.IsZero() {
		return parsed, previous, false
	}
	progress := newCursorProgress(previous)
	skipped := false
	kept := parsed[:0]
	for _, occurrence := range parsed {
		if !occurrence.at.ok || !occurrence.at.ts.Before(floor) {
			kept = append(kept, occurrence)
			continue
		}
		skipped = true
		progress.advance(occurrence.occ, deltas[occurrence.occ.EventID])
	}
	if !skipped {
		return kept, previous, false
	}
	return kept, progress.state, true
}

func (m *Manager) finalizePollBatch(
	occurrences []EventOccurrence, previous, terminal cursorState, limit int, skipBefore time.Time,
) ([]EventOccurrence, string, bool, error) {
	if occurrences == nil {
		occurrences = []EventOccurrence{}
	}
	if limit <= 0 || limit > maxPollOccurrences {
		limit = maxPollOccurrences
	}
	parsed := parsedOccurrencesNotBefore(parseOccurrences(occurrences), previous.LowerBoundMs)
	if refetchesHistoricalOccurrences(previous.Event) {
		parsed, previous = parsedOccurrencesAfter(parsed, previous)
	}
	deltas := occurrenceStateDeltas(occurrencesFromParsed(parsed, occurrences), previous)
	sort.SliceStable(parsed, func(i, j int) bool {
		if cmp := parsed[i].at.compare(parsed[j].at); cmp != 0 {
			return cmp < 0
		}
		return parsed[i].occ.EventID < parsed[j].occ.EventID
	})
	parsed, previous, skipped := skipOccurrencesBefore(parsed, previous, deltas, skipBefore)
	capped := len(parsed) > limit
	if capped {
		parsed = parsed[:limit]
	}
	result := occurrences[:len(parsed)]
	for i := range parsed {
		result[i] = parsed[i].occ
		enrichOccurrenceWithTime(&result[i], m.cfg, parsed[i].at)
	}
	progress, err := m.assignOccurrenceCursorsWithDeltas(result, previous, deltas)
	if err != nil {
		return nil, "", false, err
	}
	if capped {
		return result, *result[len(result)-1].Cursor, true, nil
	}
	if len(result) > 0 || skipped {
		terminal.LastTimestamp = progress.LastTimestamp
		terminal.LastID = progress.LastID
		terminal.BoundarySeen = progress.BoundarySeen
	}
	if previous.BoundaryTarget != "" {
		terminal.BoundaryHash = previous.BoundaryTarget
		terminal.BoundaryTarget = ""
	}
	// The terminal state has absorbed every pre-boundary occurrence, so later
	// polls report each change as it is observed, whatever its upstream date.
	terminal.LowerBoundMs = 0
	cursor, err := m.encodeOccurrenceCursor(terminal)
	return result, cursor, false, err
}

func occurrencesFromParsed(parsed []parsedOccurrence, scratch []EventOccurrence) []EventOccurrence {
	out := scratch[:len(parsed)]
	for i := range parsed {
		out[i] = parsed[i].occ
	}
	return out
}

// sinceCursorState starts a cursor at since. A source's first poll reports all
// it holds, so since stays a lower bound until a poll completes (capped-batch
// occurrence cursors keep it: their state has not absorbed the rest).
func sinceCursorState(state cursorState, since time.Time) cursorState {
	state.SinceMs = since.UnixMilli()
	state.LowerBoundMs = since.UnixMilli()
	return state
}

func parsedOccurrencesNotBefore(occurrences []parsedOccurrence, lowerBoundMs int64) []parsedOccurrence {
	if lowerBoundMs <= 0 {
		return occurrences
	}
	lowerBound := parseRFC3339Nano(time.UnixMilli(lowerBoundMs).UTC().Format(time.RFC3339Nano))
	kept := occurrences[:0]
	for _, occurrence := range occurrences {
		if occurrence.at.compare(lowerBound) >= 0 {
			kept = append(kept, occurrence)
		}
	}
	return kept
}

func refetchesHistoricalOccurrences(eventName string) bool {
	return eventName == EventChangeEventRecorded
}

func argumentValidationErrorData(descriptor EventDescriptor) map[string]any {
	if len(descriptor.DiscoveryTools) == 0 {
		// The served toolset may filter out every discovery tool; still tell the agent how to recover.
		return map[string]any{"hint": "Match the arguments to the event's inputSchema from events/list."}
	}
	return map[string]any{
		"discoveryTools": descriptor.DiscoveryTools,
		"hint":           fmt.Sprintf("Call %s to discover valid filter values.", strings.Join(descriptor.DiscoveryTools, " or ")),
	}
}

func firstNonEmptyString(data map[string]any, keys ...string) string {
	for _, key := range keys {
		if raw, ok := data[key].(string); ok {
			if s := strings.TrimSpace(raw); s != "" {
				return s
			}
		}
	}
	return ""
}

func enrichOccurrence(occ *EventOccurrence, cfg models.Config) {
	if occ == nil {
		return
	}
	at := parseRFC3339Nano(occ.Timestamp)
	if !at.ok {
		ts, err := time.Parse(time.RFC3339, occ.Timestamp)
		at.ts, at.ok = ts, err == nil
	}
	enrichOccurrenceWithTime(occ, cfg, at)
}

func enrichOccurrenceWithTime(occ *EventOccurrence, cfg models.Config, at parsedTime) {
	if occ == nil {
		return
	}
	if occ.Data == nil {
		occ.Data = map[string]any{}
	}
	if occ.Meta == nil {
		occ.Meta = map[string]any{}
	}

	hasWindow := at.ok
	var start, end time.Time
	if hasWindow {
		start = at.ts.Add(-15 * time.Minute).UTC()
		end = at.ts.Add(5 * time.Minute).UTC()
	}
	if hasWindow && occ.Name != EventChangelogPublished {
		occ.Meta["suggestedWindow"] = map[string]string{
			"start_time_iso": start.Format(time.RFC3339),
			"end_time_iso":   end.Format(time.RFC3339),
		}
	}

	svc := firstNonEmptyString(occ.Data, "service_name", "service")
	env := firstNonEmptyString(occ.Data, "env", "deployment_environment")
	groupID := firstNonEmptyString(occ.Data, "alert_group_id")
	loopID := firstNonEmptyString(occ.Data, "loop_id")
	switch {
	case svc != "" && env != "":
		occ.Meta["correlationKey"] = "service:" + svc + ":" + env
	case svc != "":
		occ.Meta["correlationKey"] = "service:" + svc
	case groupID != "":
		occ.Meta["correlationKey"] = "alert_group:" + groupID
	case loopID != "":
		occ.Meta["correlationKey"] = "loop:" + loopID
	}

	if occ.Name == EventLogEmergingPattern || occ.Name == EventExceptionDetected || occ.Name == EventChangeEventRecorded {
		occ.Meta["contentTrust"] = "untrusted"
	}

	if strings.TrimSpace(cfg.OrgSlug) == "" || firstNonEmptyString(occ.Data, "url") != "" {
		return
	}
	b := deeplink.NewBuilderForConfig(cfg)
	fromMs, toMs := start.UnixMilli(), end.UnixMilli()
	var link string
	switch occ.Name {
	case EventAlertStateChanged:
		ruleID := firstNonEmptyString(occ.Data, "rule_id")
		if ruleID != "" && groupID != "" {
			link = b.BuildAlertRuleLink(ruleID, groupID)
		} else if hasWindow {
			link = b.BuildAlertingLink(fromMs, toMs, firstNonEmptyString(occ.Data, "severity"), ruleID)
		}
	case EventChangeEventRecorded, EventServiceDeviation:
		if svc != "" && hasWindow {
			link = b.BuildAPMServiceLink(fromMs, toMs, svc, env, "")
		}
	case EventLogEmergingPattern:
		if hasWindow {
			link = b.BuildLogsLink(fromMs, toMs, nil, "")
		}
	case EventLoopRunCompleted:
		if loopID != "" {
			link = b.BuildLoopLink(loopID)
		}
	}
	if link != "" {
		occ.Data["url"] = link
	}
}

func parsedOccurrencesAfter(occurrences []parsedOccurrence, previous cursorState) ([]parsedOccurrence, cursorState) {
	if previous.LastTimestamp == "" {
		if len(occurrences) > maxSeenIDs {
			first := occurrences[0]
			for _, occurrence := range occurrences[1:] {
				if occurrence.at.compare(first.at) < 0 {
					first = occurrence
				}
			}
			boundaryIDs := make([]string, 0)
			for _, occurrence := range occurrences {
				if occurrence.at.compare(first.at) == 0 {
					boundaryIDs = append(boundaryIDs, occurrence.occ.EventID)
				}
			}
			if len(boundaryIDs) > maxSeenIDs {
				previous.BoundaryTarget = hashEventIDs(boundaryIDs)
			}
		}
		return occurrences, previous
	}
	last := parseRFC3339Nano(previous.LastTimestamp)
	boundaryIDs := make([]string, 0)
	for _, occurrence := range occurrences {
		if occurrence.at.compare(last) == 0 {
			boundaryIDs = append(boundaryIDs, occurrence.occ.EventID)
		}
	}
	boundaryHash := hashEventIDs(boundaryIDs)
	if len(boundaryIDs) <= maxSeenIDs && previous.BoundaryTarget == "" {
		boundarySeen := previous.BoundarySeen
		if boundarySeen == nil {
			boundarySeen = previous.Seen
		}
		seenSet := make(map[string]struct{}, len(boundarySeen))
		for _, id := range boundarySeen {
			seenSet[id] = struct{}{}
		}
		filtered := occurrences[:0]
		for _, occurrence := range occurrences {
			timestampOrder := occurrence.at.compare(last)
			if timestampOrder > 0 {
				filtered = append(filtered, occurrence)
			} else if timestampOrder == 0 {
				if _, seen := seenSet[occurrence.occ.EventID]; !seen {
					filtered = append(filtered, occurrence)
				}
			}
		}
		return filtered, previous
	}
	if boundaryHash != previous.BoundaryHash {
		if previous.BoundaryTarget != boundaryHash {
			previous.LastID = ""
		}
		previous.BoundaryTarget = boundaryHash
	} else {
		previous.BoundaryTarget = ""
	}
	filtered := occurrences[:0]
	for _, occurrence := range occurrences {
		timestampOrder := occurrence.at.compare(last)
		if timestampOrder > 0 || timestampOrder == 0 && previous.BoundaryTarget != "" && occurrence.occ.EventID > previous.LastID {
			filtered = append(filtered, occurrence)
		}
	}
	return filtered, previous
}

func hashEventIDs(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	ids = append([]string(nil), ids...)
	sort.Strings(ids)
	hasher := sha256.New()
	for _, id := range ids {
		_, _ = hasher.Write([]byte(id))
		_, _ = hasher.Write([]byte{0})
	}
	return base64.RawURLEncoding.EncodeToString(hasher.Sum(nil))
}

func compareOccurrencePosition(timestamp, eventID, otherTimestamp, otherEventID string) int {
	instant, instantErr := time.Parse(time.RFC3339Nano, timestamp)
	otherInstant, otherErr := time.Parse(time.RFC3339Nano, otherTimestamp)
	if instantErr == nil && otherErr == nil {
		if instant.Before(otherInstant) {
			return -1
		}
		if instant.After(otherInstant) {
			return 1
		}
	} else if timestamp < otherTimestamp {
		return -1
	} else if timestamp > otherTimestamp {
		return 1
	}
	return strings.Compare(eventID, otherEventID)
}

func (m *Manager) assignOccurrenceCursors(occurrences []EventOccurrence, previous cursorState) (cursorState, error) {
	deltas := occurrenceStateDeltas(occurrences, previous)
	parsed := parseOccurrences(occurrences)
	sort.SliceStable(parsed, func(i, j int) bool {
		if cmp := parsed[i].at.compare(parsed[j].at); cmp != 0 {
			return cmp < 0
		}
		return parsed[i].occ.EventID < parsed[j].occ.EventID
	})
	for i := range parsed {
		occurrences[i] = parsed[i].occ
	}
	return m.assignOccurrenceCursorsWithDeltas(occurrences, previous, deltas)
}

func occurrenceStateDeltas(occurrences []EventOccurrence, previous cursorState) map[string]map[string]string {
	deltas := make(map[string]map[string]string, len(occurrences))
	prior := previous
	for i := range occurrences {
		cont := occurrences[i].continuation
		if cont == nil {
			continue
		}
		// Version 0 marks a delta-only continuation produced by poll sources.
		if cont.Version == 0 {
			if len(cont.State) > 0 {
				deltas[occurrences[i].EventID] = cont.State
			}
			continue
		}
		delta := map[string]string{}
		for key, value := range cont.State {
			if prior.State[key] != value {
				delta[key] = value
			}
		}
		deltas[occurrences[i].EventID] = delta
		prior = *cont
	}
	return deltas
}

func (m *Manager) assignOccurrenceCursorsWithDeltas(occurrences []EventOccurrence, previous cursorState, deltas map[string]map[string]string) (cursorState, error) {
	progress := newCursorProgress(previous)
	for i := range occurrences {
		progress.advance(occurrences[i], deltas[occurrences[i].EventID])
		cursor, err := m.encodeOccurrenceCursor(progress.state)
		if err != nil {
			return cursorState{}, err
		}
		occurrences[i].Cursor = &cursor
	}
	return progress.state, nil
}

func (m *Manager) encodeOccurrenceCursor(state cursorState) (string, error) {
	if len(state.BoundarySeen) > maxSeenIDs {
		state.BoundaryHash = hashEventIDs(state.BoundarySeen)
		state.BoundarySeen = nil
	}
	state.Version = cursorVersion
	state.Continuation = ""
	continuation, err := encodeCursorContinuation(state)
	if err != nil {
		return "", err
	}
	return encodeCursor(cursorState{
		Event: state.Event, Owner: state.Owner, SinceMs: state.SinceMs, Continuation: continuation,
	}, m.cursorKey)
}

func (m *Manager) decodeCursor(raw, expectedEvent string, now time.Time) (cursorState, bool, error) {
	state, expired, err := decodeCursor(raw, expectedEvent, now, m.cursorKey)
	if err != nil || expired || state.Continuation == "" {
		return state, expired, err
	}
	resolved, err := decodeCursorContinuation(state.Continuation)
	if err != nil || resolved.Event != expectedEvent || resolved.SinceMs != state.SinceMs {
		return cursorState{}, false, invalidCursorError(expectedEvent, "invalid event cursor")
	}
	return resolved, false, nil
}

func (m *Manager) decodeCursorForOwner(raw, expectedEvent string, now time.Time, owner string) (cursorState, bool, error) {
	state, expired, err := m.decodeCursor(raw, expectedEvent, now)
	if err != nil || expired {
		return state, expired, err
	}
	if state.Owner != owner {
		return cursorState{}, false, invalidCursorError(expectedEvent, "event cursor belongs to a different caller")
	}
	return state, false, nil
}

func (m *Manager) cursorOwner(ctx context.Context) (string, error) {
	person, err := auth.OwnerFromContext(ctx)
	if err != nil {
		slog.WarnContext(ctx, "event call refused: caller has no owner", "error", err)
		return "", NewEventsError(CodeUnauthorized, "user token rejected: "+err.Error())
	}
	return hashCursorOwner(person, m.cursorKey), nil
}

func appendOccurrence(events []EventOccurrence, state cursorState, occurrence EventOccurrence) []EventOccurrence {
	progress := cloneCursorState(state, time.UnixMilli(state.SinceMs))
	progress.SinceMs = state.SinceMs
	occurrence.continuation = &progress
	return append(events, occurrence)
}

func appendOccurrenceWithDelta(events []EventOccurrence, delta map[string]string, occurrence EventOccurrence) []EventOccurrence {
	if len(delta) > 0 {
		occurrence.continuation = &cursorState{State: delta}
	}
	return append(events, occurrence)
}

// stateChanges writes poll results into the next cursor state and, when track
// is set, collects the changes made since the last appended occurrence so each
// occurrence carries only that delta instead of a full state clone.
type stateChanges struct {
	state   map[string]string
	track   bool
	pending map[string]string
}

func (c *stateChanges) record(key, value string) {
	oldVal, existed := c.state[key]
	if existed && oldVal == value {
		return
	}
	c.state[key] = value
	if !c.track || (!existed && value == "") {
		return
	}
	if c.pending == nil {
		c.pending = map[string]string{}
	}
	c.pending[key] = value
}

// appendOccurrence attaches the pending delta to occurrence and starts a new one.
func (c *stateChanges) appendOccurrence(events []EventOccurrence, occurrence EventOccurrence) []EventOccurrence {
	events = appendOccurrenceWithDelta(events, c.pending, occurrence)
	c.pending = nil
	return events
}

func (m *Manager) acquireFlight(key string) (*inflightPoll, bool) {
	m.inflightMu.Lock()
	defer m.inflightMu.Unlock()
	if existing, ok := m.inflight[key]; ok {
		return existing, false
	}
	call := &inflightPoll{done: make(chan struct{})}
	m.inflight[key] = call
	return call, true
}

func (m *Manager) releaseFlight(key string, call *inflightPoll) {
	m.inflightMu.Lock()
	delete(m.inflight, key)
	m.inflightMu.Unlock()
	close(call.done)
}

type pollFlightInput struct {
	name      string
	args      map[string]any
	cursor    string
	since     string
	identity  auth.CallerIdentity
	maxEvents int
	maxAgeMs  int64
}

func pollFlightKey(in pollFlightInput) string {
	encoded, _ := json.Marshal(in.args)
	return fmt.Sprintf("%s|%s|%s|%s|%s|%d|%d", in.name, encoded, in.cursor, in.since, hex.EncodeToString(in.identity[:]), in.maxEvents, in.maxAgeMs)
}

func (m *Manager) pollSource(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	switch in.name {
	case EventAlertStateChanged:
		return m.pollAlerts(ctx, in)
	case EventChangeEventRecorded:
		return m.pollChangeEvents(ctx, in)
	case EventExceptionDetected:
		return m.pollExceptions(ctx, in)
	case EventServiceDeviation:
		return m.pollServiceDeviations(ctx, in)
	case EventLogEmergingPattern:
		return m.pollEmergingLogPatterns(ctx, in)
	case EventLoopRunCompleted:
		return m.pollLoopRuns(ctx, in)
	case EventChangelogPublished:
		return m.pollChangelog(ctx, in)
	default:
		return nil, in.previous, NewEventsError(CodeNotFound, fmt.Sprintf("unknown event %q", in.name), map[string]string{"kind": "event"})
	}
}

func (m *Manager) pollAlerts(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	query := alerting.AlertsMonitorQuery{
		Timestamp:    now.Unix(),
		Window:       900,
		State:        stringArg(args, "state"),
		RuleName:     stringArg(args, "rule_name"),
		AlertGroupID: stringArg(args, "alert_group_id"),
	}
	resp, err := alerting.FetchAlertsMonitor(ctx, m.httpClient, m.cfg, query)
	if err != nil {
		return nil, prev, err
	}

	next := cloneCursorState(prev, now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	severityFilter := stringArg(args, "severity")
	var events []EventOccurrence
	changes := stateChanges{state: next.State, track: !bootstrap}
	for _, rule := range resp.AlertRules {
		if severityFilter != "" && !strings.EqualFold(rule.Severity, severityFilter) {
			continue
		}
		key := rule.RuleID
		if key == "" {
			key = rule.AlertGroupID + ":" + rule.RuleName
		}
		previousState, existed := prev.State[key]
		changes.record(key, rule.State)
		if bootstrap {
			continue
		}
		if prev.Overflow && !existed {
			continue
		}
		if existed && previousState == rule.State {
			continue
		}
		if !existed && !strings.EqualFold(rule.State, "firing") {
			continue
		}
		eventTime := now
		if rule.LastFiredAt > 0 {
			eventTime = time.Unix(rule.LastFiredAt, 0).UTC()
		}
		eventID := deterministicID("alr", key, rule.State, strconv.FormatInt(rule.LastFiredAt, 10))
		if !seen.add(eventID) {
			continue
		}
		events = changes.appendOccurrence(events, EventOccurrence{
			EventID:   eventID,
			Name:      EventAlertStateChanged,
			Timestamp: eventTime.Format(time.RFC3339),
			Data: map[string]any{
				"alert_group_id":   rule.AlertGroupID,
				"alert_group_name": sanitizeText(rule.AlertGroupName, maxSanitizedTextLen),
				"rule_id":          rule.RuleID,
				"rule_name":        sanitizeText(rule.RuleName, maxSanitizedTextLen),
				"state":            rule.State,
				"previous_state":   previousState,
				"severity":         rule.Severity,
				"last_fired_at":    rule.LastFiredAt,
			},
		})
	}
	next.Seen = seen.slice()
	return events, next, nil
}

func (m *Manager) pollChangeEvents(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	start := time.UnixMilli(prev.SinceMs).UTC()
	if sourcePosition, err := time.Parse(time.RFC3339Nano, prev.LastTimestamp); err == nil {
		start = sourcePosition
	}
	if bootstrap || !start.Before(now) {
		start = now.Add(-15 * time.Minute)
	}
	queryArgs := change_events.GetChangeEventsArgs{
		StartTimeISO: start.Format(time.RFC3339Nano),
		EndTimeISO:   now.Format(time.RFC3339Nano),
		ServiceName:  stringArg(args, "service_name"),
		Env:          stringArg(args, "env"),
		EventName:    stringArg(args, "event_name"),
	}
	queried, err := change_events.QueryChangeEvents(ctx, m.httpClient, m.cfg, queryArgs)
	if err != nil {
		return nil, prev, err
	}

	next := cloneCursorState(prev, now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	eventStateFilter := stringArg(args, "event_state")
	var events []EventOccurrence
	observed := map[string]struct{}{}
	for _, series := range queried.ChangeEvents {
		eventName := series.Metric["event_name"]
		eventState := series.Metric["event_state"]
		if eventStateFilter != "" && !strings.EqualFold(eventState, eventStateFilter) {
			continue
		}
		service := firstNonEmpty(series.Metric["service_name"], series.Metric["service"])
		env := firstNonEmpty(series.Metric["deployment_environment"], series.Metric["env"])
		for _, point := range series.Values {
			sampleTime := time.UnixMilli(int64(point.Timestamp * 1000)).UTC()
			ts := sampleTime.Format(time.RFC3339Nano)
			eventID := deterministicID("chg", eventName, eventState, service, env, ts)
			if _, dup := observed[eventID]; dup {
				continue
			}
			observed[eventID] = struct{}{}
			seen.add(eventID)
			if bootstrap || sampleTime.Before(start) {
				continue
			}
			events = appendOccurrenceWithDelta(events, nil, EventOccurrence{
				EventID:   eventID,
				Name:      EventChangeEventRecorded,
				Timestamp: ts,
				Data: map[string]any{
					"event_name":   eventName,
					"event_state":  eventState,
					"service_name": service,
					"env":          env,
					"attributes":   series.Metric,
					"value":        point.Value,
				},
			})
		}
	}
	next.Seen = seen.slice()
	return events, next, nil
}

func (m *Manager) pollExceptions(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	start := time.UnixMilli(prev.SinceMs).UTC()
	if bootstrap || now.Sub(start) < time.Minute {
		start = now.Add(-15 * time.Minute)
	}
	startStr := start.Format(time.RFC3339)
	spanFilter := stringArg(args, "span_name")
	var spanPtr *string
	if spanFilter != "" {
		spanPtr = &spanFilter
	}
	limit := float64(intArg(args, "limit", 20))
	queried, err := traces.QueryExceptions(ctx, m.httpClient, m.cfg, traces.GetExceptionsArgs{
		Limit:        limit,
		StartTimeISO: &startStr,
		EndTimeISO:   now.Format(time.RFC3339),
		ServiceName:  stringArg(args, "service_name"),
		SpanName:     spanPtr,
		Env:          stringArg(args, "env"),
	})
	if err != nil {
		return nil, prev, err
	}

	next := cloneCursorState(prev, now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	var events []EventOccurrence
	changes := stateChanges{state: next.State, track: !bootstrap}
	tsStr := now.Format(time.RFC3339)
	for _, row := range queried.Exceptions {
		previousCount, existed := prev.State[row.Fingerprint]
		prevCount, _ := strconv.ParseFloat(previousCount, 64)
		changes.record(row.Fingerprint, strconv.FormatFloat(row.Count, 'f', 0, 64))
		if bootstrap || (prev.Overflow && !existed) || row.Count <= prevCount {
			continue
		}
		eventID := deterministicID("exc", row.Fingerprint, strconv.FormatFloat(row.Count, 'f', 0, 64))
		if !seen.add(eventID) {
			continue
		}
		events = changes.appendOccurrence(events, EventOccurrence{
			EventID:   eventID,
			Name:      EventExceptionDetected,
			Timestamp: tsStr,
			Data: map[string]any{
				"fingerprint":            row.Fingerprint,
				"exception_id":           row.ExceptionID,
				"service_name":           row.ServiceName,
				"span_name":              sanitizeText(row.SpanName, maxSanitizedTextLen),
				"exception_type":         sanitizeText(row.ExceptionType, maxSanitizedTextLen),
				"deployment_environment": row.DeploymentEnvironment,
				"count":                  row.Count,
				"url":                    row.URL,
			},
		})
	}
	next.Seen = seen.slice()
	return events, next, nil
}

func (m *Manager) pollServiceDeviations(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	maxServices := intArg(args, "max_services", apm.DeviationResultCap)
	windowEnd := now.Truncate(time.Minute)
	deviations, err := apm.QueryServiceDeviations(ctx, m.httpClient, m.cfg, apm.DeviationArgs{
		ServiceName:  stringArg(args, "service_name"),
		Env:          stringArg(args, "env"),
		StartTimeISO: windowEnd.Add(-15 * time.Minute).Format(time.RFC3339),
		EndTimeISO:   windowEnd.Format(time.RFC3339),
		MaxServices:  maxServices,
	})
	if err != nil {
		return nil, prev, err
	}

	next := cloneCursorState(prev, now)
	events := serviceDeviationOccurrences(serviceDeviationTransitionInput{
		entries:   deviations.Entries,
		previous:  prev,
		next:      next,
		bootstrap: bootstrap,
		now:       now,
	})
	return events, next, nil
}

type serviceDeviationTransitionInput struct {
	entries   []apm.LeaderboardEntry
	previous  cursorState
	next      cursorState
	bootstrap bool
	now       time.Time
}

func serviceDeviationOccurrences(in serviceDeviationTransitionInput) []EventOccurrence {
	var events []EventOccurrence
	changes := stateChanges{state: in.next.State, track: !in.bootstrap}
	seen := newSeenTracker(in.next.Seen, maxSeenIDs)
	tsStr := in.now.Format(time.RFC3339)
	for _, entry := range in.entries {
		key := entry.ServiceName + "|" + entry.Env + "|" + entry.SignalCategory
		sig := entry.Comparison.Classification
		prevSig, existed := in.previous.State[key]
		changes.record(key, sig)
		if in.bootstrap || (in.previous.Overflow && !existed) || (existed && prevSig == sig) || (sig != "regression" && sig != "shift") {
			continue
		}
		eventID := deterministicID("dev", key, sig,
			strconv.FormatFloat(entry.Comparison.Baseline.Value, 'g', -1, 64),
			strconv.FormatFloat(entry.Comparison.Current.Value, 'g', -1, 64))
		if !seen.add(eventID) {
			continue
		}
		var rel float64
		if entry.Comparison.RelativeDelta != nil {
			rel = *entry.Comparison.RelativeDelta
		}
		events = changes.appendOccurrence(events, EventOccurrence{
			EventID:   eventID,
			Name:      EventServiceDeviation,
			Timestamp: tsStr,
			Data: map[string]any{
				"service_name":    entry.ServiceName,
				"env":             entry.Env,
				"signal_category": entry.SignalCategory,
				"baseline":        entry.Comparison.Baseline.Value,
				"current":         entry.Comparison.Current.Value,
				"delta_percent":   rel,
			},
		})
	}
	return events
}

func (m *Manager) pollEmergingLogPatterns(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	serviceName := stringArg(args, "service_name")
	start := now.Add(-15 * time.Minute)
	var changeFactorPtr *float64
	if rawFactor, ok := args["change_factor"].(float64); ok && rawFactor > 1 {
		changeFactorPtr = &rawFactor
	}
	var severityFilters []string
	if severity := stringArg(args, "severity_text"); severity != "" {
		severityFilters = []string{severity}
	}
	queried, err := logs.QueryEmergingLogPatterns(ctx, m.httpClient, m.cfg, logs.GetEmergingLogPatternsArgs{
		LogPatternScopeArgs: logs.LogPatternScopeArgs{
			ServiceName:     serviceName,
			Env:             stringArg(args, "env"),
			SeverityFilters: severityFilters,
			StartTimeISO:    start.Format(time.RFC3339),
			EndTimeISO:      now.Format(time.RFC3339),
		},
		MinCount:     intArg(args, "min_count", 0),
		ChangeFactor: changeFactorPtr,
	})
	if err != nil {
		return nil, prev, err
	}

	next := cloneCursorState(prev, now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	var events []EventOccurrence
	tsStr := now.Format(time.RFC3339)
	for _, pattern := range queried.Response.Patterns {
		if pattern.Change != "new" && pattern.Change != "increased" {
			continue
		}
		eventID := deterministicID("log", queried.Response.Service, queried.Response.Env, pattern.Template, pattern.Change)
		if !seen.add(eventID) {
			continue
		}
		if bootstrap {
			continue
		}
		data := map[string]any{
			"service":        queried.Response.Service,
			"env":            queried.Response.Env,
			"template":       sanitizeText(pattern.Template, maxSanitizedTextLen),
			"change":         pattern.Change,
			"current_count":  pattern.Current.Count,
			"baseline_count": pattern.Baseline.Count,
			"sample":         sanitizeText(pattern.Sample, maxSanitizedTextLen),
		}
		if pattern.Ratio != nil {
			data["ratio"] = *pattern.Ratio
		}
		events = appendOccurrenceWithDelta(events, nil, EventOccurrence{
			EventID:   eventID,
			Name:      EventLogEmergingPattern,
			Timestamp: tsStr,
			Data:      data,
		})
	}
	next.Seen = seen.slice()
	return events, next, nil
}

func (m *Manager) pollLoopRuns(ctx context.Context, in pollSourceInput) ([]EventOccurrence, cursorState, error) {
	args, prev, bootstrap, now := in.args, in.previous, in.bootstrap, in.now
	items, err := apiloops.ListLoops(ctx, last9api.NewClient(m.httpClient, m.cfg), stringArg(args, "query"))
	if err != nil {
		return nil, prev, err
	}

	loopFilter := stringArg(args, "loop_id")
	statusFilter := stringArg(args, "status")
	next := cloneCursorState(prev, now)
	seen := newSeenTracker(next.Seen, maxSeenIDs)
	var events []EventOccurrence
	changes := stateChanges{state: next.State, track: !bootstrap}
	tsStr := now.Format(time.RFC3339)
	for _, item := range items {
		if loopFilter != "" && item.ID != loopFilter {
			continue
		}
		if item.LastRun == nil || item.LastRun.ID == "" {
			continue
		}
		if statusFilter != "" && !strings.EqualFold(item.LastRun.Status, statusFilter) {
			continue
		}
		runKey := item.LastRun.ID + ":" + item.LastRun.Status
		prevKey, existed := prev.State[item.ID]
		changes.record(item.ID, runKey)
		if bootstrap || (prev.Overflow && !existed) || (existed && prevKey == runKey) {
			continue
		}
		eventID := deterministicID("loop", item.ID, item.LastRun.ID, item.LastRun.Status)
		if !seen.add(eventID) {
			continue
		}
		events = changes.appendOccurrence(events, EventOccurrence{
			EventID:   eventID,
			Name:      EventLoopRunCompleted,
			Timestamp: firstNonEmpty(item.LastRun.StartedAt, tsStr),
			Data: map[string]any{
				"loop_id":     item.ID,
				"loop_name":   sanitizeText(item.Name, maxSanitizedTextLen),
				"action_mode": item.ActionMode,
				"run_id":      item.LastRun.ID,
				"run_status":  item.LastRun.Status,
				"started_at":  item.LastRun.StartedAt,
				"throttled":   item.LastRun.Throttled,
				"skipped":     item.LastRun.Skipped,
				"skip_reason": sanitizeText(item.LastRun.SkipReason, maxSanitizedTextLen),
			},
		})
	}
	next.Seen = seen.slice()
	return events, next, nil
}

func cloneCursorState(prev cursorState, now time.Time) cursorState {
	stateCopy := make(map[string]string, len(prev.State))
	for k, v := range prev.State {
		stateCopy[k] = v
	}
	return cursorState{
		Version:        cursorVersion,
		Event:          prev.Event,
		Owner:          prev.Owner,
		SinceMs:        now.UnixMilli(),
		LastTimestamp:  prev.LastTimestamp,
		LastID:         prev.LastID,
		Seen:           append([]string(nil), prev.Seen...),
		BoundarySeen:   append([]string(nil), prev.BoundarySeen...),
		BoundaryHash:   prev.BoundaryHash,
		BoundaryTarget: prev.BoundaryTarget,
		State:          stateCopy,
		Overflow:       prev.Overflow,
		LowerBoundMs:   prev.LowerBoundMs,
	}
}

func decodeListCursor(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(string(decoded))
}

func deterministicID(prefix string, parts ...string) string {
	hasher := sha256.New()
	for _, part := range parts {
		_, _ = hasher.Write([]byte(part))
		_, _ = hasher.Write([]byte{0})
	}
	var sum [sha256.Size]byte
	return prefix + "-" + hex.EncodeToString(hasher.Sum(sum[:0])[:10])
}

func isRE2Space(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isCleanPlainASCII(raw string) bool {
	if raw == "" {
		return true
	}
	if raw[0] == ' ' || raw[len(raw)-1] == ' ' {
		return false
	}
	prevSpace := false
	for i := range len(raw) {
		b := raw[i]
		if b >= utf8.RuneSelf || b == '<' {
			return false
		}
		if b == ' ' {
			if prevSpace {
				return false
			}
			prevSpace = true
			continue
		}
		if b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v' {
			return false
		}
		prevSpace = false
	}
	return true
}

// foldPrefixLen reports whether s starts with lowerPrefix under Go regexp (?i)
// folding, and how many bytes of s matched. Besides ASCII case, 's' also folds
// to 'ſ' (U+017F), the only non-ASCII fold among the letters of "script" and "style".
func foldPrefixLen(s, lowerPrefix string) (int, bool) {
	n := 0
	for i := range len(lowerPrefix) {
		want := lowerPrefix[i]
		if want == 's' && strings.HasPrefix(s[n:], "ſ") {
			n += len("ſ")
			continue
		}
		if n >= len(s) {
			return 0, false
		}
		b := s[n]
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if b != want {
			return 0, false
		}
		n++
	}
	return n, true
}

func indexScriptOrStyleClose(s string) (int, bool) {
	offset := 0
	for {
		idx := strings.IndexByte(s[offset:], '<')
		if idx < 0 {
			return 0, false
		}
		pos := offset + idx
		rest := s[pos:]
		if n, ok := foldPrefixLen(rest, "</script>"); ok {
			return pos + n, true
		}
		if n, ok := foldPrefixLen(rest, "</style>"); ok {
			return pos + n, true
		}
		offset = pos + 1
	}
}

// scriptBlocks finds, left to right, the spans the legacy
// `(?is)<(script|style)[^>]*>.*?</(script|style)>` pass removed: over the raw text,
// independent of tags, because that pass ran before tag stripping.
type scriptBlocks struct {
	raw        string
	start, end int  // the pending block, when ok
	ok         bool // a pending block was found
	searched   int  // no block starts in [last consumed end, searched) other than the pending one
	exhausted  bool // no block starts at or after searched
}

// startsBefore reports whether the next block starts before limit. It searches
// lazily, only up to limit, so a sanitizer that stops at its output limit does
// not scan the rest of the input.
func (s *scriptBlocks) startsBefore(limit int) bool {
	if s.ok {
		return s.start < limit
	}
	for !s.exhausted && s.searched < limit {
		idx := strings.IndexByte(s.raw[s.searched:limit], '<')
		if idx < 0 {
			s.searched = limit
			return false
		}
		pos := s.searched + idx
		s.searched = pos + 1
		if s.openAt(pos) {
			return true
		}
	}
	return false
}

// openAt records a block opening at pos, if any. Once one opening has no '>' or no
// closing tag after it, no later opening can, so the search is exhausted.
func (s *scriptBlocks) openAt(pos int) bool {
	n, isOpen := foldPrefixLen(s.raw[pos+1:], "script")
	if !isOpen {
		n, isOpen = foldPrefixLen(s.raw[pos+1:], "style")
	}
	if !isOpen {
		return false
	}
	nameEnd := pos + 1 + n
	gt := strings.IndexByte(s.raw[nameEnd:], '>')
	if gt < 0 {
		s.exhausted = true
		return false
	}
	afterOpen := nameEnd + gt + 1
	closeOff, found := indexScriptOrStyleClose(s.raw[afterOpen:])
	if !found {
		s.exhausted = true
		return false
	}
	s.start, s.end, s.ok = pos, afterOpen+closeOff, true
	return true
}

// consume drops the pending block; the search resumes after it.
func (s *scriptBlocks) consume() {
	s.ok = false
	s.searched = s.end
}

// closingGT returns the first '>' after the '<' at i that lies outside every block
// (the legacy tag pass saw blocks as " "), or -1, and the block state once a tag
// ending there has been stripped: a tag may swallow blocks.
func (s scriptBlocks) closingGT(i int) (int, scriptBlocks) {
	from := i + 1
	for {
		gt := strings.IndexByte(s.raw[from:], '>')
		if gt < 0 {
			return -1, s
		}
		gtPos := from + gt
		if !s.startsBefore(gtPos) {
			return gtPos, s
		}
		from = s.end
		s.consume()
	}
}

func sanitizeText(raw string, limit int) string {
	if (limit <= 0 || len(raw) <= limit) && isCleanPlainASCII(raw) {
		return raw
	}
	bufCap := len(raw)
	if limit > 0 && bufCap > limit+1 {
		bufCap = limit + 1
	}
	out := make([]byte, 0, bufCap)
	started := false
	pendingSpace := false
	var pendingWS []byte
	emitRE2Space := func() {
		if !started {
			return
		}
		if len(pendingWS) > 0 {
			if !pendingSpace {
				pendingWS = append(pendingWS, ' ')
				pendingSpace = true
			}
			return
		}
		pendingSpace = true
	}
	emitUnicodeWS := func(ws string) {
		if !started {
			return
		}
		if pendingSpace && len(pendingWS) == 0 {
			pendingWS = append(pendingWS, ' ')
		}
		pendingWS = append(pendingWS, ws...)
		pendingSpace = false
	}
	flushPending := func() bool {
		if len(pendingWS) > 0 {
			if limit > 0 && len(out) >= limit {
				return false
			}
			out = append(out, pendingWS...)
			pendingWS = pendingWS[:0]
			pendingSpace = false
		} else if pendingSpace {
			if limit > 0 && len(out) >= limit {
				return false
			}
			out = append(out, ' ')
			pendingSpace = false
		}
		return true
	}
	emitBytes := func(b string) bool {
		if !flushPending() || (limit > 0 && len(out) >= limit) {
			return false
		}
		out = append(out, b...)
		started = true
		return true
	}
	emitByte := func(b byte) bool {
		if !flushPending() || (limit > 0 && len(out) >= limit) {
			return false
		}
		out = append(out, b)
		started = true
		return true
	}

	blocks := scriptBlocks{raw: raw}
	noClosingGT := false
	for i := 0; i < len(raw); {
		b := raw[i]
		if b == '<' && blocks.startsBefore(i+1) {
			i = blocks.end
			blocks.consume()
			emitRE2Space()
			continue
		}
		if !noClosingGT && b == '<' {
			gt, afterTag := blocks.closingGT(i)
			if gt < 0 {
				noClosingGT = true
			} else if gt > i+1 {
				blocks = afterTag
				i = gt + 1
				emitRE2Space()
				continue
			}
		}
		if b < utf8.RuneSelf {
			if isRE2Space(b) {
				emitRE2Space()
			} else if b == '\v' {
				emitUnicodeWS("\v")
			} else if !emitByte(b) {
				return string(out[:limit]) + "…"
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(raw[i:])
		if unicode.IsSpace(r) {
			emitUnicodeWS(raw[i : i+size])
		} else if !emitBytes(raw[i : i+size]) {
			return string(out[:limit]) + "…"
		}
		i += size
	}
	if limit > 0 && len(out) > limit {
		return string(out[:limit]) + "…"
	}
	return string(out)
}

func stringArg(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func intArg(args map[string]any, key string, fallback int) int {
	switch value := args[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	}
	return fallback
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func sortStringsCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}
