package replay

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"last9-mcp/internal/last9api"
)

const recordingsPath = "/rum/sessions/replay/search"

// Upstream orders by (last_activity_ms DESC, session_id DESC) with a bounded
// keyset cursor; pages over pageSize still fail closed rather than slicing.
const (
	pageSize       = 50
	maxCursorBytes = 4096
)

type ListRecordingsResponse struct {
	Sessions []struct {
		ID       string `json:"session_id"`
		Last     int64  `json:"last_activity_ms"`
		Duration *int64 `json:"duration_ms"`
	} `json:"sessions"`
	Next      *string `json:"next_cursor"`
	Truncated *bool   `json:"truncated"`
}

// ListRecordings calls POST /rum/sessions/replay/search and returns at most
// pageSize sessions.
func ListRecordings(ctx context.Context, client *last9api.Client, scope Scope, cursor string) (ListRecordingsResponse, error) {
	body, err := scope.request(client.Region())
	if err != nil {
		return ListRecordingsResponse{}, err
	}
	if cursor != "" && !validContinuationCursor(cursor) {
		return ListRecordingsResponse{}, errors.New("invalid recording cursor")
	}
	body["platform"], body["cursor"], body["limit"] = "web", cursor, pageSize
	var page ListRecordingsResponse
	err = client.Do(ctx, "list recordings", last9api.Request{Method: http.MethodPost, Path: recordingsPath, Body: body}, &page, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(128<<10))
	if err != nil || !validRecordingPage(page, cursor) {
		return ListRecordingsResponse{}, errors.New("recording search unavailable; check viewer access and time range")
	}
	for _, row := range page.Sessions {
		if !sessionID.MatchString(row.ID) || row.Last < scope.From*1000 || row.Last >= scope.To*1000 || row.Duration == nil || *row.Duration < 0 {
			return ListRecordingsResponse{}, errors.New("invalid recording metadata")
		}
	}
	return page, nil
}

func validRecordingPage(page ListRecordingsResponse, cursor string) bool {
	if page.Sessions == nil || page.Next == nil || page.Truncated == nil || len(page.Sessions) > pageSize {
		return false
	}
	hasNext := *page.Next != ""
	if *page.Truncated != hasNext {
		return false
	}
	return !hasNext || (*page.Next != cursor && validContinuationCursor(*page.Next))
}

func validContinuationCursor(cursor string) bool {
	if len(cursor) == 0 || len(cursor) > maxCursorBytes {
		return false
	}
	trimmed := strings.TrimRight(cursor, "=")
	if len(cursor)-len(trimmed) > 2 || len(trimmed) == 0 {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
