package logs

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

// LogAttributeScope narrows attribute discovery to a service and a window;
// an empty Service lists the workspace's indexed attributes.
type LogAttributeScope struct {
	Service         string
	LookbackMinutes int
	StartTimeISO    string
	EndTimeISO      string
}

// DiscoverLogAttributes returns the attributes get_log_attributes_for_pipeline
// reports for a ServiceName filter, or the indexed ones get_log_attributes
// lists when no service is given.
func DiscoverLogAttributes(ctx context.Context, client *http.Client, cfg models.Config, scope LogAttributeScope) ([]LogAttribute, error) {
	startTime, endTime, err := logAttributeWindow(scope.LookbackMinutes, scope.StartTimeISO, scope.EndTimeISO)
	if err != nil {
		return nil, err
	}
	queryParams := url.Values{}
	queryParams.Set("region", cfg.Region)

	if scope.Service == "" {
		names, _, _, err := scanLogLabels(ctx, logScanRequest{
			Client: client, Config: cfg, BaseQuery: queryParams, RequestedStart: startTime, RequestedEnd: endTime,
		})
		if err != nil {
			return nil, err
		}
		out := make([]LogAttribute, 0, len(names))
		for _, name := range names {
			filterField := logFieldFilterField(name)
			out = append(out, LogAttribute{Name: name, FilterField: filterField, Hint: utils.EQExample(filterField, "<value>")})
		}
		return out, nil
	}

	pipeline := []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$and": []interface{}{map[string]interface{}{"$eq": []interface{}{"ServiceName", scope.Service}}}},
	}}
	discovery, err := scanLogAttributes(ctx, logAttributeScanInput{
		logScanRequest: logScanRequest{
			Client: client, Config: cfg, BaseQuery: queryParams, RequestedStart: startTime, RequestedEnd: endTime,
		},
		Pipeline: pipeline,
	})
	return discovery.Attributes, err
}

// logAttributeWindow resolves an attribute-discovery window in Unix seconds.
func logAttributeWindow(lookbackMinutes int, startTimeISO, endTimeISO string) (int64, int64, error) {
	params := make(map[string]interface{})
	if lookbackMinutes > 0 {
		params["lookback_minutes"] = lookbackMinutes
	}
	if startTimeISO != "" {
		params["start_time_iso"] = startTimeISO
	}
	if endTimeISO != "" {
		params["end_time_iso"] = endTimeISO
	}

	const defaultLogAttributesLookback = 15
	startTimeParsed, endTimeParsed, err := utils.GetTimeRange(params, defaultLogAttributesLookback)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to parse time range: %w", err)
	}
	return startTimeParsed.Unix(), endTimeParsed.Unix(), nil
}

const maxLogAttributeScanSlices = 24

type logAttributeDiscovery struct {
	Attributes    []LogAttribute `json:"attributes"`
	ScannedStart  int64          `json:"-"`
	ScannedEnd    int64          `json:"-"`
	ScannedWindow struct {
		Start string `json:"start"`
		End   string `json:"end"`
	} `json:"scanned_window"`
	Note string `json:"note,omitempty"`
}

// logScanRequest is what every newest-first slice scan needs: the client, the
// requested bounds and the query each slice's start and end are set on.
type logScanRequest struct {
	Client         *http.Client
	Config         models.Config
	BaseQuery      url.Values
	RequestedStart int64
	RequestedEnd   int64
}

type logAttributeScanInput struct {
	logScanRequest
	Pipeline []map[string]interface{}
	Index    string
}

func newLogAttributeDiscovery(attributes []LogAttribute, start, end int64, note string) logAttributeDiscovery {
	out := logAttributeDiscovery{Attributes: attributes, ScannedStart: start, ScannedEnd: end, Note: note}
	out.ScannedWindow.Start = time.Unix(start, 0).UTC().Format(time.RFC3339)
	out.ScannedWindow.End = time.Unix(end, 0).UTC().Format(time.RFC3339)
	return out
}

func scanLogAttributes(ctx context.Context, in logAttributeScanInput) (logAttributeDiscovery, error) {
	lastStart := in.RequestedEnd
	for i, sliceEnd := 0, in.RequestedEnd; i < maxLogAttributeScanSlices && sliceEnd > in.RequestedStart; i++ {
		sliceStart := max(in.RequestedStart, sliceEnd-int64(utils.MaxLogAttributeLookbackMinutes*60))
		query := cloneURLValues(in.BaseQuery)
		query.Set("start", fmt.Sprintf("%d", sliceStart))
		query.Set("end", fmt.Sprintf("%d", sliceEnd))
		attributes, matched, err := discoverLogAttributes(ctx, in.Client, in.Config, in.Pipeline, sliceStart, sliceEnd, in.Index, query, nil)
		if err != nil {
			return logAttributeDiscovery{}, err
		}
		lastStart = sliceStart
		if matched {
			return newLogAttributeDiscovery(attributes, sliceStart, sliceEnd, ""), nil
		}
		sliceEnd = sliceStart
	}
	note := fmt.Sprintf("No rows matched the pipeline in %s to %s. Discovery scans at most %d minutes per slice and %d slices.",
		time.Unix(lastStart, 0).UTC().Format(time.RFC3339), time.Unix(in.RequestedEnd, 0).UTC().Format(time.RFC3339),
		utils.MaxLogAttributeLookbackMinutes, maxLogAttributeScanSlices)
	return newLogAttributeDiscovery([]LogAttribute{}, lastStart, in.RequestedEnd, note), nil
}

// scanLogLabels lists labels slice by slice like scanLogAttributes, returning
// the first non-empty slice; when none match, it spans every scanned slice.
func scanLogLabels(ctx context.Context, in logScanRequest) ([]string, int64, int64, error) {
	lastStart := in.RequestedEnd
	for i, sliceEnd := 0, in.RequestedEnd; i < maxLogAttributeScanSlices && sliceEnd > in.RequestedStart; i++ {
		sliceStart := max(in.RequestedStart, sliceEnd-int64(utils.MaxLogAttributeLookbackMinutes*60))
		query := cloneURLValues(in.BaseQuery)
		query.Set("start", fmt.Sprintf("%d", sliceStart))
		query.Set("end", fmt.Sprintf("%d", sliceEnd))
		names, err := fetchLogLabels(ctx, in.Client, in.Config, query)
		if err != nil {
			return nil, 0, 0, err
		}
		if len(names) > 0 {
			return names, sliceStart, sliceEnd, nil
		}
		lastStart = sliceStart
		sliceEnd = sliceStart
	}
	return nil, lastStart, in.RequestedEnd, nil
}

func cloneURLValues(in url.Values) url.Values {
	out := make(url.Values, len(in))
	for key, values := range in {
		out[key] = append([]string(nil), values...)
	}
	return out
}
