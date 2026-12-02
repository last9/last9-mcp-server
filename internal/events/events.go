package events

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"time"
)

const (
	Extension               = "io.modelcontextprotocol/events"
	AlertStateChanged       = "last9.alert.state_changed"
	ChangeEventCreated      = "last9.change_event.created"
	ExceptionNewFingerprint = "last9.exception.new_fingerprint"
)

type Availability struct {
	Alerts  bool
	Metrics bool
	Logs    bool
}

type EventType struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Delivery      []string       `json:"delivery"`
	InputSchema   map[string]any `json:"inputSchema"`
	PayloadSchema map[string]any `json:"payloadSchema"`
}

type ListResult struct {
	Events []EventType `json:"events"`
}

type PollParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
	Cursor    *string        `json:"cursor"`
	MaxAgeMS  int64          `json:"maxAgeMs,omitempty"`
	MaxEvents int            `json:"maxEvents,omitempty"`
}

type Occurrence struct {
	EventID   string         `json:"eventId"`
	Name      string         `json:"name"`
	Timestamp time.Time      `json:"timestamp"`
	Data      map[string]any `json:"data"`
	Cursor    string         `json:"cursor"`
}

type PollResult struct {
	Events     []Occurrence `json:"events"`
	Cursor     string       `json:"cursor"`
	Truncated  bool         `json:"truncated"`
	HasMore    bool         `json:"hasMore"`
	NextPollMS int          `json:"nextPollMs"`
}

type Source func(context.Context, string, map[string]any, time.Time, time.Time) ([]Occurrence, error)

type Service struct {
	source Source
	now    func() time.Time
}

func New(source Source, now func() time.Time) *Service { return &Service{source: source, now: now} }

func (s *Service) List(a Availability) ListResult {
	var out []EventType
	if a.Alerts {
		out = append(out, descriptor(AlertStateChanged, []string{"alert_group_id", "rule_id", "state"}, []string{"rule", "group", "state", "value", "threshold", "timestamp", "reference_url"}))
	}
	if a.Metrics {
		out = append(out, descriptor(ChangeEventCreated, []string{"service_name", "env", "event_name"}, []string{"metric", "values"}))
	}
	if a.Logs {
		out = append(out, descriptor(ExceptionNewFingerprint, []string{"service_name", "env"}, []string{"fingerprint", "exception_id", "url", "first_seen"}))
	}
	return ListResult{Events: out}
}

func descriptor(name string, filters, payload []string) EventType {
	input := map[string]any{}
	for _, key := range filters {
		input[key] = map[string]any{"type": "string"}
	}
	data := map[string]any{}
	for _, key := range payload {
		data[key] = map[string]any{}
	}
	return EventType{Name: name, Description: "Last9 observability event", Delivery: []string{"poll"}, InputSchema: objectSchema(input), PayloadSchema: objectSchema(data)}
}

func objectSchema(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
}

func (s *Service) Poll(ctx context.Context, p PollParams) (PollResult, error) {
	if s.source == nil {
		return PollResult{}, fmt.Errorf("events source is unavailable")
	}
	position, err := decodeCursor(p.Cursor)
	if err != nil {
		return PollResult{}, err
	}
	if p.Cursor == nil {
		return PollResult{Events: []Occurrence{}, Cursor: encodeCursor(s.now(), "\uffff"), NextPollMS: 30000}, nil
	}
	if p.MaxEvents < 0 || p.MaxAgeMS < 0 {
		return PollResult{}, fmt.Errorf("maxEvents and maxAgeMs must not be negative")
	}
	cutoff := s.now()
	truncated := false
	if p.MaxAgeMS > 0 {
		floor := cutoff.Add(-time.Duration(p.MaxAgeMS) * time.Millisecond)
		if floor.After(position.Timestamp) {
			position = cursor{Timestamp: floor}
			truncated = true
		}
	}
	events, err := s.source(ctx, p.Name, p.Arguments, position.Timestamp, cutoff)
	if err != nil {
		return PollResult{}, err
	}
	filtered := events[:0]
	for _, event := range events {
		if !after(event, position) || !matches(event.Data, p.Arguments) {
			continue
		}
		event.Cursor = encodeCursor(event.Timestamp, event.EventID)
		filtered = append(filtered, event)
	}
	sort.Slice(filtered, func(i, j int) bool { return before(filtered[i], filtered[j]) })
	hasMore := p.MaxEvents > 0 && len(filtered) > p.MaxEvents
	if hasMore {
		filtered = filtered[:p.MaxEvents]
	}
	watermark := encodeCursor(cutoff, "\uffff")
	if len(filtered) > 0 {
		watermark = filtered[len(filtered)-1].Cursor
	}
	return PollResult{Events: filtered, Cursor: watermark, Truncated: truncated, HasMore: hasMore, NextPollMS: 30000}, nil
}

type cursor struct {
	Timestamp time.Time `json:"timestamp"`
	EventID   string    `json:"eventId"`
}

func encodeCursor(ts time.Time, id string) string {
	b, _ := json.Marshal(cursor{Timestamp: ts, EventID: id})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw *string) (cursor, error) {
	if raw == nil {
		return cursor{}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(*raw)
	if err != nil {
		return cursor{}, fmt.Errorf("invalid event cursor")
	}
	var c cursor
	if json.Unmarshal(b, &c) != nil || c.Timestamp.IsZero() {
		return cursor{}, fmt.Errorf("invalid event cursor")
	}
	return c, nil
}

func after(e Occurrence, c cursor) bool {
	return e.Timestamp.After(c.Timestamp) || (e.Timestamp.Equal(c.Timestamp) && e.EventID > c.EventID)
}
func before(a, b Occurrence) bool {
	return a.Timestamp.Before(b.Timestamp) || (a.Timestamp.Equal(b.Timestamp) && a.EventID < b.EventID)
}
func matches(data, filters map[string]any) bool {
	for key, want := range filters {
		if got, ok := data[key]; ok && got != want {
			return false
		}
	}
	return true
}
