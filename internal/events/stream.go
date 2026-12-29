package events

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// NotifyActive is emitted once when an events/stream subscription becomes live.
	NotifyActive = "notifications/events/active"
	// NotifyEvent is emitted for each event occurrence on an events/stream subscription.
	NotifyEvent = "notifications/events/event"
	// NotifyHeartbeat is emitted during quiet intervals with the latest cursor.
	NotifyHeartbeat = "notifications/events/heartbeat"
	// NotifyError is emitted when an upstream poll fails transiently on a stream.
	NotifyError = "notifications/events/error"
	// NotifyTerminated is emitted when an events/stream subscription ends.
	NotifyTerminated = "notifications/events/terminated"
)

// NotificationSender delivers JSON-RPC notifications for an active stream.
type NotificationSender interface {
	SendNotification(ctx context.Context, method string, params any) error
}

// RunStream executes an events/stream subscription until ctx is cancelled or delivery fails.
func RunStream(
	ctx context.Context, manager *Manager, params *StreamEventsParams, sender NotificationSender,
) (*StreamEventsResult, error) {
	if params == nil || strings.TrimSpace(params.Name) == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing event name"}
	}
	descriptor, ok := LookupDescriptor(manager.served, manager.cfg.ToolFilter.ReadOnly, params.Name)
	if !ok {
		return nil, NewEventsError(CodeNotFound, fmt.Sprintf("unknown or disabled event %q", params.Name), map[string]string{"kind": "event"})
	}
	if !SupportsDelivery(descriptor, DeliveryModePush) {
		return nil, NewEventsError(CodeUnsupported, fmt.Sprintf("event %q does not support push delivery", params.Name), map[string]string{"feature": "deliveryMode", "value": DeliveryModePush})
	}
	if _, err := ValidateEventArguments(descriptor, params.Arguments); err != nil {
		return nil, NewEventsError(CodeInvalidParams, err.Error(), argumentValidationErrorData(descriptor))
	}

	var subID any = params.SubscriptionID
	if subID == nil {
		subID = manager.nextSubscriptionID()
	}
	meta := map[string]any{SubscriptionIDMetaKey: subID}

	// The replay floor is fixed at stream start: later polls keep excluding
	// events the first poll skipped, without dropping live ones as time passes.
	replayFloor := maxAgeFloor(manager.now(), params.MaxAgeMs)
	initialPoll, err := manager.Poll(ctx, &PollEventsParams{
		Name:      params.Name,
		Arguments: params.Arguments,
		Cursor:    params.Cursor,
		MaxAgeMs:  params.MaxAgeMs,
	})
	if err != nil {
		return nil, err
	}
	// maxAgeMs bounds replay only: a stream that started from now (no cursor,
	// or an expired one) has nothing to replay and must keep every live event.
	boundReplay := params.MaxAgeMs > 0 && replaysCursor(params.Cursor, initialPoll)

	// Heartbeats are sent from this loop, so a slower nextPollMs hint must not pace it.
	pollInterval := streamPollInterval(manager.defaultPollMs, manager.defaultPollMs)
	heartbeatInterval := streamHeartbeatInterval(params.HeartbeatMs, manager.defaultHeartbeatMs)
	if heartbeatInterval < pollInterval {
		heartbeatInterval = pollInterval
	}
	if err := sender.SendNotification(ctx, NotifyActive, ActiveNotificationParams{
		Cursor: initialPoll.acceptedCursor, Truncated: initialPoll.Truncated,
		HeartbeatMs: heartbeatInterval.Milliseconds(), Meta: meta,
	}); err != nil {
		return nil, err
	}

	cursor := initialPoll.Cursor
	for _, occurrence := range initialPoll.Events {
		occurrence.Meta = mergeOccurrenceMeta(occurrence.Meta, subID)
		if err := sender.SendNotification(ctx, NotifyEvent, occurrence); err != nil {
			return nil, err
		}
		cursor = occurrence.Cursor
	}

	lastSignal := manager.now()
	inGap := initialPoll.Truncated
	completeResult := &StreamEventsResult{
		ResultBase: mcp.ResultBase{Meta: mcp.Meta(meta)},
		ResultType: "complete",
	}

	pollTimer := time.NewTimer(nextStreamPoll(initialPoll, pollInterval))
	defer pollTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			return completeResult, nil
		case <-pollTimer.C:
			next := &PollEventsParams{Name: params.Name, Arguments: params.Arguments, Cursor: cursor}
			if boundReplay {
				next.MaxAgeMs = manager.now().Sub(replayFloor).Milliseconds()
			}
			polled, pollErr := manager.Poll(ctx, next)
			if ctx.Err() != nil {
				return completeResult, nil
			}
			if pollErr != nil {
				if detail, terminal := terminalStreamError(pollErr); terminal {
					if sendErr := sender.SendNotification(ctx, NotifyTerminated, TerminatedNotificationParams{
						Error: detail,
						Meta:  meta,
					}); sendErr != nil {
						return nil, sendErr
					}
					return completeResult, nil
				}
				if sendErr := sender.SendNotification(ctx, NotifyError, ErrorNotificationParams{
					Error: ErrorNotificationDetail{
						Code:    jsonrpc.CodeInternalError,
						Message: pollErr.Error(),
					},
					Meta: meta,
				}); sendErr != nil {
					return nil, sendErr
				}
				lastSignal = manager.now()
				pollTimer.Reset(min(pollInterval*2, 30*time.Second))
				continue
			}

			gap := polled.Truncated
			if gap && !inGap {
				// Events in this batch are still unsent, so a reconnect must not start past them.
				gapCursor := polled.acceptedCursor
				if len(polled.Events) == 0 {
					gapCursor = polled.Cursor
				}
				if sendErr := sender.SendNotification(ctx, NotifyActive, ActiveNotificationParams{
					Cursor: gapCursor, Truncated: true,
					HeartbeatMs: heartbeatInterval.Milliseconds(), Meta: meta,
				}); sendErr != nil {
					return nil, sendErr
				}
				lastSignal = manager.now()
				if len(polled.Events) == 0 {
					cursor = polled.Cursor
				}
			}
			inGap = gap

			if len(polled.Events) > 0 {
				for _, occurrence := range polled.Events {
					occurrence.Meta = mergeOccurrenceMeta(occurrence.Meta, subID)
					if sendErr := sender.SendNotification(ctx, NotifyEvent, occurrence); sendErr != nil {
						return nil, sendErr
					}
					cursor = occurrence.Cursor
				}
				lastSignal = manager.now()
			} else if manager.now().Sub(lastSignal) >= heartbeatInterval {
				cursor = polled.Cursor
				if sendErr := sender.SendNotification(ctx, NotifyHeartbeat, HeartbeatNotificationParams{
					Cursor: cursor,
					Meta:   meta,
				}); sendErr != nil {
					return nil, sendErr
				}
				lastSignal = manager.now()
			}

			pollTimer.Reset(nextStreamPoll(polled, pollInterval))
		}
	}
}

// nextStreamPoll drains a full batch (hasMore) at once instead of waiting a poll interval.
func nextStreamPoll(polled *PollEventsResult, pollInterval time.Duration) time.Duration {
	if polled.HasMore {
		return 0
	}
	return pollInterval
}

// replaysCursor reports whether the first poll resumed from the supplied cursor
// rather than starting from now.
func replaysCursor(cursor *string, initialPoll *PollEventsResult) bool {
	if cursor == nil || strings.TrimSpace(*cursor) == "" {
		return false
	}
	return initialPoll.Meta["truncationReason"] != "cursor_expired"
}

func terminalStreamError(err error) (ErrorNotificationDetail, bool) {
	var upstreamErr *utils.UpstreamHTTPError
	if errors.As(err, &upstreamErr) && (upstreamErr.StatusCode == http.StatusUnauthorized || upstreamErr.StatusCode == http.StatusForbidden) {
		return ErrorNotificationDetail{Code: CodeForbidden, Message: err.Error()}, true
	}
	var rpcErr *jsonrpc.Error
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case CodeForbidden, CodeNotFound, CodeUnsupported, CodeUnauthorized:
			return ErrorNotificationDetail{Code: rpcErr.Code, Message: rpcErr.Message, Data: rpcErr.Data}, true
		}
	}
	return ErrorNotificationDetail{}, false
}

func mergeOccurrenceMeta(existing map[string]any, subID any) map[string]any {
	merged := make(map[string]any, len(existing)+1)
	for key, value := range existing {
		merged[key] = value
	}
	merged[SubscriptionIDMetaKey] = subID
	return merged
}

func (m *Manager) nextSubscriptionID() string {
	seq := atomic.AddInt64(&m.subSeq, 1)
	return fmt.Sprintf("sub-%d-%d", m.now().UnixNano(), seq)
}

func streamPollInterval(suggestedMs, fallbackMs int64) time.Duration {
	ms := fallbackMs
	if suggestedMs > 0 {
		ms = suggestedMs
	}
	if ms < minStreamPollMs && fallbackMs >= minStreamPollMs {
		ms = minStreamPollMs
	}
	if ms <= 0 {
		ms = 500
	}
	return time.Duration(ms) * time.Millisecond
}

func streamHeartbeatInterval(requestedMs, defaultMs int64) time.Duration {
	if requestedMs > 0 {
		return time.Duration(requestedMs) * time.Millisecond
	}
	if defaultMs > 0 {
		return time.Duration(defaultMs) * time.Millisecond
	}
	return time.Duration(defaultHeartbeatMs) * time.Millisecond
}
