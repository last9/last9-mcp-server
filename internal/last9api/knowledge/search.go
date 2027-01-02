package knowledge

import (
	"context"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
)

const pathSearch = "/ai/knowledge/search"

// Search results are decoded and encoded again by the tool, so bound both copies to 1 MiB.
const maxSearchResponseBytes = 1 << 20

type SearchMatch struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}
type SearchResult struct {
	Path    string        `json:"path"`
	Matches []SearchMatch `json:"matches"`
}
type UnsearchableUpload struct {
	Topic       string  `json:"topic"`
	Title       string  `json:"title"`
	Status      string  `json:"status"`
	SubmittedAt *string `json:"submitted_at"`
	ErrorCode   string  `json:"error_code,omitempty"`
}
type SearchResponse struct {
	Results              []SearchResult       `json:"results"`
	UploadsNotSearchable []UnsearchableUpload `json:"uploads_not_searchable,omitempty"`
}

// SearchKnowledge calls GET /ai/knowledge/search.
func SearchKnowledge(ctx context.Context, c *last9api.Client, query string) (SearchResponse, error) {
	var out SearchResponse
	err := c.Do(ctx, "search AI knowledge", last9api.Request{Method: http.MethodGet, Path: pathSearch}, &out,
		last9api.WithQuery(url.Values{"q": {query}}), last9api.WithRequiredBody(),
		last9api.WithMaxResponseBytes(maxSearchResponseBytes))
	return out, err
}
