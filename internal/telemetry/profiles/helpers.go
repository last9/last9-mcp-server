package profiles

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"last9-mcp/internal/deeplink"
	"last9-mcp/internal/models"
	"last9-mcp/internal/otelids"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type timeArgs struct {
	StartTimeISO    string
	EndTimeISO      string
	LookbackMinutes int
}

func resolveProfileTimeRange(args timeArgs) (time.Time, time.Time, error) {
	lookback := args.LookbackMinutes
	if lookback == 0 {
		lookback = DefaultLookbackMinutes
	}
	params := map[string]any{
		"lookback_minutes": lookback,
	}
	if args.StartTimeISO != "" {
		params["start_time_iso"] = args.StartTimeISO
	}
	if args.EndTimeISO != "" {
		params["end_time_iso"] = args.EndTimeISO
	}
	return utils.GetTimeRange(params, DefaultLookbackMinutes)
}

func jsonResult(v any) (*mcp.CallToolResult, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal result: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil
}

func filtersFromArgs(service, env, cluster, namespace, runtime, profileType string) (ProfileFilters, error) {
	pt, err := parseProfileType(profileType)
	if err != nil {
		return ProfileFilters{}, err
	}
	return ProfileFilters{
		Service:     strings.TrimSpace(service),
		Env:         strings.TrimSpace(env),
		Cluster:     strings.TrimSpace(cluster),
		Namespace:   strings.TrimSpace(namespace),
		Runtime:     strings.TrimSpace(runtime),
		ProfileType: pt,
	}, nil
}

// withTraceScope validates and lowercases the optional trace/span scope. IDs
// are pointers so a supplied "" differs from an omitted one: any supplied
// value must be valid, or the query would widen to the whole service.
func withTraceScope(filters ProfileFilters, traceID, spanID *string) (ProfileFilters, error) {
	if traceID != nil {
		normalized, err := otelids.NormalizeTraceID(*traceID)
		if err != nil {
			return ProfileFilters{}, fmt.Errorf("trace_id: %w", err)
		}
		filters.TraceID = normalized
	}
	if spanID != nil {
		normalized, err := otelids.NormalizeSpanID(*spanID)
		if err != nil {
			return ProfileFilters{}, fmt.Errorf("span_id: %w", err)
		}
		filters.SpanID = normalized
	}
	return filters, nil
}

// TraceScopedInputSchema serves In's *string trace_id and span_id as plain
// strings: inferred ["null","string"] costs tokens and admits null, which
// would decode as an omitted ID.
func TraceScopedInputSchema[In any]() *jsonschema.Schema {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("profiles input schema: %v", err))
	}
	for _, name := range []string{"trace_id", "span_id"} {
		prop := schema.Properties[name]
		prop.Type, prop.Types = "string", nil
	}
	return schema
}

// Profiles page tabs for profileTab.
const (
	profileTabFlamegraph   = "flamegraph"
	profileTabTopFunctions = "top-functions"
)

// profilesLinkInput is what a Profiles page deep link opens: the resolved
// window and filters, the profile type as the caller passed it, and the tab.
type profilesLinkInput struct {
	Start, End     time.Time
	Filters        ProfileFilters
	RawProfileType string
	Tab            string
}

// withProfilesLink sets the profile type only when the caller passed one.
// Error and trace/span-scoped results carry no link: the page cannot restore
// that scope and would show service-wide samples instead.
func withProfilesLink(res *mcp.CallToolResult, cfg models.Config, in profilesLinkInput) *mcp.CallToolResult {
	if res == nil || res.IsError || in.Filters.TraceID != "" || in.Filters.SpanID != "" {
		return res
	}
	params := deeplink.ProfilesLinkParams{
		Service:    in.Filters.Service,
		Env:        in.Filters.Env,
		Cluster:    in.Filters.Cluster,
		Namespace:  in.Filters.Namespace,
		Runtime:    in.Filters.Runtime,
		ProfileTab: in.Tab,
	}
	if strings.TrimSpace(in.RawProfileType) != "" {
		params.ProfileType = string(in.Filters.ProfileType)
	}
	link := deeplink.NewBuilderForConfig(cfg).BuildProfilesLink(in.Start.UnixMilli(), in.End.UnixMilli(), params)
	res.Meta = deeplink.ToMeta(link)
	return res
}
