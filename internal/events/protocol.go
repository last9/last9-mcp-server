package events

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// ExtensionID is the SEP-3415 MCP extension capability identifier.
	ExtensionID = "io.modelcontextprotocol/events"
	// SubscriptionIDMetaKey carries the subscription identifier in stream notification _meta.
	SubscriptionIDMetaKey = "io.modelcontextprotocol/subscriptionId"
	// EventNameHeader validates the target event name on HTTP requests when sent.
	EventNameHeader = "Mcp-Name"

	// DeliveryModePoll delivers event batches via events/poll.
	DeliveryModePoll = "poll"
	// DeliveryModePush streams events over an open connection via events/stream.
	DeliveryModePush = "push"
	// DeliveryModeWebhook POSTs signed payloads via events/subscribe.
	DeliveryModeWebhook = "webhook"

	// CodeHeaderMismatch indicates the Mcp-Name header did not match params.name.
	CodeHeaderMismatch int64 = -32020
	// CodeEventNotFound indicates the requested event type is unknown or disabled.
	CodeEventNotFound int64 = -32021
	// CodeCursorExpired indicates a cursor is malformed, wrong-event, or older than retention.
	CodeCursorExpired int64 = -32022
	// CodeDeliveryModeNotSupported indicates a requested delivery mode is unsupported.
	CodeDeliveryModeNotSupported int64 = -32023
	// CodeSubscriptionNotFound indicates an unknown or expired subscription id.
	CodeSubscriptionNotFound int64 = -32024
)

// NewEventsError builds a JSON-RPC error with an extension-specific code.
func NewEventsError(code int64, message string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: code, Message: message}
}

// EventDescriptor describes one server-advertised event type.
type EventDescriptor struct {
	Name          string         `json:"name"`
	Description   string         `json:"description,omitempty"`
	Delivery      []string       `json:"delivery"`
	InputSchema   map[string]any `json:"inputSchema"`
	PayloadSchema map[string]any `json:"payloadSchema"`
	Meta          map[string]any `json:"_meta,omitempty"`
	RequiredTool  string         `json:"-"`
}

// EventOccurrence represents one delivered event occurrence.
type EventOccurrence struct {
	EventID   string         `json:"eventId"`
	Name      string         `json:"name"`
	Timestamp string         `json:"timestamp"`
	Data      map[string]any `json:"data"`
	Cursor    *string        `json:"cursor,omitempty"`
	Meta      map[string]any `json:"_meta,omitempty"`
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
}

// PollEventsResult is the response payload for events/poll.
type PollEventsResult struct {
	mcp.ResultBase
	ResultType string            `json:"resultType"`
	Events     []EventOccurrence `json:"events"`
	Cursor     *string           `json:"cursor"`
	Truncated  bool              `json:"truncated,omitempty"`
	HasMore    bool              `json:"hasMore,omitempty"`
	NextPollMs int64             `json:"nextPollMs,omitempty"`
}

// StreamEventsParams are the parameters for events/stream.
type StreamEventsParams struct {
	mcp.ParamsBase
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	Cursor      *string         `json:"cursor,omitempty"`
	HeartbeatMs int64           `json:"heartbeatMs,omitempty"`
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
	MaxAgeMs  int64           `json:"maxAgeMs,omitempty"`
	TTLMs     int64           `json:"ttlMs,omitempty"`
}

// SubscribeEventsResult is the response payload for events/subscribe.
type SubscribeEventsResult struct {
	mcp.ResultBase
	ResultType     string  `json:"resultType"`
	ID             string  `json:"id"`
	RefreshBefore  string  `json:"refreshBefore"`
	Cursor         *string `json:"cursor,omitempty"`
	Truncated      bool    `json:"truncated,omitempty"`
	DeliveryStatus string  `json:"deliveryStatus,omitempty"`
}

// UnsubscribeEventsParams are the parameters for events/unsubscribe.
type UnsubscribeEventsParams struct {
	mcp.ParamsBase
	ID string `json:"id"`
}

// UnsubscribeEventsResult is the response payload for events/unsubscribe.
type UnsubscribeEventsResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

// ActiveNotificationParams is sent as notifications/events/active when a stream starts.
type ActiveNotificationParams struct {
	Meta map[string]any `json:"_meta,omitempty"`
}

// HeartbeatNotificationParams is sent as notifications/events/heartbeat during quiet intervals.
type HeartbeatNotificationParams struct {
	Cursor *string        `json:"cursor,omitempty"`
	Meta   map[string]any `json:"_meta,omitempty"`
}

// ErrorNotificationParams is sent as notifications/events/error on transient upstream failures.
type ErrorNotificationParams struct {
	Code    int64          `json:"code"`
	Message string         `json:"message"`
	Meta    map[string]any `json:"_meta,omitempty"`
}
