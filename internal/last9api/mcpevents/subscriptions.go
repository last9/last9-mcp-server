package mcpevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"last9-mcp/internal/last9api"
	"last9-mcp/internal/utils"
)

const (
	pathEventSubscriptions = "/mcp_event_subscriptions"
	maxResponseBytes       = 1 << 20
)

// ErrCallbackReplaced is the API's 409 refusal of a delivery whose callback_url
// no longer matches the subscription, so events read for one callback never
// reach another.
var ErrCallbackReplaced = errors.New("deliver event occurrence: refused because the subscription's callback URL was replaced after its events were read; nothing was delivered")

// TestDeliveryFailedError reports a webhook delivery failure returned by the
// test endpoint as HTTP 502 with its JSON error body, distinct from a gateway 502.
type TestDeliveryFailedError struct {
	Reason string
}

func (e *TestDeliveryFailedError) Error() string { return e.Reason }

func parseTestDeliveryFailure(body []byte) (string, bool) {
	var payload struct {
		Status int    `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", false
	}
	if payload.Status != 0 && payload.Status != http.StatusBadGateway {
		return "", false
	}
	msg := strings.TrimSpace(payload.Error)
	if !strings.HasPrefix(strings.ToLower(msg), "webhook test delivery failed") {
		return "", false
	}
	return utils.SanitizeUpstreamBody(msg), true
}

// CreateSubscriptionInput holds parameters for creating or refreshing a webhook subscription.
type CreateSubscriptionInput struct {
	ID                   string          `json:"id,omitempty"`
	EventName            string          `json:"event_name"`
	Arguments            json.RawMessage `json:"arguments,omitempty"`
	CallbackURL          string          `json:"callback_url"`
	Secret               string          `json:"secret,omitempty"`
	Cursor               string          `json:"cursor,omitempty"`
	TTLMs                int64           `json:"ttl_ms,omitempty"`
	AuthorizationContext string          `json:"authorization_context,omitempty"`
}

// Subscription represents one persisted webhook subscription.
type Subscription struct {
	ID                   string          `json:"id"`
	EventName            string          `json:"event_name"`
	Arguments            json.RawMessage `json:"arguments"`
	CallbackURL          string          `json:"callback_url"`
	Cursor               string          `json:"cursor,omitempty"`
	Status               string          `json:"status"`
	DeliveryStatus       string          `json:"delivery_status"`
	RefreshBefore        string          `json:"refresh_before"`
	ExpiresAt            string          `json:"expires_at"`
	LastDeliveredAt      string          `json:"last_delivered_at,omitempty"`
	NextRetryAt          string          `json:"next_retry_at,omitempty"`
	LastError            string          `json:"last_error,omitempty"`
	FailureCount         int             `json:"failure_count"`
	AuthorizationContext string          `json:"authorization_context,omitempty"`
}

// ListSubscriptionsResponse wraps the subscriptions collection.
type ListSubscriptionsResponse struct {
	Subscriptions []Subscription `json:"subscriptions"`
}

// DeliverEventInput triggers signed webhook delivery for one event occurrence.
type DeliverEventInput struct {
	SubscriptionID string          `json:"-"`
	CallbackURL    string          `json:"callback_url"`
	EventID        string          `json:"event_id"`
	Payload        json.RawMessage `json:"payload"`
	Cursor         string          `json:"cursor,omitempty"`
}

// DeliverEventResponse summarizes webhook delivery status.
type DeliverEventResponse struct {
	Delivered      bool   `json:"delivered"`
	SubscriptionID string `json:"subscription_id"`
	EventID        string `json:"event_id"`
	Cursor         string `json:"cursor,omitempty"`
	DeliveryStatus string `json:"delivery_status"`
	Error          string `json:"error,omitempty"`
}

// CreateSubscription calls POST /mcp_event_subscriptions.
func CreateSubscription(ctx context.Context, client *last9api.Client, in CreateSubscriptionInput) (Subscription, error) {
	var out Subscription
	err := client.Do(ctx, "create event subscription",
		last9api.Request{Method: http.MethodPost, Path: pathEventSubscriptions, Body: in},
		&out,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxResponseBytes),
		last9api.WithErrorHandler(func(status int, body []byte) error {
			if status != http.StatusBadGateway {
				return nil
			}
			if reason, ok := parseTestDeliveryFailure(body); ok {
				return &TestDeliveryFailedError{Reason: reason}
			}
			return nil
		}),
	)
	if err != nil {
		return Subscription{}, err
	}
	return out, nil
}

// ListSubscriptions calls GET /mcp_event_subscriptions.
func ListSubscriptions(ctx context.Context, client *last9api.Client) ([]Subscription, error) {
	var out ListSubscriptionsResponse
	err := client.Do(ctx, "list event subscriptions",
		last9api.Request{Method: http.MethodGet, Path: pathEventSubscriptions},
		&out,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxResponseBytes),
		last9api.WithErrorHandler(func(status int, body []byte) error {
			if status != http.StatusBadGateway {
				return nil
			}
			if reason, ok := parseTestDeliveryFailure(body); ok {
				return &TestDeliveryFailedError{Reason: reason}
			}
			return nil
		}),
	)
	if err != nil {
		return nil, err
	}
	if out.Subscriptions == nil {
		return []Subscription{}, nil
	}
	return out.Subscriptions, nil
}

// GetSubscription calls GET /mcp_event_subscriptions/{id}.
func GetSubscription(ctx context.Context, client *last9api.Client, subscriptionID string) (Subscription, error) {
	var out Subscription
	err := client.Do(ctx, "get event subscription",
		last9api.Request{Method: http.MethodGet, Path: fmt.Sprintf("%s/%s", pathEventSubscriptions, url.PathEscape(subscriptionID))},
		&out,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxResponseBytes),
		last9api.WithErrorHandler(func(status int, body []byte) error {
			if status != http.StatusBadGateway {
				return nil
			}
			if reason, ok := parseTestDeliveryFailure(body); ok {
				return &TestDeliveryFailedError{Reason: reason}
			}
			return nil
		}),
	)
	if err != nil {
		return Subscription{}, err
	}
	return out, nil
}

// DeleteSubscription calls DELETE /mcp_event_subscriptions/{id}.
func DeleteSubscription(ctx context.Context, client *last9api.Client, subscriptionID string) error {
	return client.Do(ctx, "delete event subscription",
		last9api.Request{Method: http.MethodDelete, Path: fmt.Sprintf("%s/%s", pathEventSubscriptions, url.PathEscape(subscriptionID))},
		nil,
	)
}

// DeliverEvent calls POST /mcp_event_subscriptions/{id}/deliver.
func DeliverEvent(ctx context.Context, client *last9api.Client, in DeliverEventInput) (DeliverEventResponse, error) {
	var out DeliverEventResponse
	err := client.Do(ctx, "deliver event occurrence",
		last9api.Request{
			Method: http.MethodPost,
			Path:   fmt.Sprintf("%s/%s/deliver", pathEventSubscriptions, url.PathEscape(in.SubscriptionID)),
			Body:   in,
		},
		&out,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxResponseBytes),
		last9api.WithErrorHandler(func(status int, _ []byte) error {
			if status == http.StatusConflict {
				return ErrCallbackReplaced
			}
			return nil
		}),
	)
	if err != nil {
		return DeliverEventResponse{}, err
	}
	return out, nil
}

// TestSubscription calls POST /mcp_event_subscriptions/{id}/test.
func TestSubscription(ctx context.Context, client *last9api.Client, subscriptionID string) (DeliverEventResponse, error) {
	var out DeliverEventResponse
	err := client.Do(ctx, "test event subscription",
		last9api.Request{
			Method: http.MethodPost,
			Path:   fmt.Sprintf("%s/%s/test", pathEventSubscriptions, url.PathEscape(subscriptionID)),
		},
		&out,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxResponseBytes),
		last9api.WithErrorHandler(func(status int, body []byte) error {
			if status != http.StatusBadGateway {
				return nil
			}
			if reason, ok := parseTestDeliveryFailure(body); ok {
				return &TestDeliveryFailedError{Reason: reason}
			}
			return nil
		}),
	)
	if err != nil {
		return DeliverEventResponse{}, err
	}
	return out, nil
}
