package utils

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	clientTimezoneMetaKey     = "last9/client-timezone"
	maxCachedValidLocations   = 1024
	maxCachedInvalidLocations = 256
	maxTimezoneNameLen        = 128
)

var (
	locationCache        sync.Map
	validLocationCount   atomic.Int64
	invalidLocationCount atomic.Int64
)

// RequestLocation returns a validated IANA timezone supplied by the caller.
func RequestLocation(req *mcp.CallToolRequest) (string, *time.Location) {
	if req == nil || req.Params == nil {
		return "", nil
	}
	name, ok := req.Params.Meta[clientTimezoneMetaKey].(string)
	if !ok || name == "" || name == "Local" {
		return "", nil
	}
	loc := loadLocation(name)
	if loc == nil {
		return "", nil
	}
	return name, loc
}

func loadLocation(name string) *time.Location {
	if name == "UTC" {
		return time.UTC
	}
	if len(name) > maxTimezoneNameLen {
		return nil
	}
	if v, ok := locationCache.Load(name); ok {
		return v.(*time.Location)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return cacheLocation(name, nil, &invalidLocationCount, maxCachedInvalidLocations)
	}
	return cacheLocation(name, loc, &validLocationCount, maxCachedValidLocations)
}

func cacheLocation(name string, loc *time.Location, count *atomic.Int64, limit int64) *time.Location {
	if count.Add(1) > limit {
		count.Add(-1)
		return loc
	}
	if actual, loaded := locationCache.LoadOrStore(name, loc); loaded {
		count.Add(-1)
		return actual.(*time.Location)
	}
	return loc
}

// ProjectedTime renders an instant in the caller's timezone.
func ProjectedTime(req *mcp.CallToolRequest, instant time.Time) string {
	_, loc := RequestLocation(req)
	if loc == nil {
		return ""
	}
	return instant.In(loc).Format(time.RFC3339)
}

// TimeProjectionMetadata describes local timestamp fields added to a result.
func TimeProjectionMetadata(req *mcp.CallToolRequest, instant time.Time) map[string]any {
	zone, loc := RequestLocation(req)
	if loc == nil {
		return nil
	}
	abbr, offset := instant.In(loc).Zone()
	sign := "+"
	if offset < 0 {
		sign, offset = "-", -offset
	}
	return map[string]any{"zone": zone, "abbr": abbr, "utc_offset": fmt.Sprintf("%s%02d:%02d", sign, offset/3600, offset%3600/60), "use": "*_local"}
}
