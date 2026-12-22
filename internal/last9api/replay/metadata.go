package replay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"

	"last9-mcp/internal/last9api"
)

type Scope struct {
	SessionID   string `json:"session_id"`
	Application string `json:"application"`
	Environment string `json:"environment"`
	From        int64  `json:"from"`
	To          int64  `json:"to"`
}

type Stream struct {
	ID    string `json:"stream_id"`
	First int64  `json:"first_timestamp_ms"`
	Last  int64  `json:"last_timestamp_ms"`
	Count uint64 `json:"event_count"`
}

type Metadata struct {
	Status  string   `json:"availability"`
	Streams []Stream `json:"streams"`
}

var sessionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,512}$`)
var streamID = regexp.MustCompile(`^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

func (scope Scope) request(region string) (map[string]any, error) {
	if scope.From <= 0 || scope.To <= scope.From || scope.To > (1<<53-1)/1000 || scope.To-scope.From > 366*86400 {
		return nil, errors.New("provide an increasing Unix seconds window of at most 366 days")
	}
	for _, field := range []string{scope.Application, scope.Environment, region} {
		if strings.TrimSpace(field) == "" || len(field) > 512 {
			return nil, errors.New("application, environment and configured region are required")
		}
	}
	return map[string]any{"region": region, "from": scope.From, "to": scope.To, "dimensions": map[string]string{"application": scope.Application, "environment": scope.Environment}}, nil
}

func Read(ctx context.Context, client *last9api.Client, scope Scope) (Metadata, error) {
	if !sessionID.MatchString(scope.SessionID) {
		return Metadata{}, errors.New("invalid session ID")
	}
	body, err := scope.request(client.Region())
	if err != nil {
		return Metadata{}, err
	}
	// Never request an event page or pass through arbitrary recording fields or server messages.
	var response struct {
		Streams    []Stream        `json:"streams"`
		Incomplete json.RawMessage `json:"incomplete_reason"`
	}
	err = client.Do(ctx, "read replay metadata", last9api.Request{Method: http.MethodPost, Path: "/rum/sessions/" + scope.SessionID + "/replay", Body: body}, &response, last9api.WithRequiredBody(), last9api.WithMaxResponseBytes(128<<10))
	if err != nil || response.Streams == nil || len(response.Streams) > 100 {
		return Metadata{}, errors.New("replay metadata unavailable; check viewer access and time range")
	}
	seen := map[string]bool{}
	for _, s := range response.Streams {
		if !streamID.MatchString(s.ID) || seen[s.ID] || s.Count == 0 || s.First < scope.From*1000 || s.Last < s.First || s.Last >= scope.To*1000 {
			return Metadata{}, errors.New("invalid recording bounds or identity")
		}
		seen[s.ID] = true
	}
	// Only an explicit null proves the recording is complete; a missing marker reads as partial.
	status := "available"
	if string(response.Incomplete) != "null" {
		status = "partial"
	} else if len(response.Streams) == 0 {
		status = "not_found"
	}
	return Metadata{Status: status, Streams: response.Streams}, nil
}
