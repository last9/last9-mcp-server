package events

import (
	"bytes"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ExtensionID is the SEP-3415 MCP extension capability identifier.
	ExtensionID = "io.modelcontextprotocol/events"
	// SubscriptionIDMetaKey carries the subscription identifier in stream notification _meta.
	SubscriptionIDMetaKey = "io.modelcontextprotocol/subscriptionId"
	// EventNameHeader carries params.name on Streamable HTTP events/poll, events/stream,
	// events/subscribe and events/unsubscribe requests; it is required there.
	EventNameHeader = "Mcp-Name"

	// DeliveryModePoll delivers event batches via events/poll.
	DeliveryModePoll = "poll"
	// DeliveryModePush streams events over an open connection via events/stream.
	DeliveryModePush = "push"
	// DeliveryModeWebhook POSTs signed payloads via events/subscribe.
	DeliveryModeWebhook = "webhook"

	// CodeInvalidParams indicates malformed inputs, cursors, URLs, secrets, or headers.
	CodeInvalidParams int64 = -32602
	// CodeHeaderMismatch indicates a missing or mismatched Streamable HTTP routing header (e.g. Mcp-Name).
	CodeHeaderMismatch int64 = -32020
	// CodeUnauthorized is the user-token middleware's code for a missing, invalid or expired caller token.
	CodeUnauthorized int64 = -32001
	// CodeNotFound indicates an unknown event type or missing subscription.
	CodeNotFound int64 = -32023
	// CodeForbidden indicates the principal is not authorized for the event or arguments.
	CodeForbidden int64 = -32024
	// CodeResourceExhausted indicates a server subscription or rate limit was reached.
	CodeResourceExhausted int64 = -32025
	// CodeUnsupported indicates a valid request asks for an unsupported option or delivery mode.
	CodeUnsupported int64 = -32026
	// CodeCallbackEndpointError indicates webhook endpoint verification failed or was unreachable.
	CodeCallbackEndpointError int64 = -32027
)

// NewEventsError builds a JSON-RPC error with an extension-specific code and optional data.
func NewEventsError(code int64, message string, data ...any) *jsonrpc.Error {
	rpcErr := &jsonrpc.Error{Code: code, Message: message}
	if len(data) > 0 && data[0] != nil {
		if encoded, err := json.Marshal(data[0]); err == nil {
			rpcErr.Data = encoded
		}
	}
	return rpcErr
}

// EventDescriptor describes one server-advertised event type.
type EventDescriptor struct {
	Name            string         `json:"name"`
	Description     string         `json:"description,omitempty"`
	Delivery        []string       `json:"delivery"`
	InputSchema     map[string]any `json:"inputSchema"`
	PayloadSchema   map[string]any `json:"payloadSchema"`
	Meta            map[string]any `json:"_meta,omitempty"`
	RequiredTool    string         `json:"-"`
	DiscoveryTools  []string       `json:"-"`
	InvestigateWith []string       `json:"-"`
}

// EventOccurrence represents one delivered event occurrence.
type EventOccurrence struct {
	EventID      string         `json:"eventId"`
	Name         string         `json:"name"`
	Timestamp    string         `json:"timestamp"`
	Data         map[string]any `json:"data"`
	Cursor       *string        `json:"cursor,omitempty"`
	Meta         map[string]any `json:"_meta,omitempty"`
	continuation *cursorState
}

// ListEventsParams are the parameters for events/list.
type ListEventsParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

// ListEventsResult is the response payload for events/list.
type ListEventsResult struct {
	mcp.ResultBase
	ResultType string            `json:"resultType"`
	Events     []EventDescriptor `json:"events"`
	NextCursor *string           `json:"nextCursor,omitempty"`
}

// PollEventsParams are the parameters for events/poll.
type PollEventsParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Cursor    *string         `json:"cursor,omitempty"`
	MaxEvents int             `json:"maxEvents,omitempty"`
	MaxAgeMs  int64           `json:"maxAgeMs,omitempty"`
	Since     string          `json:"since,omitempty"`
}

// PollEventsResult is the response payload for events/poll.
type PollEventsResult struct {
	mcp.ResultBase
	ResultType     string            `json:"resultType"`
	Events         []EventOccurrence `json:"events"`
	Cursor         *string           `json:"cursor"`
	Truncated      bool              `json:"truncated,omitempty"`
	HasMore        bool              `json:"hasMore,omitempty"`
	NextPollMs     int64             `json:"nextPollMs,omitempty"`
	Meta           map[string]any    `json:"_meta,omitempty"`
	acceptedCursor *string
}

// StreamEventsParams are the parameters for events/stream.
type StreamEventsParams struct {
	mcp.ParamsBase
	Name           string          `json:"name"`
	Arguments      json.RawMessage `json:"arguments,omitempty"`
	Cursor         *string         `json:"cursor,omitempty"`
	HeartbeatMs    int64           `json:"heartbeatMs,omitempty"`
	MaxAgeMs       int64           `json:"maxAgeMs,omitempty"`
	SubscriptionID any             `json:"-"`
}

// StreamEventsResult is the terminal response payload for events/stream.
type StreamEventsResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// DeliveryConfig specifies webhook delivery settings for events/subscribe.
type DeliveryConfig struct {
	Mode   string `json:"mode"`
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

// SubscribeEventsParams are the parameters for events/subscribe.
type SubscribeEventsParams struct {
	mcp.ParamsBase
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Delivery  DeliveryConfig  `json:"delivery"`
	Cursor    *string         `json:"cursor,omitempty"`
	Since     string          `json:"since,omitempty"`
	MaxAgeMs  int64           `json:"maxAgeMs,omitempty"`
	TTLMs     int64           `json:"ttlMs,omitempty"`
}

// DeliveryStatus reports the health of webhook delivery on events/subscribe responses.
type DeliveryStatus struct {
	Active         bool    `json:"active"`
	LastDeliveryAt *string `json:"lastDeliveryAt,omitempty"`
	LastError      *string `json:"lastError"`
	FailedSince    string  `json:"failedSince,omitempty"`
	Throttled      bool    `json:"throttled,omitempty"`
	RetryAfterMs   int64   `json:"retryAfterMs,omitempty"`
}

// SubscribeEventsResult is the response payload for events/subscribe.
type SubscribeEventsResult struct {
	mcp.ResultBase
	ResultType          string          `json:"resultType"`
	ID                  string          `json:"id"`
	RefreshBefore       string          `json:"refreshBefore"`
	Cursor              *string         `json:"cursor,omitempty"`
	Truncated           bool            `json:"truncated,omitempty"`
	DeliveryStatus      *DeliveryStatus `json:"deliveryStatus,omitempty"`
	EffectiveTTLMs      int64           `json:"effectiveTtlMs,omitempty"`
	CappedByTokenExpiry bool            `json:"cappedByTokenExpiry,omitempty"`
}

// UnsubscribeDeliveryConfig identifies the webhook endpoint in a keyed events/unsubscribe call.
type UnsubscribeDeliveryConfig struct {
	Mode string `json:"mode,omitempty"`
	URL  string `json:"url"`
}

// UnsubscribeEventsParams are the parameters for events/unsubscribe.
type UnsubscribeEventsParams struct {
	mcp.ParamsBase
	ID              string                     `json:"id,omitempty"`
	Name            string                     `json:"name,omitempty"`
	Arguments       json.RawMessage            `json:"arguments,omitempty"`
	Delivery        *UnsubscribeDeliveryConfig `json:"delivery,omitempty"`
	idNotString     bool
	nameNotString   bool
	invalidDelivery bool
}

func (p *UnsubscribeEventsParams) UnmarshalJSON(data []byte) error {
	var wire unsubscribeWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	id, idNotString := decodeOptionalString(wire.ID)
	name, nameNotString := decodeOptionalString(wire.Name)
	delivery, invalidDelivery := decodeUnsubscribeDelivery(wire.Delivery)
	*p = UnsubscribeEventsParams{
		ParamsBase:      wire.ParamsBase,
		ID:              id,
		Name:            name,
		Arguments:       wire.Arguments,
		Delivery:        delivery,
		idNotString:     idNotString,
		nameNotString:   nameNotString,
		invalidDelivery: invalidDelivery,
	}
	return nil
}

// subscriptionIDWire keeps id raw so a non-string id reaches the handler: the
// SDK's own decode error echoes the raw params, _meta included, to the caller.
type subscriptionIDWire struct {
	mcp.ParamsBase
	ID json.RawMessage `json:"id"`
}

type unsubscribeWire struct {
	mcp.ParamsBase
	ID        json.RawMessage `json:"id"`
	Name      json.RawMessage `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Delivery  json.RawMessage `json:"delivery"`
}

// decodeOptionalString decodes a JSON string or null without failing on other types.
func decodeOptionalString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", false
	}
	var value *string
	if json.Unmarshal(trimmed, &value) != nil {
		return "", true
	}
	if value == nil {
		return "", false
	}
	return *value, false
}

func decodeUnsubscribeDelivery(raw json.RawMessage) (*UnsubscribeDeliveryConfig, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, false
	}
	var wire struct {
		Mode json.RawMessage `json:"mode"`
		URL  json.RawMessage `json:"url"`
	}
	if json.Unmarshal(trimmed, &wire) != nil {
		return nil, true
	}
	mode, modeNotString := decodeOptionalString(wire.Mode)
	url, urlNotString := decodeOptionalString(wire.URL)
	if modeNotString || urlNotString {
		return nil, true
	}
	return &UnsubscribeDeliveryConfig{Mode: mode, URL: url}, false
}

// decodeSubscriptionIDParams returns _meta, the id, and whether id was a JSON
// value other than a string or null.
func decodeSubscriptionIDParams(data []byte) (mcp.ParamsBase, string, bool, error) {
	var wire subscriptionIDWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return mcp.ParamsBase{}, "", false, err
	}
	id, idNotString := decodeOptionalString(wire.ID)
	return wire.ParamsBase, id, idNotString, nil
}

// UnsubscribeEventsResult is the response payload for events/unsubscribe.
type UnsubscribeEventsResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// ListSubscriptionsParams are the parameters for events/subscriptions/list.
type ListSubscriptionsParams struct {
	mcp.ParamsBase
}

// SubscriptionSummary exposes non-secret webhook subscription metadata to callers.
type SubscriptionSummary struct {
	ID              string          `json:"id"`
	EventName       string          `json:"eventName"`
	Arguments       json.RawMessage `json:"arguments,omitempty"`
	CallbackURL     string          `json:"callbackUrl"`
	Cursor          string          `json:"cursor,omitempty"`
	Status          string          `json:"status,omitempty"`
	DeliveryStatus  string          `json:"deliveryStatus,omitempty"`
	RefreshBefore   string          `json:"refreshBefore,omitempty"`
	ExpiresAt       string          `json:"expiresAt,omitempty"`
	LastDeliveredAt string          `json:"lastDeliveredAt,omitempty"`
	LastError       string          `json:"lastError,omitempty"`
	FailureCount    int             `json:"failureCount,omitempty"`
}

// ListSubscriptionsResult is the response payload for events/subscriptions/list.
type ListSubscriptionsResult struct {
	mcp.ResultBase
	ResultType    string                `json:"resultType"`
	Subscriptions []SubscriptionSummary `json:"subscriptions"`
}

// TestEventParams are the parameters for events/test.
type TestEventParams struct {
	mcp.ParamsBase
	ID          string `json:"id"`
	idNotString bool
}

func (p *TestEventParams) UnmarshalJSON(data []byte) error {
	var err error
	p.ParamsBase, p.ID, p.idNotString, err = decodeSubscriptionIDParams(data)
	return err
}

// TestEventResult is the response payload for events/test.
type TestEventResult struct {
	mcp.ResultBase
	ResultType     string `json:"resultType"`
	Delivered      bool   `json:"delivered"`
	SubscriptionID string `json:"subscriptionId"`
	EventID        string `json:"eventId"`
	DeliveryStatus string `json:"deliveryStatus,omitempty"`
	Error          string `json:"error,omitempty"`
}

// ActiveNotificationParams is sent as notifications/events/active when a stream starts.
type ActiveNotificationParams struct {
	Cursor      *string        `json:"cursor"`
	Truncated   bool           `json:"truncated"`
	HeartbeatMs int64          `json:"heartbeatMs"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// HeartbeatNotificationParams is sent as notifications/events/heartbeat during quiet intervals.
type HeartbeatNotificationParams struct {
	Cursor *string        `json:"cursor,omitempty"`
	Meta   map[string]any `json:"_meta,omitempty"`
}

// ErrorNotificationDetail carries the JSON-RPC error object inside notifications/events/error.
type ErrorNotificationDetail struct {
	Code    int64           `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// ErrorNotificationParams is sent as notifications/events/error on transient upstream failures.
type ErrorNotificationParams struct {
	Error ErrorNotificationDetail `json:"error"`
	Meta  map[string]any          `json:"_meta,omitempty"`
}

// TerminatedNotificationParams is sent as notifications/events/terminated when the server ends a stream.
type TerminatedNotificationParams struct {
	Error ErrorNotificationDetail `json:"error"`
	Meta  map[string]any          `json:"_meta,omitempty"`
}
