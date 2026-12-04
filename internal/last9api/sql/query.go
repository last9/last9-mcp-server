package sql

import (
	"context"
	"net/http"

	"last9-mcp/internal/last9api"
)

const pathQuery = "/cat/api/sql/v1/query"

const opQuery = "sql query"

const MaxQuerySQLBytes = 10 << 20

type QuerySQLInput struct {
	SQL          string `json:"sql"`
	StartTimeISO string `json:"start_time_iso"`
	EndTimeISO   string `json:"end_time_iso"`
	Limit        int    `json:"limit"`
}

// QuerySQL calls POST /cat/api/sql/v1/query?region=. The body is returned unparsed
// so the tool relays the rows as the API sent them.
func QuerySQL(ctx context.Context, c *last9api.Client, in QuerySQLInput) ([]byte, error) {
	var body []byte
	req := last9api.Request{Method: http.MethodPost, Path: pathQuery, Body: in}
	err := c.Do(ctx, opQuery, req, &body, last9api.WithRegionQuery(), last9api.WithMaxResponseBytes(MaxQuerySQLBytes))
	return body, err
}
