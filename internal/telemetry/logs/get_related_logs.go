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
	After             *int              `json:"after,omitempty" jsonschema:"Entries at and after the anchor (default: 20, range: 0..1000); the anchor is included when it is a matching log"`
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
		response, err := relatedLogsResponse(out)
		if err != nil {
			return nil, nil, err
		}
		raw, err := json.Marshal(response)
		if err != nil {
			return nil, nil, fmt.Errorf("encode related logs response: %w", err)
		}
		full := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
		count := len(response.Before) + len(response.After)
		bounded, err := boundRawResult(full, rawResultBudget{count: count}, cfg.MCPServerInfo, func(n int) (*mcp.CallToolResult, error) {
			limited := response.relatedLogsPrefix(n, in.TimestampNS)
			limited.RawLimit = map[string]any{"returned_entries": n, "fetched_entries": count, "max_bytes": maxRawResultBytes}
			limited.Hint = fmt.Sprintf("Response limited to 32000 bytes; returned %d of %d fetched log entries closest to the anchor. Use lower before or after counts, narrow the scope, or open logs in the UI.", n, count)
			encoded, err := json.Marshal(limited)
			if err != nil {
				return nil, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}, nil
		})
		return bounded, nil, err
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
		nanos, err := strconv.ParseInt(ns, 10, 64)
		if err != nil {
			return "", fmt.Errorf("timestamp_ns must be Unix nanoseconds: %w", err)
		}
		if nanos <= 0 {
			return "", fmt.Errorf("timestamp_ns must be positive Unix nanoseconds")
		}
		return ns, nil
	}
	t, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return "", fmt.Errorf("timestamp_iso must be RFC3339Nano: %w", err)
	}
	nanos := t.UnixNano()
	if !time.Unix(0, nanos).Equal(t) {
		return "", fmt.Errorf("timestamp_iso must fit signed Unix nanoseconds")
	}
	if nanos <= 0 {
		return "", fmt.Errorf("timestamp_iso must resolve to positive Unix nanoseconds")
	}
	return strconv.FormatInt(nanos, 10), nil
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

type relatedLogEntry struct {
	TimestampNS string            `json:"timestamp_ns"`
	Body        string            `json:"body"`
	Stream      map[string]string `json:"stream"`
}

type relatedLogsOutput struct {
	Before                []relatedLogEntry `json:"before"`
	After                 []relatedLogEntry `json:"after"`
	Partial               bool              `json:"partial"`
	BeforeWindowExhausted bool              `json:"before_window_exhausted"`
	AfterWindowExhausted  bool              `json:"after_window_exhausted"`
	BeforeFailedChunks    int               `json:"before_failed_chunks"`
	AfterFailedChunks     int               `json:"after_failed_chunks"`
	FellBackToService     bool              `json:"fell_back_to_service"`
	Errors                []string          `json:"errors"`
	RawLimit              map[string]any    `json:"l9_raw_limit,omitempty"`
	Hint                  string            `json:"hint,omitempty"`
}

func (out relatedLogsOutput) relatedLogsPrefix(n int, anchorTimestampNS string) relatedLogsOutput {
	anchor, _ := strconv.ParseInt(anchorTimestampNS, 10, 64)
	beforeCount, afterCount := 0, 0
	for beforeCount+afterCount < n {
		if beforeCount == len(out.Before) {
			afterCount++
			continue
		}
		if afterCount == len(out.After) {
			beforeCount++
			continue
		}
		before, _ := strconv.ParseInt(out.Before[len(out.Before)-1-beforeCount].TimestampNS, 10, 64)
		after, _ := strconv.ParseInt(out.After[afterCount].TimestampNS, 10, 64)
		if timestampDistance(after, anchor) <= timestampDistance(before, anchor) {
			afterCount++
		} else {
			beforeCount++
		}
	}
	out.Before = out.Before[len(out.Before)-beforeCount:]
	out.After = out.After[:afterCount]
	return out
}

func timestampDistance(value, anchor int64) uint64 {
	if value >= anchor {
		return uint64(value) - uint64(anchor)
	}
	return uint64(anchor) - uint64(value)
}

func relatedLogsResponse(in apilogs.GetRelatedLogsResponse) (relatedLogsOutput, error) {
	before, err := flattenRelatedLogStreams(in.Before)
	if err != nil {
		return relatedLogsOutput{}, err
	}
	after, err := flattenRelatedLogStreams(in.After)
	if err != nil {
		return relatedLogsOutput{}, err
	}
	return relatedLogsOutput{
		Before: before, After: after, Partial: in.Stats.Partial,
		BeforeWindowExhausted: in.Stats.BeforeWindowExhausted, AfterWindowExhausted: in.Stats.AfterWindowExhausted,
		BeforeFailedChunks: in.Stats.BeforeFailedChunks, AfterFailedChunks: in.Stats.AfterFailedChunks,
		FellBackToService: in.Stats.FellBackToService, Errors: in.Stats.Errors,
	}, nil
}

func flattenRelatedLogStreams(streams []apilogs.RelatedLogStream) ([]relatedLogEntry, error) {
	entries := make([]relatedLogEntry, 0)
	for _, stream := range streams {
		for _, value := range stream.Values {
			if len(value) != 2 {
				return nil, fmt.Errorf("decode related logs response: stream value has %d fields, want 2", len(value))
			}
			if _, err := strconv.ParseInt(value[0], 10, 64); err != nil {
				return nil, fmt.Errorf("decode related logs response timestamp %q: %w", value[0], err)
			}
			entries = append(entries, relatedLogEntry{TimestampNS: value[0], Body: value[1], Stream: stream.Stream})
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		left, _ := strconv.ParseInt(entries[i].TimestampNS, 10, 64)
		right, _ := strconv.ParseInt(entries[j].TimestampNS, 10, 64)
		return left < right
	})
	return entries, nil
}
