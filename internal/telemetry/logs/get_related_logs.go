package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultRelatedLogsCount  = 20
	defaultRelatedLogsWindow = 3600
	maxRelatedLogsCount      = 1000
)

type GetRelatedLogsArgs struct {
	TimestampNS       string            `json:"timestamp_ns,omitempty" jsonschema:"Anchor timestamp as Unix nanoseconds; provide exactly one of timestamp_ns or timestamp_iso"`
	TimestampISO      string            `json:"timestamp_iso,omitempty" jsonschema:"Anchor timestamp in RFC3339Nano; provide exactly one of timestamp_iso or timestamp_ns"`
	Service           string            `json:"service,omitempty" jsonschema:"Service scope; required with no filters when trace_id is absent, and used for trace fallback"`
	ResourceFilters   map[string]string `json:"resource_filters,omitempty" jsonschema:"Exact resource attribute filters, such as host.name or k8s.pod.name"`
	AttributeFilters  map[string]string `json:"attribute_filters,omitempty" jsonschema:"Exact log attribute filters, such as component or request_id"`
	TraceID           string            `json:"trace_id,omitempty" jsonschema:"Trace ID correlation mode; service and filters otherwise select scope mode"`
	FallbackToService bool              `json:"fallback_to_service,omitempty" jsonschema:"In trace mode, retry using service scope when trace correlation finds no logs (default: false)"`
	Before            *int              `json:"before,omitempty" jsonschema:"Entries before the anchor (default: 20, range: 0..1000)"`
	After             *int              `json:"after,omitempty" jsonschema:"Entries after the anchor (default: 20, range: 0..1000)"`
	MaxWindowSeconds  *int              `json:"max_window_seconds,omitempty" jsonschema:"Maximum search distance on each side in seconds (default: 3600, range: 60..3600)"`
	Index             string            `json:"index,omitempty" jsonschema:"Log index as physical_index:<name> or rehydration_index:<name>; defaults to the standard log index"`
}

func NewGetRelatedLogsHandler(client *http.Client, cfg models.Config) func(context.Context, *mcp.CallToolRequest, GetRelatedLogsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args GetRelatedLogsArgs) (*mcp.CallToolResult, any, error) {
		in, err := normalizeRelatedLogsArgs(args)
		if err != nil {
			return nil, nil, err
		}
		out, err := apilogs.GetRelatedLogs(ctx, last9api.NewClient(client, cfg), in)
		if err != nil {
			return nil, nil, err
		}
		sortRelatedEntries(out.Before)
		sortRelatedEntries(out.After)
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, nil, fmt.Errorf("encode related logs response: %w", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil, nil
	}
}

func normalizeRelatedLogsArgs(args GetRelatedLogsArgs) (apilogs.GetRelatedLogsInput, error) {
	ns, err := relatedTimestampNS(args.TimestampNS, args.TimestampISO)
	if err != nil {
		return apilogs.GetRelatedLogsInput{}, err
	}
	service := strings.TrimSpace(args.Service)
	traceID := strings.TrimSpace(args.TraceID)
	resources := nonEmptyFilters(args.ResourceFilters)
	attributes := nonEmptyFilters(args.AttributeFilters)
	if traceID == "" && service == "" && len(resources) == 0 && len(attributes) == 0 {
		return apilogs.GetRelatedLogsInput{}, fmt.Errorf("scope requires a non-empty service, resource_filters, or attribute_filters when trace_id is absent")
	}
	before, err := relatedBound("before", args.Before, defaultRelatedLogsCount, 0, maxRelatedLogsCount)
	if err != nil {
		return apilogs.GetRelatedLogsInput{}, err
	}
	after, err := relatedBound("after", args.After, defaultRelatedLogsCount, 0, maxRelatedLogsCount)
	if err != nil {
		return apilogs.GetRelatedLogsInput{}, err
	}
	if before == 0 && after == 0 {
		return apilogs.GetRelatedLogsInput{}, fmt.Errorf("before and after cannot both be 0")
	}
	window, err := relatedBound("max_window_seconds", args.MaxWindowSeconds, defaultRelatedLogsWindow, 60, defaultRelatedLogsWindow)
	if err != nil {
		return apilogs.GetRelatedLogsInput{}, err
	}
	index, err := utils.NormalizeLogIndex(args.Index)
	if err != nil {
		return apilogs.GetRelatedLogsInput{}, fmt.Errorf("invalid index: %w", err)
	}
	return apilogs.GetRelatedLogsInput{TimestampNS: ns, Service: service, ResourceFilters: resources,
		AttributeFilters: attributes, TraceID: traceID, FallbackToService: args.FallbackToService,
		Before: before, After: after, MaxWindowSeconds: window, Index: index}, nil
}

func relatedTimestampNS(ns, iso string) (string, error) {
	ns, iso = strings.TrimSpace(ns), strings.TrimSpace(iso)
	if (ns == "") == (iso == "") {
		return "", fmt.Errorf("provide exactly one of timestamp_ns or timestamp_iso")
	}
	if ns != "" {
		if _, err := strconv.ParseInt(ns, 10, 64); err != nil {
			return "", fmt.Errorf("timestamp_ns must be Unix nanoseconds: %w", err)
		}
		return ns, nil
	}
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return "", fmt.Errorf("timestamp_iso must be RFC3339Nano: %w", err)
	}
	return strconv.FormatInt(t.UnixNano(), 10), nil
}

func relatedBound(name string, value *int, fallback, min, max int) (int, error) {
	if value == nil {
		return fallback, nil
	}
	if *value < min || *value > max {
		return 0, fmt.Errorf("%s must be in %d..%d", name, min, max)
	}
	return *value, nil
}

func nonEmptyFilters(filters map[string]string) map[string]string {
	out := make(map[string]string)
	for key, value := range filters {
		if key, value = strings.TrimSpace(key), strings.TrimSpace(value); key != "" && value != "" {
			out[key] = value
		}
	}
	return out
}

func sortRelatedEntries(entries []json.RawMessage) {
	sort.SliceStable(entries, func(i, j int) bool { return relatedEntryTimestamp(entries[i]) < relatedEntryTimestamp(entries[j]) })
}

func relatedEntryTimestamp(raw json.RawMessage) string {
	var entry struct {
		TimestampNS string `json:"timestamp_ns"`
	}
	_ = json.Unmarshal(raw, &entry)
	return fmt.Sprintf("%020s", entry.TimestampNS)
}
