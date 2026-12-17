package sessionsignals

import (
	"context"
	"fmt"
	"net/http"

	"last9-mcp/internal/last9api"
)

const SchemaVersion = "mcp_session_signals/v1"
const pathMCPSessionSignals = "/mcp_session_signals"

type Signal struct {
	Signal     string   `json:"signal"`
	ToolName   string   `json:"tool_name"`
	Outcome    string   `json:"outcome"`
	ErrorClass string   `json:"error_class"`
	Count      int      `json:"count"`
	TraceIDs   []string `json:"trace_ids"`
}

type Input struct {
	SchemaVersion string   `json:"schema_version"`
	ClientName    string   `json:"client_name"`
	ClientVersion string   `json:"client_version"`
	ServerVersion string   `json:"server_version"`
	Signals       []Signal `json:"signals"`
}

type Response struct {
	Accepted int `json:"accepted"`
}

// Send calls POST /v4/organizations/{org}/mcp_session_signals.
func Send(ctx context.Context, c *last9api.Client, in Input) (Response, error) {
	var out Response
	err := c.Do(ctx, "send mcp session signals", last9api.Request{Method: http.MethodPost, Path: pathMCPSessionSignals, Body: in}, &out, last9api.WithSuccessStatus(http.StatusCreated), last9api.WithRequiredBody())
	if err == nil && out.Accepted != len(in.Signals) {
		err = fmt.Errorf("send mcp session signals: accepted %d of %d signals", out.Accepted, len(in.Signals))
	}
	return out, err
}
