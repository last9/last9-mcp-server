package utils

import (
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const clientTimezoneMetaKey = "last9/client-timezone"

// RequestLocation returns a validated IANA timezone supplied by the caller.
func RequestLocation(req *mcp.CallToolRequest) (string, *time.Location) {
	if req == nil || req.Params == nil {
		return "", nil
	}
	name, ok := req.Params.Meta[clientTimezoneMetaKey].(string)
	if !ok || name == "" || name == "Local" {
		return "", nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return "", nil
	}
	return name, loc
}
