package replay

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"last9-mcp/internal/last9api"
)

const recordingsPath = "/rum/sessions/replay/search"

const (
	pageSize = 50
	// The search API finishes every row tied on the page-boundary timestamp
	// before advancing its cursor, up to this many rows.
	maxTiedRows = 10000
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
// pageSize sessions. A larger tied page is served in slices: the returned
// cursor "<upstream cursor>.<offset>" refetches the same page from offset.
func ListRecordings(ctx context.Context, client *last9api.Client, scope Scope, cursor string) (ListRecordingsResponse, error) {
	body, err := scope.request(client.Region())
	if err != nil {
		return ListRecordingsResponse{}, err
	}
	upstream, offset, err := parseCursor(cursor)
	if err != nil {
		return ListRecordingsResponse{}, err
	}
	body["platform"], body["cursor"], body["limit"] = "web", upstream, pageSize
	var page ListRecordingsResponse
	// Room for maxTiedRows rows with maximum-length session IDs.
	err = client.Do(ctx, "list recordings", last9api.Request{Method: http.MethodPost, Path: recordingsPath, Body: body}, &page, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(8<<20))
	if err != nil || page.Sessions == nil || page.Next == nil || page.Truncated == nil || len(page.Sessions) > maxTiedRows {
		return ListRecordingsResponse{}, errors.New("recording search unavailable; check viewer access and time range")
	}
	if *page.Next != "" && (*page.Next == upstream || !sessionID.MatchString(*page.Next)) {
		return ListRecordingsResponse{}, errors.New("invalid recording continuation")
	}
	for _, row := range page.Sessions {
		if !sessionID.MatchString(row.ID) || row.Last < scope.From*1000 || row.Last >= scope.To*1000 || row.Duration == nil || *row.Duration < 0 || *row.Duration > (scope.To-scope.From)*1000 {
			return ListRecordingsResponse{}, errors.New("invalid recording metadata")
		}
	}
	if offset >= len(page.Sessions) && offset > 0 {
		return ListRecordingsResponse{}, errors.New("recording continuation expired; list again without cursor")
	}
	if end := offset + pageSize; end < len(page.Sessions) {
		page.Sessions = page.Sessions[offset:end]
		next := upstream + "." + strconv.Itoa(end)
		page.Next = &next
	} else {
		page.Sessions = page.Sessions[offset:]
	}
	return page, nil
}

// parseCursor splits a cursor into the upstream cursor and an offset into its page.
func parseCursor(cursor string) (string, int, error) {
	upstream, rawOffset, sliced := strings.Cut(cursor, ".")
	if !sliced {
		if cursor != "" && !sessionID.MatchString(cursor) {
			return "", 0, errors.New("invalid recording cursor")
		}
		return cursor, 0, nil
	}
	offset, err := strconv.Atoi(rawOffset)
	if err != nil || offset <= 0 || offset >= maxTiedRows || strconv.Itoa(offset) != rawOffset || (upstream != "" && !sessionID.MatchString(upstream)) {
		return "", 0, errors.New("invalid recording cursor")
	}
	return upstream, offset, nil
}
