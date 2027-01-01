package replay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
)

const (
	journeySearchPath   = "/rum/sessions/replay/journey/search"
	maxJourneyWindowSec = 30 * 86400
	maxJourneyWindowMS  = maxJourneyWindowSec * 1000
	minJourneySteps     = 1
	maxJourneySteps     = 5
	maxStepValueBytes   = 128
	DefaultJourneyLimit = 50
	MaxJourneyLimit     = 200
	maxJourneyRespBytes = 512 << 10
)

var validJourneyKinds = map[string]bool{
	"click":      true,
	"navigation": true,
	"error":      true,
	"request":    true,
}

type JourneyStep struct {
	Kind        string `json:"kind"`
	Target      string `json:"target,omitempty"`
	Route       string `json:"route,omitempty"`
	Method      string `json:"method,omitempty"`
	StatusClass string `json:"status_class,omitempty"`
	ErrorClass  string `json:"error_class,omitempty"`
	WithinMS    *int64 `json:"within_ms,omitempty"`
}

type JourneySearchInput struct {
	Scope  Scope
	Steps  []JourneyStep
	Limit  int
	Cursor string
}

type MatchedJourneyStep struct {
	Kind        string `json:"kind"`
	StreamID    string `json:"stream_id"`
	TimestampMS int64  `json:"timestamp_ms"`
	OffsetMS    int64  `json:"offset_ms"`
}

type JourneySession struct {
	ID           string               `json:"session_id"`
	Last         int64                `json:"last_activity_ms"`
	Duration     *int64               `json:"duration_ms"`
	MatchedSteps []MatchedJourneyStep `json:"matched_steps"`
}

type JourneySearchResponse struct {
	Sessions  []JourneySession `json:"sessions"`
	Next      *string          `json:"next_cursor"`
	Truncated *bool            `json:"truncated"`
}

// SearchJourneys calls POST /rum/sessions/replay/journey/search and returns
// only scoped session metadata and matched step offsets.
func SearchJourneys(ctx context.Context, client *last9api.Client, in JourneySearchInput) (JourneySearchResponse, error) {
	limit, err := validateJourneySearch(in, client.Region())
	if err != nil {
		return JourneySearchResponse{}, err
	}
	body, err := in.Scope.request(client.Region())
	if err != nil {
		return JourneySearchResponse{}, err
	}
	body["steps"] = in.Steps
	body["limit"] = limit
	if in.Cursor != "" {
		body["cursor"] = in.Cursor
	}
	var page JourneySearchResponse
	err = client.Do(
		ctx,
		"search session journeys",
		last9api.Request{Method: http.MethodPost, Path: journeySearchPath, Body: body},
		&page,
		last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxJourneyRespBytes),
	)
	if err != nil || !validJourneyPage(page, in, limit) {
		return JourneySearchResponse{}, errors.New("journey search unavailable; check viewer access and time range")
	}
	return page, nil
}

func validateJourneySearch(in JourneySearchInput, region string) (int, error) {
	if in.Scope.From <= 0 || in.Scope.To <= in.Scope.From || in.Scope.To > (1<<53-1)/1000 || in.Scope.To-in.Scope.From > maxJourneyWindowSec {
		return 0, errors.New("provide an increasing Unix seconds window of at most 30 days")
	}
	for _, field := range []string{in.Scope.Application, in.Scope.Environment, region} {
		if strings.TrimSpace(field) == "" || len(field) > 512 {
			return 0, errors.New("application, environment and configured region are required")
		}
	}
	if len(in.Steps) < minJourneySteps || len(in.Steps) > maxJourneySteps {
		return 0, fmt.Errorf("steps must contain between %d and %d entries", minJourneySteps, maxJourneySteps)
	}
	for i, step := range in.Steps {
		if err := validateJourneyStep(i, step, (in.Scope.To-in.Scope.From)*1000); err != nil {
			return 0, err
		}
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultJourneyLimit
	}
	if limit < 0 || limit > MaxJourneyLimit {
		return 0, fmt.Errorf("limit must be between 1 and %d", MaxJourneyLimit)
	}
	if in.Cursor != "" && !validContinuationCursor(in.Cursor) {
		return 0, errors.New("invalid journey search cursor")
	}
	return limit, nil
}

func validateJourneyStep(index int, step JourneyStep, windowMS int64) error {
	if !validJourneyKinds[step.Kind] {
		return fmt.Errorf("step %d has invalid kind %q; valid kinds: click, navigation, error, request", index, step.Kind)
	}
	if err := validateJourneyStepFields(index, step); err != nil {
		return err
	}
	// Omitted within_ms means no gap limit; an explicit 0 means the same timestamp.
	if step.WithinMS != nil {
		if index == 0 {
			return fmt.Errorf("step 0 cannot specify within_ms")
		}
		if *step.WithinMS < 0 || *step.WithinMS > windowMS {
			return fmt.Errorf("step %d within_ms must be between 0 and the window duration", index)
		}
	}
	if !validJourneyMethod(step.Method) {
		return fmt.Errorf("step %d has invalid method %q", index, step.Method)
	}
	if step.StatusClass != "" && !validStatusClasses[strings.ToLower(step.StatusClass)] {
		return fmt.Errorf("step %d has invalid status_class %q", index, step.StatusClass)
	}
	for _, f := range []struct{ name, value string }{{"target", step.Target}, {"route", step.Route}, {"error_class", step.ErrorClass}} {
		if err := validateStepValue(index, f.name, f.value); err != nil {
			return err
		}
	}
	return nil
}

var validStatusClasses = map[string]bool{"1xx": true, "2xx": true, "3xx": true, "4xx": true, "5xx": true}

func validJourneyMethod(method string) bool {
	switch strings.ToUpper(method) {
	case "", "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return true
	}
	return false
}

func validateJourneyStepFields(index int, step JourneyStep) error {
	switch step.Kind {
	case "click":
		if step.Route != "" || step.Method != "" || step.StatusClass != "" || step.ErrorClass != "" {
			return fmt.Errorf("step %d kind click only allows target and within_ms", index)
		}
	case "navigation":
		if step.Method != "" || step.StatusClass != "" || step.ErrorClass != "" {
			return fmt.Errorf("step %d kind navigation only allows target, route, and within_ms", index)
		}
	case "error":
		if step.Method != "" || step.StatusClass != "" {
			return fmt.Errorf("step %d kind error only allows target, route, error_class, and within_ms", index)
		}
	case "request":
		if step.ErrorClass != "" {
			return fmt.Errorf("step %d kind request does not allow error_class", index)
		}
	}
	return nil
}

func validateStepValue(index int, name, value string) error {
	if value == "" {
		return nil
	}
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("step %d %s must not be blank", index, name)
	}
	if len(value) > maxStepValueBytes {
		return fmt.Errorf("step %d %s exceeds %d bytes", index, name, maxStepValueBytes)
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("step %d %s must not contain control characters", index, name)
	}
	if strings.ContainsAny(value, `^$|\[]()+?`) || strings.Contains(value, ".*") {
		return fmt.Errorf("step %d %s disallows regex patterns", index, name)
	}
	if name == "route" && strings.Contains(value, "#") {
		return fmt.Errorf("step %d route must not contain query strings or fragments", index)
	}
	if strings.Contains(value, "*") {
		if strings.Count(value, "*") != 1 || !strings.HasSuffix(value, "*") || strings.TrimSpace(value[:len(value)-1]) == "" {
			return fmt.Errorf("step %d %s only allows a trailing '*' prefix wildcard", index, name)
		}
	}
	return nil
}

func validJourneyPage(page JourneySearchResponse, in JourneySearchInput, limit int) bool {
	if page.Sessions == nil || page.Next == nil || page.Truncated == nil || len(page.Sessions) > limit {
		return false
	}
	hasNext := *page.Next != ""
	if *page.Truncated != hasNext {
		return false
	}
	if hasNext && (*page.Next == in.Cursor || !validContinuationCursor(*page.Next)) {
		return false
	}
	fromMS := in.Scope.From * 1000
	toMS := in.Scope.To * 1000
	for _, row := range page.Sessions {
		if !sessionID.MatchString(row.ID) || row.Last < fromMS || row.Last >= toMS || row.Duration == nil || *row.Duration < 0 {
			return false
		}
		if len(row.MatchedSteps) == 0 || len(row.MatchedSteps) > len(in.Steps) {
			return false
		}
		for _, step := range row.MatchedSteps {
			if !validJourneyKinds[step.Kind] || !streamID.MatchString(step.StreamID) || step.TimestampMS < fromMS || step.TimestampMS >= toMS || step.OffsetMS < 0 {
				return false
			}
		}
	}
	return true
}
