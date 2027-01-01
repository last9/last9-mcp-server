package events

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	apievents "last9-mcp/internal/last9api/mcpevents"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

const (
	defaultSubscriptionTTLMs = int64(3600000)
	// tokenExpiryCapSlack absorbs clock skew between this server and the API,
	// which stamps expiry from its own clock.
	tokenExpiryCapSlack                    = 5 * time.Second
	webhookHTTPTimeout                     = 10 * time.Second
	webhookIdleBackoffMaxMultiplier        = 6
	webhookUnsupportedBackoffMaxMultiplier = 60
)

// SubscriptionRecord holds a webhook subscription managed by SubscriptionStore.
type SubscriptionRecord struct {
	ID                   string
	EventName            string
	Arguments            json.RawMessage
	CallbackURL          string
	Secret               string
	Cursor               string
	Status               string
	RefreshBefore        string
	ExpiresAt            time.Time
	DeliveryStatus       string
	LastDeliveredAt      string
	LastError            string
	FailedSince          string
	FailureCount         int
	NextRetryAt          time.Time
	CallerOwner          string
	AuthorizationContext string
	// revision identifies one stored version of the subscription in
	// MemorySubscriptionStore, so a delivery that began before a refresh
	// does not record its outcome on the replacement.
	revision uint64
	// preserveCursor is true when the caller omitted cursor/since, so
	// CreateOrRefresh keeps stored progress even across concurrent creates.
	preserveCursor bool
}

// SubscriptionStore persists and delivers webhook subscriptions.
type SubscriptionStore interface {
	CreateOrRefresh(ctx context.Context, record SubscriptionRecord) (SubscriptionRecord, error)
	Delete(ctx context.Context, id string) error
	ListActive(ctx context.Context) ([]SubscriptionRecord, error)
	Deliver(ctx context.Context, record SubscriptionRecord, occurrence EventOccurrence, nextCursor string) error
	CommitCursor(ctx context.Context, record SubscriptionRecord, nextCursor string) error
}

// APISubscriptionStore delegates webhook persistence and signed delivery to the Last9 API.
type APISubscriptionStore struct {
	httpClient *http.Client
	cfg        models.Config
}

// NewAPISubscriptionStore creates an API-backed webhook subscription store.
func NewAPISubscriptionStore(httpClient *http.Client, cfg models.Config) *APISubscriptionStore {
	return &APISubscriptionStore{httpClient: httpClient, cfg: cfg}
}

func (s *APISubscriptionStore) client() *last9api.Client {
	return last9api.NewClient(s.httpClient, s.cfg)
}

func (s *APISubscriptionStore) CreateOrRefresh(ctx context.Context, record SubscriptionRecord) (SubscriptionRecord, error) {
	ttlMs := defaultSubscriptionTTLMs
	if !record.ExpiresAt.IsZero() {
		ttlMs = max(time.Until(record.ExpiresAt).Milliseconds(), 60000)
	}
	sub, err := apievents.CreateSubscription(ctx, s.client(), apievents.CreateSubscriptionInput{
		ID:                   record.ID,
		EventName:            record.EventName,
		Arguments:            record.Arguments,
		CallbackURL:          record.CallbackURL,
		Secret:               record.Secret,
		Cursor:               record.Cursor,
		TTLMs:                ttlMs,
		AuthorizationContext: record.AuthorizationContext,
	})
	if err != nil {
		var upstreamErr *utils.UpstreamHTTPError
		if errors.As(err, &upstreamErr) && upstreamErr.StatusCode == http.StatusNotFound {
			return SubscriptionRecord{}, NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable", webhookUnavailableErrorData())
		}
		if cause, ok := unknownWriteOutcome(err); ok {
			// Retrying with the same id refreshes rather than duplicates, so
			// that is the only safe reconciliation the protocol offers.
			recovery := fmt.Sprintf("Retry events/subscribe with id %q to create or refresh that subscription.", record.ID)
			if record.ID == "" {
				recovery = "It may have created a subscription with a server-assigned id that expires after its ttlMs. Retry with an explicit id so later retries refresh it instead of creating another."
			}
			return SubscriptionRecord{}, uncertainWriteError("events/subscribe", cause, recovery)
		}
		return SubscriptionRecord{}, err
	}
	return recordFromAPI(sub), nil
}

// recordFromAPI is the one mapping from the API's subscription to the
// dispatcher's record, so create and list cannot drift apart.
func recordFromAPI(sub apievents.Subscription) SubscriptionRecord {
	expiresAt, _ := time.Parse(time.RFC3339, sub.ExpiresAt)
	nextRetryAt, _ := time.Parse(time.RFC3339, sub.NextRetryAt)
	return SubscriptionRecord{
		ID:                   sub.ID,
		EventName:            sub.EventName,
		Arguments:            sub.Arguments,
		CallbackURL:          sub.CallbackURL,
		Cursor:               sub.Cursor,
		Status:               sub.Status,
		RefreshBefore:        sub.RefreshBefore,
		ExpiresAt:            expiresAt,
		DeliveryStatus:       sub.DeliveryStatus,
		LastDeliveredAt:      sub.LastDeliveredAt,
		LastError:            sub.LastError,
		FailureCount:         sub.FailureCount,
		NextRetryAt:          nextRetryAt,
		AuthorizationContext: sub.AuthorizationContext,
	}
}

func (s *APISubscriptionStore) Delete(ctx context.Context, id string) error {
	err := apievents.DeleteSubscription(ctx, s.client(), id)
	if isNotFound(err) {
		return s.notFoundCause(ctx)
	}
	// The backend rejects a malformed id with 400; no subscription can have it.
	var upstreamErr *utils.UpstreamHTTPError
	if errors.As(err, &upstreamErr) && upstreamErr.StatusCode == http.StatusBadRequest {
		return NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	if cause, ok := unknownWriteOutcome(err); ok {
		recovery := fmt.Sprintf("Retry events/unsubscribe with id %q; \"subscription not found\" then confirms it was removed.", id)
		return uncertainWriteError("events/unsubscribe", cause, recovery)
	}
	return err
}

func WebhookReadOnlyError() *jsonrpc.Error {
	return NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable in read-only mode", webhookUnavailableErrorData())
}

// notFoundCause tells a backend without the subscriptions API, which 404s on
// every route, from a subscription id it does not know.
func (s *APISubscriptionStore) notFoundCause(ctx context.Context) error {
	_, err := apievents.ListSubscriptions(ctx, s.client())
	if isNotFound(err) {
		return NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable", webhookUnavailableErrorData())
	}
	if err != nil {
		return err
	}
	return NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
}

func isNotFound(err error) bool {
	var upstreamErr *utils.UpstreamHTTPError
	return errors.As(err, &upstreamErr) && upstreamErr.StatusCode == http.StatusNotFound
}

func webhookUnavailableErrorData() map[string]any {
	return map[string]any{
		"feature":          DeliveryModeWebhook,
		"fallbackDelivery": []string{DeliveryModePoll, DeliveryModePush},
		"hint":             "Webhook delivery requires write access and backend support; use poll or push delivery instead.",
	}
}

func unknownWriteOutcome(err error) (string, bool) {
	var unknown *utils.WriteOutcomeUnknownError
	if !errors.As(err, &unknown) {
		return "", false
	}
	return unknown.Cause, true
}

func uncertainWriteError(method, cause, recovery string) *jsonrpc.Error {
	return NewEventsError(jsonrpc.CodeInternalError,
		fmt.Sprintf("%s may or may not have been applied (%s). %s", method, cause, recovery),
		map[string]string{"outcome": "unknown"})
}

func (s *APISubscriptionStore) ListActive(ctx context.Context) ([]SubscriptionRecord, error) {
	items, err := apievents.ListSubscriptions(ctx, s.client())
	if err != nil {
		var upstreamErr *utils.UpstreamHTTPError
		if errors.As(err, &upstreamErr) && upstreamErr.StatusCode == http.StatusNotFound {
			return nil, NewEventsError(CodeUnsupported, "webhook subscriptions are unavailable", webhookUnavailableErrorData())
		}
		return nil, err
	}
	records := make([]SubscriptionRecord, 0, len(items))
	for _, item := range items {
		records = append(records, recordFromAPI(item))
	}
	return records, nil
}

func (s *APISubscriptionStore) Deliver(ctx context.Context, record SubscriptionRecord, occurrence EventOccurrence, nextCursor string) error {
	occurrence.Cursor = &nextCursor
	payload, err := json.Marshal(occurrence)
	if err != nil {
		return err
	}
	_, err = apievents.DeliverEvent(ctx, s.client(), apievents.DeliverEventInput{
		SubscriptionID: record.ID,
		CallbackURL:    record.CallbackURL,
		EventID:        occurrence.EventID,
		Payload:        payload,
		Cursor:         nextCursor,
	})
	return err
}

func (s *APISubscriptionStore) CommitCursor(ctx context.Context, record SubscriptionRecord, nextCursor string) error {
	record.Cursor = nextCursor
	_, err := s.CreateOrRefresh(ctx, record)
	return err
}

// MemorySubscriptionStore stores webhook subscriptions in memory and delivers signed webhooks directly.
type MemorySubscriptionStore struct {
	mu         sync.Mutex
	items      map[string]SubscriptionRecord
	seq        int64
	revisions  uint64
	httpClient *http.Client
	now        func() time.Time

	// Per subscription, the webhook-id sent for each event since the cursor last
	// advanced: a failure resends the whole batch, and SEP-3415 retries keep their
	// webhook-id. maxPollOccurrences bounds each map.
	messageIDs map[string]map[string]string
}

// NewMemorySubscriptionStore builds an in-memory webhook store with SSRF-safe delivery.
func NewMemorySubscriptionStore() *MemorySubscriptionStore {
	return &MemorySubscriptionStore{
		items:      map[string]SubscriptionRecord{},
		httpClient: newLocalWebhookClient(),
		now:        func() time.Time { return utils.Now().UTC() },
		messageIDs: map[string]map[string]string{},
	}
}

// SetHTTPClientForTests overrides the HTTP client used for challenge and webhook delivery.
func (s *MemorySubscriptionStore) SetHTTPClientForTests(client *http.Client) {
	s.httpClient = client
}

type subscriptionKey struct {
	callerOwner   string
	callbackURL   string
	eventName     string
	canonicalArgs string
}

func (s *MemorySubscriptionStore) activeRecord(id string) (SubscriptionRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeLocked(id)
}

func (s *MemorySubscriptionStore) findActiveByKey(key subscriptionKey) (SubscriptionRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findActiveByKeyLocked(key)
}

func (s *MemorySubscriptionStore) findActiveByKeyLocked(key subscriptionKey) (SubscriptionRecord, bool) {
	baseID := deriveSubscriptionID(key.callerOwner, key.callbackURL, key.eventName, key.canonicalArgs)
	if item, ok := s.activeLocked(baseID); ok && item.CallerOwner == key.callerOwner && webhookSubscriptionKeyMatch(item, key.callbackURL, key.eventName, key.canonicalArgs) {
		return item, true
	}
	ids := make([]string, 0, len(s.items))
	for id := range s.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if item, ok := s.activeLocked(id); ok && item.CallerOwner == key.callerOwner && webhookSubscriptionKeyMatch(item, key.callbackURL, key.eventName, key.canonicalArgs) {
			return item, true
		}
	}
	return SubscriptionRecord{}, false
}

func (s *MemorySubscriptionStore) allocateSubscriptionIDLocked(key subscriptionKey) string {
	baseID := deriveSubscriptionID(key.callerOwner, key.callbackURL, key.eventName, key.canonicalArgs)
	if _, occupied := s.activeLocked(baseID); !occupied {
		return baseID
	}
	for {
		s.seq++
		candidate := fmt.Sprintf("%s_%d", baseID, s.seq)
		if _, occupied := s.activeLocked(candidate); !occupied {
			return candidate
		}
	}
}

// keyedTargetLocked returns the ID a no-ID subscribe for key commits under:
// the key's active subscription, else verifiedID while still free, else a
// fresh ID. Callers must hold s.mu.
func (s *MemorySubscriptionStore) keyedTargetLocked(key subscriptionKey, verifiedID string) (string, SubscriptionRecord, bool) {
	if current, ok := s.findActiveByKeyLocked(key); ok {
		return current.ID, current, true
	}
	if verifiedID != "" {
		if _, occupied := s.activeLocked(verifiedID); !occupied {
			return verifiedID, SubscriptionRecord{}, false
		}
	}
	return s.allocateSubscriptionIDLocked(key), SubscriptionRecord{}, false
}

// maxKeyedVerifyAttempts bounds re-verification while overlapping subscribes
// for one key keep moving its ID between verification and commit.
const maxKeyedVerifyAttempts = 3

func (s *MemorySubscriptionStore) CreateOrRefresh(ctx context.Context, record SubscriptionRecord) (SubscriptionRecord, error) {
	canonicalArgs, err := canonicalizeArguments(record.Arguments)
	if err != nil {
		return SubscriptionRecord{}, NewEventsError(CodeInvalidParams, err.Error())
	}
	key := subscriptionKey{
		callerOwner:   record.CallerOwner,
		callbackURL:   record.CallbackURL,
		eventName:     record.EventName,
		canonicalArgs: canonicalArgs,
	}
	explicitID := record.ID != ""
	suppliedSecret := record.Secret
	var existing SubscriptionRecord
	var hasExisting bool
	s.mu.Lock()
	if explicitID {
		existing, hasExisting = s.activeLocked(record.ID)
	} else {
		record.ID, existing, hasExisting = s.keyedTargetLocked(key, "")
	}
	s.mu.Unlock()
	if explicitID && !hasExisting {
		return SubscriptionRecord{}, NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	if record.ExpiresAt.IsZero() {
		record.ExpiresAt = s.now().Add(time.Hour)
	}
	record.RefreshBefore = record.ExpiresAt.Add(-2 * time.Minute).UTC().Format(time.RFC3339)

	// The receiver keys the secret by the X-MCP-Subscription-Id it verified, so
	// commit only under that ID: if an overlapping subscribe moved the key's ID
	// meanwhile, verify again under the new one.
	for attempt := 1; ; attempt++ {
		record.Secret = suppliedSecret
		if hasExisting && record.Secret == "" {
			record.Secret = existing.Secret
		}
		if _, err := validateStandardWebhookSecret(record.Secret); err != nil {
			return SubscriptionRecord{}, NewEventsError(CodeInvalidParams, err.Error())
		}
		if err := s.verifyChallenge(ctx, record); err != nil {
			return SubscriptionRecord{}, NewEventsError(CodeCallbackEndpointError, err.Error(), map[string]string{"reason": "challenge_failed"})
		}

		s.mu.Lock()
		if explicitID {
			existing, hasExisting = s.activeLocked(record.ID)
			break
		}
		var target string
		target, existing, hasExisting = s.keyedTargetLocked(key, record.ID)
		if target == record.ID {
			break
		}
		s.mu.Unlock()
		if attempt == maxKeyedVerifyAttempts {
			return SubscriptionRecord{}, fmt.Errorf("subscription %q changed during verification; retry events/subscribe", record.ID)
		}
		record.ID = target
	}
	current, stillActive := existing, hasExisting
	if stillActive {
		sameEvent := current.EventName == record.EventName
		if sameEvent && (record.preserveCursor || record.Cursor == "") {
			if current.Cursor != "" || record.Cursor == "" {
				record.Cursor = current.Cursor
			}
		} else if !sameEvent || record.Cursor != current.Cursor {
			delete(s.messageIDs, record.ID)
		}
		if record.CallbackURL == current.CallbackURL {
			if current.DeliveryStatus == "" {
				record.DeliveryStatus = "healthy"
			} else {
				record.DeliveryStatus = current.DeliveryStatus
			}
			record.LastDeliveredAt = current.LastDeliveredAt
			record.LastError = current.LastError
			record.FailedSince = current.FailedSince
			record.FailureCount = current.FailureCount
			record.NextRetryAt = current.NextRetryAt
		} else {
			record.DeliveryStatus = "healthy"
		}
	} else {
		record.DeliveryStatus = "healthy"
	}
	record.preserveCursor = false
	s.revisions++
	record.revision = s.revisions
	s.items[record.ID] = record
	s.mu.Unlock()
	return record, nil
}

func (s *MemorySubscriptionStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[id]; !ok {
		return NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	delete(s.items, id)
	delete(s.messageIDs, id)
	return nil
}

func (s *MemorySubscriptionStore) ListActive(_ context.Context) ([]SubscriptionRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := make([]SubscriptionRecord, 0, len(s.items))
	for id := range s.items {
		if item, ok := s.activeLocked(id); ok {
			records = append(records, item)
		}
	}
	return records, nil
}

// activeLocked returns the subscription unless it is missing or expired,
// deleting expired ones so every read enforces the TTL the same way.
// Callers must hold s.mu.
func (s *MemorySubscriptionStore) activeLocked(id string) (SubscriptionRecord, bool) {
	item, ok := s.items[id]
	if !ok {
		return SubscriptionRecord{}, false
	}
	if item.ExpiresAt.Before(s.now()) {
		delete(s.items, id)
		delete(s.messageIDs, id)
		return SubscriptionRecord{}, false
	}
	return item, true
}

func (s *MemorySubscriptionStore) Deliver(ctx context.Context, record SubscriptionRecord, occurrence EventOccurrence, nextCursor string) error {
	occurrence.Cursor = &nextCursor
	body, err := json.Marshal(occurrence)
	if err != nil {
		return err
	}
	msgID, err := s.deliveryMessageID(record.ID, occurrence.EventID)
	if err != nil {
		return err
	}
	_, err = s.postSigned(ctx, record, msgID, body)
	s.recordDelivery(record, err)
	return err
}

// recordDelivery returns the delivery's status and records it only on the
// revision it was sent to, so a delivery racing Delete or a refresh never
// recreates the subscription or marks its replacement.
func (s *MemorySubscriptionStore) recordDelivery(sent SubscriptionRecord, deliveryErr error) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[sent.ID]
	if !ok || item.revision != sent.revision {
		if deliveryErr != nil {
			return "failing"
		}
		return "healthy"
	}
	nowStr := s.now().UTC().Format(time.RFC3339)
	if deliveryErr != nil {
		item.DeliveryStatus = "failing"
		item.LastError = deliveryErr.Error()
		item.FailureCount++
		if item.FailedSince == "" {
			item.FailedSince = nowStr
		}
	} else {
		item.DeliveryStatus = "healthy"
		item.LastError = ""
		item.FailureCount = 0
		item.FailedSince = ""
		item.LastDeliveredAt = nowStr
	}
	s.items[sent.ID] = item
	return item.DeliveryStatus
}

// deliveryMessageID returns the webhook-id already sent for this event since the
// cursor last advanced, or records a fresh one.
func (s *MemorySubscriptionStore) deliveryMessageID(subscriptionID, eventID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if msgID, ok := s.messageIDs[subscriptionID][eventID]; ok {
		return msgID, nil
	}
	msgID, err := randomWebhookMessageID("msg")
	if err != nil {
		return "", err
	}
	if s.messageIDs[subscriptionID] == nil {
		s.messageIDs[subscriptionID] = map[string]string{}
	}
	s.messageIDs[subscriptionID][eventID] = msgID
	return msgID, nil
}

func (s *MemorySubscriptionStore) CommitCursor(_ context.Context, record SubscriptionRecord, nextCursor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[record.ID]
	if !ok {
		return NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	item.Cursor = nextCursor
	s.items[record.ID] = item
	// Events before the new cursor are never resent.
	delete(s.messageIDs, record.ID)
	return nil
}

func (s *MemorySubscriptionStore) verifyChallenge(ctx context.Context, record SubscriptionRecord) error {
	tokenBytes := make([]byte, 12)
	if _, err := rand.Read(tokenBytes); err != nil {
		return err
	}
	challenge := hex.EncodeToString(tokenBytes)
	body, err := json.Marshal(map[string]string{
		"type":      "verification",
		"challenge": challenge,
	})
	if err != nil {
		return err
	}
	msgID, err := randomWebhookMessageID("msg_verification")
	if err != nil {
		return err
	}
	respBody, err := s.postSigned(ctx, record, msgID, body)
	if err != nil {
		return fmt.Errorf("webhook challenge failed: %w", err)
	}
	var ack struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(respBody, &ack); err != nil || ack.Challenge != challenge {
		return fmt.Errorf("webhook challenge response mismatch")
	}
	return nil
}

func (s *MemorySubscriptionStore) postSigned(ctx context.Context, record SubscriptionRecord, messageID string, body []byte) ([]byte, error) {
	ts := strconv.FormatInt(s.now().Unix(), 10)
	sig, err := SignStandardWebhook(record.Secret, messageID, ts, body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, record.CallbackURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", messageID)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", sig)
	req.Header.Set("X-MCP-Subscription-Id", record.ID)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("webhook returned status %d", resp.StatusCode)
	}
	return respBody, nil
}

// Subscribe creates or refreshes a webhook subscription after validating mode, URL, and arguments.
func (m *Manager) Subscribe(ctx context.Context, params *SubscribeEventsParams) (*SubscribeEventsResult, error) {
	if m.cfg.ToolFilter.ReadOnly {
		return nil, WebhookReadOnlyError()
	}
	if params == nil || strings.TrimSpace(params.Name) == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing event name"}
	}
	descriptor, ok := LookupDescriptor(m.served, m.cfg.ToolFilter.ReadOnly, params.Name)
	if !ok {
		return nil, NewEventsError(CodeNotFound, fmt.Sprintf("unknown or disabled event %q", params.Name), map[string]string{"kind": "event"})
	}
	if params.Delivery.Mode != DeliveryModeWebhook || !SupportsDelivery(descriptor, params.Delivery.Mode) {
		return nil, NewEventsError(CodeUnsupported, fmt.Sprintf("delivery mode %q is not supported", params.Delivery.Mode), map[string]any{
			"feature":          "deliveryMode",
			"value":            params.Delivery.Mode,
			"fallbackDelivery": []string{DeliveryModePoll, DeliveryModePush},
			"hint":             "Webhook delivery requires write access and backend support; use poll or push delivery instead.",
		})
	}
	if err := validateHTTPSCallbackURL(params.Delivery.URL); err != nil {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
	}
	if _, err := validateStandardWebhookSecret(params.Delivery.Secret); err != nil {
		return nil, NewEventsError(CodeInvalidParams, err.Error())
	}
	if _, err := ValidateEventArguments(descriptor, params.Arguments); err != nil {
		return nil, NewEventsError(CodeInvalidParams, err.Error(), argumentValidationErrorData(descriptor))
	}
	if params.MaxAgeMs < 0 {
		return nil, NewEventsError(CodeInvalidParams, "maxAgeMs must be non-negative")
	}
	canonicalArgs, err := canonicalizeArguments(params.Arguments)
	if err != nil {
		return nil, NewEventsError(CodeInvalidParams, err.Error())
	}

	initialCursor := ""
	truncated := false
	if params.Cursor != nil {
		initialCursor = strings.TrimSpace(*params.Cursor)
	}
	rawSince := strings.TrimSpace(params.Since)
	if initialCursor != "" && rawSince != "" {
		return nil, NewEventsError(CodeInvalidParams, "cursor and since cannot be used together")
	}

	callbackURL := strings.TrimSpace(params.Delivery.URL)
	subID := strings.TrimSpace(params.ID)
	callerOwner, err := m.cursorOwner(ctx)
	if err != nil {
		return nil, err
	}
	explicitPosition := initialCursor != "" || rawSince != ""
	preserveCursor := !explicitPosition
	reusedCursor := false
	if subID == "" {
		if _, isAPI := m.store.(*APISubscriptionStore); isAPI {
			existingSub, found, err := m.findMatchingSubscription(ctx, callbackURL, params.Name, canonicalArgs)
			if err != nil {
				return nil, err
			}
			if found {
				subID = existingSub.ID
				if !explicitPosition && existingSub.Cursor != "" {
					initialCursor = existingSub.Cursor
					reusedCursor = true
				}
			}
		}
	}
	if mem, isMem := m.store.(*MemorySubscriptionStore); isMem && !explicitPosition {
		var (
			existingSub SubscriptionRecord
			found       bool
		)
		if subID != "" {
			existingSub, found = mem.activeRecord(subID)
		} else {
			existingSub, found = mem.findActiveByKey(subscriptionKey{
				callerOwner:   callerOwner,
				callbackURL:   callbackURL,
				eventName:     params.Name,
				canonicalArgs: canonicalArgs,
			})
		}
		if found && existingSub.EventName == params.Name && existingSub.Cursor != "" {
			initialCursor = existingSub.Cursor
			reusedCursor = true
		}
	}

	if !reusedCursor {
		if initialCursor == "" {
			started, err := m.startingCursor(ctx, descriptor, rawSince, params)
			if err != nil {
				return nil, err
			}
			initialCursor = started
		} else {
			now := m.now()
			state, expired, err := m.decodeCursorForOwner(initialCursor, params.Name, now, callerOwner)
			if err != nil {
				return nil, err
			}
			// SEP-3415 lets a server honor a maxAgeMs floor past the cursor by
			// resetting to now and reporting the gap, as for an expired cursor.
			pastFloor := params.MaxAgeMs > 0 && cursorPosition(state).Before(maxAgeFloor(now, params.MaxAgeMs))
			if expired || pastFloor {
				truncated = true
				started, err := m.startingCursor(ctx, descriptor, "", params)
				if err != nil {
					return nil, err
				}
				initialCursor = started
			}
		}
		initialCursor, err = m.durableCursor(initialCursor, params.Name)
		if err != nil {
			return nil, err
		}
	}

	ttlMs := params.TTLMs
	if ttlMs <= 0 {
		ttlMs = defaultSubscriptionTTLMs
	}
	sealed, err := m.authorizationContext(ctx, callbackURL)
	if err != nil {
		return nil, err
	}
	requestedExpiry := m.now().Add(time.Duration(ttlMs) * time.Millisecond)
	saved, err := m.store.CreateOrRefresh(ctx, SubscriptionRecord{
		ID:                   subID,
		EventName:            params.Name,
		Arguments:            params.Arguments,
		CallbackURL:          callbackURL,
		Secret:               strings.TrimSpace(params.Delivery.Secret),
		Cursor:               initialCursor,
		ExpiresAt:            requestedExpiry,
		CallerOwner:          callerOwner,
		AuthorizationContext: sealed,
		preserveCursor:       preserveCursor,
	})
	if err != nil {
		return nil, err
	}
	cursorCopy := saved.Cursor
	var effectiveTTLMs int64
	var cappedByTokenExpiry bool
	if !saved.ExpiresAt.IsZero() {
		effectiveTTLMs = max(saved.ExpiresAt.Sub(m.now()).Milliseconds(), 0)
		// Compare expiry timestamps, not remaining TTL: time spent in the callback
		// challenge shortens the TTL without the store capping anything.
		cappedByTokenExpiry = saved.ExpiresAt.Before(requestedExpiry.Add(-tokenExpiryCapSlack))
	}
	return &SubscribeEventsResult{
		ResultType:          "complete",
		ID:                  saved.ID,
		RefreshBefore:       saved.RefreshBefore,
		Cursor:              &cursorCopy,
		Truncated:           truncated,
		DeliveryStatus:      buildDeliveryStatus(saved),
		EffectiveTTLMs:      effectiveTTLMs,
		CappedByTokenExpiry: cappedByTokenExpiry,
	}, nil
}

// startingCursor picks where a subscription without a usable cursor begins:
// at since when given, otherwise at the event's current watermark. Events
// without poll support have no watermark, so they start at subscription time.
func (m *Manager) startingCursor(ctx context.Context, descriptor EventDescriptor, rawSince string, params *SubscribeEventsParams) (string, error) {
	if rawSince == "" && SupportsDelivery(descriptor, DeliveryModePoll) {
		polled, err := m.Poll(ctx, &PollEventsParams{Name: params.Name, Arguments: params.Arguments})
		if err != nil || polled.Cursor == nil {
			return "", err
		}
		return *polled.Cursor, nil
	}
	owner, err := m.cursorOwner(ctx)
	if err != nil {
		return "", err
	}
	now := m.now().UTC()
	state := cursorState{
		Version: cursorVersion,
		Event:   params.Name,
		Owner:   owner,
		SinceMs: now.UnixMilli(),
		State:   map[string]string{},
	}
	if rawSince != "" {
		sinceTime, err := parseBoundedSince(rawSince, now)
		if err != nil {
			return "", err
		}
		state = sinceCursorState(state, sinceTime)
	}
	return encodeCursor(state, m.cursorKey)
}

func isWebhookUnsupportedError(err error) bool {
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) && rpcErr.Code == CodeUnsupported {
		return true
	}
	return isNotFound(err)
}

// nextWebhookPollInterval keeps the base interval while any subscription is
// active, even if one delivery failed, so a bad callback cannot delay the rest.
func nextWebhookPollInterval(base, current time.Duration, active int, err error) time.Duration {
	if active > 0 {
		return base
	}
	maxInterval := base * webhookIdleBackoffMaxMultiplier
	if isWebhookUnsupportedError(err) {
		maxInterval = base * webhookUnsupportedBackoffMaxMultiplier
	}
	next := current * 2
	if next < base {
		next = base
	}
	if next > maxInterval {
		return maxInterval
	}
	return next
}

func (m *Manager) startWebhookDispatcher() {
	started := false
	m.dispatchOnce.Do(func() {
		started = true
		ctx, cancel := context.WithCancel(context.Background())
		m.dispatchCancel = cancel
		m.dispatchDone = make(chan struct{})
		go func() {
			defer close(m.dispatchDone)
			baseInterval := time.Duration(max(m.webhookPollMs, 1)) * time.Millisecond
			active, err := m.dispatchScheduledWebhooks(ctx)
			interval := nextWebhookPollInterval(baseInterval, baseInterval, active, err)
			timer := time.NewTimer(interval)
			defer timer.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-m.dispatchWake:
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					interval = baseInterval
				case <-timer.C:
				}
				active, err = m.dispatchScheduledWebhooks(ctx)
				interval = nextWebhookPollInterval(baseInterval, interval, active, err)
				timer.Reset(interval)
			}
		}()
	})
	if !started && m.dispatchWake != nil {
		select {
		case m.dispatchWake <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) dispatchScheduledWebhooks(ctx context.Context) (int, error) {
	active, err := m.dispatchWebhooksPass(ctx)
	if err != nil && !errors.Is(err, context.Canceled) && !isWebhookUnsupportedError(err) {
		slog.ErrorContext(ctx, "scheduled webhook dispatch failed", "error", err)
	}
	return active, err
}

// StartWebhookDispatcher resumes webhook delivery for persisted subscriptions.
func (m *Manager) StartWebhookDispatcher() {
	m.startWebhookDispatcher()
}

// Close stops background webhook delivery and waits for the active pass to finish.
func (m *Manager) Close() {
	if m.dispatchCancel == nil {
		return
	}
	m.dispatchCancel()
	<-m.dispatchDone
}

func (m *Manager) ListSubscriptions(ctx context.Context) (*ListSubscriptionsResult, error) {
	records, err := m.store.ListActive(ctx)
	if err != nil {
		return nil, err
	}
	summaries := make([]SubscriptionSummary, 0, len(records))
	for _, r := range records {
		expiresAt := ""
		if !r.ExpiresAt.IsZero() {
			expiresAt = r.ExpiresAt.UTC().Format(time.RFC3339)
		}
		summaries = append(summaries, SubscriptionSummary{
			ID:              r.ID,
			EventName:       r.EventName,
			Arguments:       r.Arguments,
			CallbackURL:     r.CallbackURL,
			Cursor:          r.Cursor,
			Status:          r.Status,
			DeliveryStatus:  r.DeliveryStatus,
			RefreshBefore:   r.RefreshBefore,
			ExpiresAt:       expiresAt,
			LastDeliveredAt: r.LastDeliveredAt,
			LastError:       r.LastError,
			FailureCount:    r.FailureCount,
		})
	}
	return &ListSubscriptionsResult{
		ResultType:    "complete",
		Subscriptions: summaries,
	}, nil
}

func (m *Manager) TestSubscription(ctx context.Context, params *TestEventParams) (*TestEventResult, error) {
	if params == nil {
		return nil, errMissingSubscriptionID
	}
	id, err := requiredSubscriptionID(params.ID, params.idNotString)
	if err != nil {
		return nil, err
	}
	tester, ok := m.store.(interface {
		Test(ctx context.Context, id string) (TestEventResult, error)
	})
	if !ok {
		return nil, NewEventsError(CodeUnsupported, "synthetic webhook testing is unavailable", webhookUnavailableErrorData())
	}
	res, err := tester.Test(ctx, id)
	if err != nil {
		return nil, err
	}
	res.ResultType = "complete"
	return &res, nil
}

func (s *APISubscriptionStore) Test(ctx context.Context, id string) (TestEventResult, error) {
	res, err := apievents.TestSubscription(ctx, s.client(), id)
	if isNotFound(err) {
		return TestEventResult{}, s.notFoundCause(ctx)
	}
	var deliveryFailed *apievents.TestDeliveryFailedError
	if errors.As(err, &deliveryFailed) {
		return TestEventResult{
			ResultType:     "complete",
			Delivered:      false,
			SubscriptionID: id,
			DeliveryStatus: "failing",
			Error:          deliveryFailed.Reason,
		}, nil
	}
	if cause, ok := unknownWriteOutcome(err); ok {
		recovery := fmt.Sprintf("Check events/subscriptions/list for subscription %q and the callback's received events before retrying; a retry sends a fresh synthetic event.", id)
		return TestEventResult{}, uncertainWriteError("events/test", cause, recovery)
	}
	if err != nil {
		return TestEventResult{}, err
	}
	return TestEventResult{
		ResultType:     "complete",
		Delivered:      res.Delivered,
		SubscriptionID: res.SubscriptionID,
		EventID:        res.EventID,
		DeliveryStatus: res.DeliveryStatus,
		Error:          utils.SanitizeUpstreamBody(res.Error),
	}, nil
}

func (s *MemorySubscriptionStore) Test(ctx context.Context, id string) (TestEventResult, error) {
	s.mu.Lock()
	record, ok := s.activeLocked(id)
	s.mu.Unlock()
	if !ok {
		return TestEventResult{}, NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		return TestEventResult{}, err
	}
	eventID := "evt_test_" + hex.EncodeToString(nonce)
	body, err := json.Marshal(map[string]any{
		"eventId":   eventID,
		"name":      record.EventName,
		"timestamp": s.now().UTC().Format(time.RFC3339Nano),
		"data": map[string]any{
			"synthetic":       true,
			"subscription_id": record.ID,
			"event_name":      record.EventName,
		},
	})
	if err != nil {
		return TestEventResult{}, err
	}
	_, err = s.postSigned(ctx, record, eventID, body)
	res := TestEventResult{
		ResultType:     "complete",
		Delivered:      err == nil,
		SubscriptionID: record.ID,
		EventID:        eventID,
		DeliveryStatus: s.recordDelivery(record, err),
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res, nil
}

// Unsubscribe removes an active webhook subscription by id or by (name, arguments, delivery.url).
func (m *Manager) Unsubscribe(ctx context.Context, params *UnsubscribeEventsParams) (*UnsubscribeEventsResult, error) {
	if m.cfg.ToolFilter.ReadOnly {
		return nil, WebhookReadOnlyError()
	}
	if params == nil {
		return nil, errMissingUnsubscribeTarget
	}
	if params.idNotString || strings.TrimSpace(params.ID) != "" {
		id, err := requiredSubscriptionID(params.ID, params.idNotString)
		if err != nil {
			return nil, err
		}
		if err := m.store.Delete(ctx, id); err != nil {
			return nil, err
		}
		return &UnsubscribeEventsResult{ResultType: "complete"}, nil
	}
	key, err := parseUnsubscribeKey(params)
	if err != nil {
		return nil, err
	}
	if err := m.deleteMatchingSubscriptions(ctx, key); err != nil {
		return nil, err
	}
	return &UnsubscribeEventsResult{ResultType: "complete"}, nil
}

// findMatchingSubscription returns the caller's subscription with this key, or
// false when the listing succeeded without a match. A failed listing is an error,
// never an empty match: it does not prove the subscription is absent.
func (m *Manager) findMatchingSubscription(ctx context.Context, callbackURL, eventName, canonicalArgs string) (SubscriptionRecord, bool, error) {
	subs, err := m.store.ListActive(ctx)
	if err != nil {
		return SubscriptionRecord{}, false, err
	}
	for _, sub := range subs {
		if webhookSubscriptionKeyMatch(sub, callbackURL, eventName, canonicalArgs) && m.subscriptionMatchesCaller(ctx, sub) {
			return sub, true, nil
		}
	}
	return SubscriptionRecord{}, false, nil
}

func (m *Manager) subscriptionMatchesCaller(ctx context.Context, sub SubscriptionRecord) bool {
	if sub.CallerOwner == "" && sub.AuthorizationContext == "" {
		return false
	}
	owner, err := m.cursorOwner(ctx)
	if err != nil {
		return false
	}
	if sub.CallerOwner != "" {
		return sub.CallerOwner == owner
	}
	subCtx, err := m.subscriptionContext(ctx, sub)
	if err != nil {
		return false
	}
	subOwner, err := m.cursorOwner(subCtx)
	if err != nil {
		return false
	}
	return subOwner == owner
}

func (m *Manager) subscriptionMatchesCallerForUnsubscribe(ctx context.Context, sub SubscriptionRecord) bool {
	if sub.CallerOwner == "" && sub.AuthorizationContext == "" {
		return true
	}
	return m.subscriptionMatchesCaller(ctx, sub)
}

type unsubscribeKey struct {
	name          string
	callbackURL   string
	canonicalArgs string
}

var (
	errMissingSubscriptionID    = &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing subscription id"}
	errMissingUnsubscribeTarget = &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing subscription id (or event name and delivery.url)"}
)

func requiredSubscriptionID(id string, idNotString bool) (string, error) {
	if idNotString {
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "id must be a string"}
	}
	if id = strings.TrimSpace(id); id == "" {
		return "", errMissingSubscriptionID
	}
	return id, nil
}

func parseUnsubscribeKey(params *UnsubscribeEventsParams) (unsubscribeKey, error) {
	if params.nameNotString {
		return unsubscribeKey{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "name must be a string"}
	}
	if params.invalidDelivery {
		return unsubscribeKey{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "delivery must be an object with a string url"}
	}
	name := strings.TrimSpace(params.Name)
	var deliveryMode, callbackURL string
	if params.Delivery != nil {
		deliveryMode = strings.TrimSpace(params.Delivery.Mode)
		callbackURL = strings.TrimSpace(params.Delivery.URL)
	}
	if name == "" && callbackURL == "" && deliveryMode == "" && len(bytes.TrimSpace(params.Arguments)) == 0 {
		return unsubscribeKey{}, errMissingUnsubscribeTarget
	}
	if name == "" {
		return unsubscribeKey{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing event name"}
	}
	if deliveryMode != "" && deliveryMode != DeliveryModeWebhook {
		return unsubscribeKey{}, NewEventsError(CodeUnsupported, fmt.Sprintf("delivery mode %q is not supported", deliveryMode), map[string]any{
			"feature":          "deliveryMode",
			"value":            deliveryMode,
			"fallbackDelivery": []string{DeliveryModePoll, DeliveryModePush},
			"hint":             "Webhook delivery requires write access and backend support; use poll or push delivery instead.",
		})
	}
	if callbackURL == "" {
		return unsubscribeKey{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing delivery.url"}
	}
	if err := validateHTTPSCallbackURL(callbackURL); err != nil {
		return unsubscribeKey{}, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
	}
	canonicalArgs, err := canonicalEventArgumentsObject(params.Arguments)
	if err != nil {
		return unsubscribeKey{}, err
	}
	return unsubscribeKey{
		name:          name,
		callbackURL:   callbackURL,
		canonicalArgs: canonicalArgs,
	}, nil
}

// canonicalEventArgumentsObject returns the canonical form subscribe keys on,
// rejecting anything but an object, null or absent arguments.
func canonicalEventArgumentsObject(raw json.RawMessage) (string, error) {
	errNotObject := &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "arguments must be a JSON object"}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] != '{' && !bytes.Equal(trimmed, []byte("null")) {
		return "", errNotObject
	}
	canonical, err := canonicalizeArguments(trimmed)
	if err != nil {
		return "", errNotObject
	}
	return canonical, nil
}

func (m *Manager) deleteMatchingSubscriptions(ctx context.Context, key unsubscribeKey) error {
	active, err := m.store.ListActive(ctx)
	if err != nil {
		return err
	}
	var matchedIDs []string
	for _, sub := range active {
		if !webhookSubscriptionKeyMatch(sub, key.callbackURL, key.name, key.canonicalArgs) {
			continue
		}
		if !m.subscriptionMatchesCallerForUnsubscribe(ctx, sub) {
			continue
		}
		matchedIDs = append(matchedIDs, sub.ID)
	}
	if len(matchedIDs) == 0 {
		return NewEventsError(CodeNotFound, "subscription not found", map[string]string{"kind": "subscription"})
	}
	var deleted int
	var lastNotFound error
	for _, id := range matchedIDs {
		if err := m.store.Delete(ctx, id); err != nil {
			var rpcErr *jsonrpc.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == CodeNotFound {
				lastNotFound = err
				continue
			}
			return err
		}
		deleted++
	}
	if deleted == 0 && lastNotFound != nil {
		return lastNotFound
	}
	return nil
}

// DispatchWebhooksOnce polls active webhook subscriptions and delivers pending occurrences.
func (m *Manager) DispatchWebhooksOnce(ctx context.Context) error {
	_, err := m.dispatchWebhooksPass(ctx)
	return err
}

func (m *Manager) dispatchWebhooksPass(ctx context.Context) (int, error) {
	subs, err := m.store.ListActive(ctx)
	if err != nil {
		return 0, err
	}
	var dispatchErr error
	for _, sub := range subs {
		if ctx.Err() != nil {
			return len(subs), ctx.Err()
		}
		if sub.Status == "paused" || sub.EventName == EventInvestigationCompleted {
			continue
		}
		if !sub.NextRetryAt.IsZero() && sub.NextRetryAt.After(m.now()) {
			continue
		}
		// The Last9 API delivers change events itself and stores no
		// authorization_context for them, so they are not this dispatcher's to
		// poll; skipping them silently keeps the WARN below for real refusals.
		if sub.EventName == EventChangeEventRecorded && strings.TrimSpace(sub.AuthorizationContext) == "" {
			continue
		}
		dispatchCtx, err := m.subscriptionContext(ctx, sub)
		if err != nil {
			// A refused subscription is its owner's problem, not a dispatcher
			// failure: one WARN line per subscription keeps it searchable by ID.
			slog.WarnContext(ctx, "skipped webhook subscription", "subscription_id", sub.ID, "reason", err.Error())
			continue
		}
		cursor := sub.Cursor
		polled, err := m.Poll(dispatchCtx, &PollEventsParams{
			Name:      sub.EventName,
			Arguments: sub.Arguments,
			Cursor:    &cursor,
		})
		if err != nil {
			dispatchErr = errors.Join(dispatchErr, err)
			continue
		}
		nextCursor := cursor
		if polled.Cursor != nil {
			nextCursor = *polled.Cursor
		}
		delivered := true
		for _, occurrence := range polled.Events {
			if occurrence.Cursor == nil {
				dispatchErr = errors.Join(dispatchErr, errors.New("event occurrence is missing its continuation cursor"))
				delivered = false
				break
			}
			if err := m.store.Deliver(dispatchCtx, sub, occurrence, *occurrence.Cursor); err != nil {
				dispatchErr = errors.Join(dispatchErr, err)
				delivered = false
				break
			}
		}
		if delivered {
			durable, err := m.durableCursor(nextCursor, sub.EventName)
			if err != nil {
				dispatchErr = errors.Join(dispatchErr, err)
				continue
			}
			if err := m.store.CommitCursor(dispatchCtx, sub, durable); err != nil {
				dispatchErr = errors.Join(dispatchErr, err)
			}
		}
	}
	return len(subs), dispatchErr
}

func (m *Manager) durableCursor(raw, eventName string) (string, error) {
	state, _, err := m.decodeCursor(raw, eventName, m.now())
	if err != nil {
		return "", err
	}
	return encodeCursor(state, m.cursorKey)
}

const maxSinceLookback = time.Hour

func parseBoundedSince(raw string, now time.Time) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, NewEventsError(CodeInvalidParams, "since must be a valid RFC3339 timestamp")
	}
	parsed = parsed.UTC()
	if parsed.After(now) {
		return time.Time{}, NewEventsError(CodeInvalidParams, "since cannot be in the future")
	}
	if parsed.Before(now.Add(-maxSinceLookback)) {
		return time.Time{}, NewEventsError(CodeInvalidParams, "since cannot be older than 1 hour")
	}
	return parsed, nil
}

// The callback URL is authenticated with the token because others in the
// organization can read a sealed token and store it with their own callback.
// Without a caller token, an empty one is sealed to prove this server subscribed.
func (m *Manager) authorizationContext(ctx context.Context, callbackURL string) (string, error) {
	token, _ := auth.RequestTokenFromContext(ctx)
	block, err := aes.NewCipher(m.webhookKey)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(token), []byte(callbackURL))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

func (m *Manager) subscriptionContext(ctx context.Context, sub SubscriptionRecord) (context.Context, error) {
	if sub.AuthorizationContext == "" {
		return nil, fmt.Errorf("subscription has no authorization context")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(sub.AuthorizationContext)
	if err != nil {
		return nil, fmt.Errorf("invalid subscription authorization context")
	}
	block, err := aes.NewCipher(m.webhookKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(sealed) < gcm.NonceSize() {
		return nil, fmt.Errorf("invalid subscription authorization context")
	}
	token, err := gcm.Open(nil, sealed[:gcm.NonceSize()], sealed[gcm.NonceSize():], []byte(sub.CallbackURL))
	if err != nil {
		return nil, fmt.Errorf("invalid subscription authorization context")
	}
	if len(token) == 0 {
		return ctx, nil
	}
	withIdentity := auth.WithCallerIdentity(ctx, string(token))
	return auth.WithRequestToken(withIdentity, string(token)), nil
}

// SignStandardWebhook returns the Standard Webhooks v1 HMAC-SHA256 signature header.
func SignStandardWebhook(secret, messageID, timestamp string, body []byte) (string, error) {
	key, err := decodeStandardWebhookSecret(secret)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(messageID))
	mac.Write([]byte("."))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}

func decodeStandardWebhookSecret(secret string) ([]byte, error) {
	trimmed := strings.TrimSpace(secret)
	if trimmed == "" {
		return nil, fmt.Errorf("webhook secret is required")
	}
	if !strings.HasPrefix(trimmed, "whsec_") {
		return nil, fmt.Errorf("webhook secret must use the whsec_ prefix")
	}
	encoded := strings.TrimPrefix(trimmed, "whsec_")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		decoded, err = base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("invalid base64 standard webhook secret")
		}
	}
	if len(decoded) == 0 {
		return nil, fmt.Errorf("webhook secret must not be empty")
	}
	return decoded, nil
}

func validateStandardWebhookSecret(secret string) ([]byte, error) {
	decoded, err := decodeStandardWebhookSecret(secret)
	if err != nil {
		return nil, err
	}
	if len(decoded) < 24 || len(decoded) > 64 {
		return nil, fmt.Errorf("webhook secret must decode to 24 to 64 bytes")
	}
	return decoded, nil
}

func canonicalizeArguments(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	// UseNumber keeps integers beyond 2^53 exact, so distinct arguments never share a key.
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return "", fmt.Errorf("invalid arguments JSON: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("invalid arguments JSON: trailing data after value")
	}
	encoded, err := json.Marshal(parsed)
	if err != nil {
		return "", fmt.Errorf("invalid arguments JSON: %w", err)
	}
	return string(encoded), nil
}

func deriveSubscriptionID(callerOwner, callbackURL, eventName, canonicalArgs string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(callerOwner))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(callbackURL)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(strings.TrimSpace(eventName)))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(canonicalArgs))
	sum := h.Sum(nil)
	return "sub_" + hex.EncodeToString(sum[:8])
}

func webhookSubscriptionKeyMatch(record SubscriptionRecord, callbackURL, eventName, canonicalArgs string) bool {
	if strings.TrimSpace(record.CallbackURL) != strings.TrimSpace(callbackURL) {
		return false
	}
	if strings.TrimSpace(record.EventName) != strings.TrimSpace(eventName) {
		return false
	}
	recArgs, err := canonicalizeArguments(record.Arguments)
	if err != nil {
		return false
	}
	return recArgs == canonicalArgs
}

func randomWebhookMessageID(prefix string) (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(buf), nil
}

func classifyWebhookError(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "timeout"
	case strings.Contains(msg, "connection refused"):
		return "connection_refused"
	case strings.Contains(msg, "tls") || strings.Contains(msg, "x509"):
		return "tls_error"
	case strings.Contains(msg, "status 4"):
		return "http_4xx"
	default:
		return "http_5xx"
	}
}

func classifyWebhookErrorString(raw string) string {
	msg := strings.ToLower(strings.TrimSpace(raw))
	switch msg {
	case "connection_refused", "timeout", "tls_error", "http_4xx", "http_5xx", "challenge_failed":
		return msg
	}
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "timeout"
	case strings.Contains(msg, "connection refused"):
		return "connection_refused"
	case strings.Contains(msg, "tls") || strings.Contains(msg, "x509"):
		return "tls_error"
	case strings.Contains(msg, "status 4"):
		return "http_4xx"
	default:
		return "http_5xx"
	}
}

func buildDeliveryStatus(rec SubscriptionRecord) *DeliveryStatus {
	status := &DeliveryStatus{
		Active:      rec.DeliveryStatus != "paused" && rec.DeliveryStatus != "suspended",
		FailedSince: rec.FailedSince,
	}
	if rec.LastDeliveredAt != "" {
		ts := rec.LastDeliveredAt
		status.LastDeliveryAt = &ts
	}
	if rec.LastError != "" {
		lastErr := classifyWebhookErrorString(rec.LastError)
		status.LastError = &lastErr
	} else if rec.DeliveryStatus == "failing" {
		lastErr := "http_5xx"
		status.LastError = &lastErr
	}
	return status
}

func validateHTTPSCallbackURL(raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		// Parse errors quote the URL, or parts of it, and a callback URL can
		// carry tokens.
		return errors.New("invalid delivery url: it could not be parsed")
	}
	if !strings.EqualFold(parsed.Scheme, "https") || parsed.Hostname() == "" || parsed.User != nil {
		return fmt.Errorf("delivery.url must be a valid https URL without credentials")
	}
	return nil
}

func newLocalWebhookClient() *http.Client {
	baseTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		baseTransport = &http.Transport{}
	}
	transport := baseTransport.Clone()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil || len(ips) == 0 {
			return nil, fmt.Errorf("failed to resolve webhook host")
		}
		for _, ip := range ips {
			v4 := ip.To4()
			isCGNAT := v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 0x40
			if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || isCGNAT {
				return nil, fmt.Errorf("webhook destination resolved to non-public address")
			}
		}
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
	}
	return &http.Client{
		Transport: transport,
		Timeout:   webhookHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
