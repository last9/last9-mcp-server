package replay

import (
	"context"
	"errors"
	"net/http"

	"last9-mcp/internal/last9api"
)

const recordingsPath = "/rum/sessions/replay/search"

// Rows tied on last_activity_ms have no stable order across requests, so a
// page is never sliced: one over pageSize fails rather than skip or repeat
// sessions.
const pageSize = 50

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
	if cursor != "" && !sessionID.MatchString(cursor) {
		return ListRecordingsResponse{}, errors.New("invalid recording cursor")
	}
	body["platform"], body["cursor"], body["limit"] = "web", cursor, pageSize
	var page ListRecordingsResponse
	err = client.Do(ctx, "list recordings", last9api.Request{Method: http.MethodPost, Path: recordingsPath, Body: body}, &page, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(128<<10))
	if err != nil || page.Sessions == nil || page.Next == nil || page.Truncated == nil || len(page.Sessions) > pageSize {
		return ListRecordingsResponse{}, errors.New("recording search unavailable; check viewer access and time range")
	}
	if *page.Next != "" && (*page.Next == cursor || !sessionID.MatchString(*page.Next)) {
		return ListRecordingsResponse{}, errors.New("invalid recording continuation")
	}
	for _, row := range page.Sessions {
		if !sessionID.MatchString(row.ID) || row.Last < scope.From*1000 || row.Last >= scope.To*1000 || row.Duration == nil || *row.Duration < 0 || *row.Duration > (scope.To-scope.From)*1000 {
			return ListRecordingsResponse{}, errors.New("invalid recording metadata")
		}
	}
	return page, nil
}
