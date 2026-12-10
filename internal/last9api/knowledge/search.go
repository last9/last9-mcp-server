package knowledge

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"last9-mcp/internal/last9api"
)

const pathSearch = "/v4/organizations/%s/ai/knowledge/search"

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

// Search calls GET /v4/organizations/{org}/ai/knowledge/search.
func Search(ctx context.Context, c *last9api.Client, query string) (SearchResponse, error) {
	var out SearchResponse
	path := fmt.Sprintf(pathSearch, url.PathEscape(c.OrgSlug()))
	err := c.Do(ctx, "search AI knowledge", last9api.Request{Method: http.MethodGet, Path: path}, &out,
		last9api.WithQuery(url.Values{"q": {query}}), last9api.WithRequiredBody())
	return out, err
}
