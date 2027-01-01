package logs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/constants"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCompileServiceLogAttributeField(t *testing.T) {
	tests := []struct {
		name    string
		field   string
		want    string
		wantErr string
	}{
		{name: "bracket attribute", field: "attributes['user_id']", want: "attributes['user_id']"},
		{name: "simple name wraps as attribute", field: "user_id", want: "attributes['user_id']"},
		{name: "canonical ServiceName", field: "ServiceName", want: "ServiceName"},
		{name: "double quotes are invalid syntax", field: `attributes["user_id"]`, wantErr: "single quotes"},
		{name: "flat resource_ prefix is invalid syntax", field: "resource_department", wantErr: "resources["},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := compileServiceLogAttributeField(tt.field, "attribute_filters[0].field")
			if tt.wantErr != "" {
				if err == nil {
					t.Fatal("expected syntax error")
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error %q missing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q want %q", got, tt.want)
			}
		})
	}
}

func TestApplyServiceLogsStructuredFilters_CompilesEquality(t *testing.T) {
	base := buildServiceLogsQuery("api", nil, nil)
	extra := []map[string]interface{}{
		{"$eq": []interface{}{"attributes['user_id']", "abc"}},
	}
	got, err := applyServiceLogsStructuredFilters(base, extra, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if !strings.Contains(s, `attributes['user_id']`) || !strings.Contains(s, `"abc"`) {
		t.Fatalf("compiled filter missing attribute equality: %s", s)
	}
	if strings.Contains(s, `"type":"parse"`) {
		t.Fatalf("indexed attribute filter must not add parse: %s", s)
	}
}

func TestApplyServiceLogsStructuredFilters_MissingAndIsError(t *testing.T) {
	_, err := applyServiceLogsStructuredFilters(nil, []map[string]interface{}{
		{"$eq": []interface{}{"attributes['status_code']", "500"}},
	}, nil)
	if err == nil {
		t.Fatal("expected error when filters cannot be applied")
	}
}

func TestIsHTTPStatusLikeAttributeRejectsJobStatusCode(t *testing.T) {
	cases := []struct {
		name string
		attr LogAttribute
		want bool
	}{
		{name: "bare status_code", attr: LogAttribute{Name: "status_code", FilterField: "attributes['status_code']"}, want: true},
		{name: "http.status_code", attr: LogAttribute{Name: "http.status_code", FilterField: "attributes['http.status_code']"}, want: true},
		{name: "job_status_code", attr: LogAttribute{Name: "job_status_code", FilterField: "attributes['job_status_code']"}, want: false},
		{name: "job.status_code", attr: LogAttribute{Name: "job.status_code", FilterField: "attributes['job.status_code']"}, want: false},
		{name: "db.status_code", attr: LogAttribute{Name: "db.status_code", FilterField: "attributes['db.status_code']"}, want: false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := isHTTPStatusLikeAttribute(tt.attr); got != tt.want {
				t.Fatalf("isHTTPStatusLikeAttribute(%q) = %v, want %v", tt.attr.Name, got, tt.want)
			}
		})
	}
}

func TestGetServiceLogs_HTTP5xxUsesDiscoveredField(t *testing.T) {
	var queryRangeHits atomic.Int32
	var capturedPipeline string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, constants.EndpointLogsSeries):
			_, _ = w.Write([]byte(`{"status":"success","data":[{"service":"checkout","status_code":"500"}]}`))
		case r.URL.Path == constants.EndpointLogsQueryRange:
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"groupby"`) {
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"outcome":"500","count":"1"}}]}}`))
				return
			}
			if strings.Contains(string(raw), `"$regex"`) {
				queryRangeHits.Add(1)
				capturedPipeline = string(raw)
			}
			_, _ = w.Write([]byte(streamsAPIResponse([]logValue{{Timestamp: "1000000000", Message: "boom"}})))
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
		}
	}))
	t.Cleanup(server.Close)

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "checkout",
		Env:             "production",
		LookbackMinutes: 5,
		HTTPStatusClass: "5xx",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if queryRangeHits.Load() < 1 {
		t.Fatal("expected query_range after successful status-field discovery")
	}
	if !strings.Contains(capturedPipeline, `attributes['status_code']`) {
		t.Fatalf("compiled pipeline missing discovered status field: %s", capturedPipeline)
	}
	if !strings.Contains(capturedPipeline, `"$regex"`) || !strings.Contains(capturedPipeline, `"^5"`) {
		t.Fatalf("compiled pipeline missing 5xx regex: %s", capturedPipeline)
	}
	if !strings.Contains(capturedPipeline, `"checkout"`) {
		t.Fatalf("compiled pipeline missing service filter: %s", capturedPipeline)
	}

	payload := parseServiceLogsToolResult(t, result)
	if payload["count"] != float64(1) {
		t.Fatalf("expected 1 log, got %#v", payload["count"])
	}
	if payload["http_status_field"] != "attributes['status_code']" {
		t.Fatalf("expected discovered http_status_field in response, got %#v", payload["http_status_field"])
	}
}

func TestHTTPStatusDiscoveryWindow(t *testing.T) {
	end := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	earlier := end.Add(-12 * time.Hour)
	for _, tc := range []struct {
		name                 string
		discovery            time.Duration
		wantStart, wantEnd   time.Time
		wantEarlierUnchecked bool
	}{
		// Discovery stops at the slice holding the candidate, so the rejection
		// diagnostic reports that slice and warns about older logs.
		{"clipped", 24 * time.Hour, earlier, earlier.Add(time.Hour), true},
		{"short", 15 * time.Minute, end.Add(-15 * time.Minute), end, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := end.Add(-tc.discovery)
			var seriesCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				q := r.URL.Query()
				from, err := strconv.ParseInt(q.Get("start"), 10, 64)
				to, endErr := strconv.ParseInt(q.Get("end"), 10, 64)
				rawBody, _ := io.ReadAll(r.Body)
				isAggregateVerify := r.URL.Path == constants.EndpointLogsQueryRange && strings.Contains(string(rawBody), `"groupby"`)
				if err != nil || endErr != nil || from < start.Unix() || to > end.Unix() || from >= to || (!isAggregateVerify && to-from > int64(time.Hour.Seconds())) {
					t.Errorf("discovery bounds = %s to %s, want slice within %s to %s", q.Get("start"), q.Get("end"), start, end)
				}
				if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
					seriesCalls.Add(1)
					if from <= earlier.Unix() && earlier.Unix() <= to {
						io.WriteString(w, `{"status":"success","data":[{"status_code":"404"}]}`)
					} else {
						io.WriteString(w, `{"status":"success","data":[]}`)
					}
					return
				}
				io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
			}))
			defer server.Close()
			_, _, err := resolveHTTPStatusField(context.Background(), server.Client(), testLogsConfig(server.URL), GetServiceLogsArgs{ServiceName: "example"}, start, end, "")
			if err == nil || seriesCalls.Load() == 0 {
				t.Fatalf("expected unsuccessful discovery after checking series, got %v", err)
			}
			for _, want := range []string{"from " + tc.wantStart.Format(time.RFC3339) + " to " + tc.wantEnd.Format(time.RFC3339), "http_status_field", "raw sample", "parse"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in %q", want, err)
				}
			}
			if strings.Contains(err.Error(), "Earlier logs in the requested window were not checked") != tc.wantEarlierUnchecked {
				t.Errorf("unexpected coverage message: %s", err)
			}
		})
	}
}

func TestGetServiceLogs_AmbiguousStatusFieldsMakeZeroQueryRange(t *testing.T) {
	var queryRangeHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == constants.EndpointLogsQueryRange {
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"$regex"`) {
				queryRangeHits.Add(1)
			}
		}
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			_, _ = w.Write([]byte(`{"status":"success","data":[{"http.status_code":"500","http_status_code":"500"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
	}))
	t.Cleanup(server.Close)

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "checkout",
		LookbackMinutes: 5,
		HTTPStatusClass: "5xx",
	})
	if err == nil {
		t.Fatal("expected tool error asking for http_status_field")
	}
	if !strings.Contains(err.Error(), "http_status_field") {
		t.Fatalf("error should ask for http_status_field, got %v", err)
	}
	if got := queryRangeHits.Load(); got != 0 {
		t.Fatalf("ambiguous discovery made %d query_range calls, want 0", got)
	}
}

func TestResolveHTTPStatusFieldVerifiesObservedValues(t *testing.T) {
	mixedStatusValues := make([]string, 0, 43)
	for code := 100; code < 135; code++ {
		mixedStatusValues = append(mixedStatusValues, strconv.Itoa(code))
	}
	for sentinel := 0; sentinel < 8; sentinel++ {
		mixedStatusValues = append(mixedStatusValues, strconv.Itoa(sentinel))
	}
	tests := []struct {
		name       string
		series     string
		outcomes   map[string][]string
		wantField  string
		wantReject string
	}{
		{
			name:       "rejects non-status values",
			series:     `{"status":"success","data":[{"status":"ok"},{"status":"error"}]}`,
			outcomes:   map[string][]string{"status": {"ok", "error"}},
			wantReject: "attributes['status']",
		},
		{
			name:       "rejects padded status codes",
			series:     `{"status":"success","data":[{"status":" 503"}]}`,
			outcomes:   map[string][]string{"status": {" 503"}},
			wantReject: "attributes['status']",
		},
		{
			name:      "accepts status codes",
			series:    `{"status":"success","data":[{"status":"200"},{"status":"503"}]}`,
			outcomes:  map[string][]string{"status": {"200", "503"}},
			wantField: "attributes['status']",
		},
		{
			name:      "accepts status codes with minority sentinel values",
			series:    `{"status":"success","data":[{"status":"404"},{"status":"0"}]}`,
			outcomes:  map[string][]string{"status": mixedStatusValues},
			wantField: "attributes['status']",
		},
		{
			name:      "chooses verified http field",
			series:    `{"status":"success","data":[{"status":"ok","http.status_code":"503"}]}`,
			outcomes:  map[string][]string{"status": {"ok"}, "http.status_code": {"503"}},
			wantField: "attributes['http.status_code']",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httpStatusDiscoveryServer(t, tt.series, tt.outcomes)
			defer server.Close()
			end := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
			field, _, err := resolveHTTPStatusField(context.Background(), server.Client(), testLogsConfig(server.URL), GetServiceLogsArgs{ServiceName: "checkout"}, end.Add(-5*time.Minute), end, "")
			if tt.wantReject != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantReject) {
					t.Fatalf("expected rejected candidate diagnostic, got field=%q err=%v", field, err)
				}
				for _, want := range []string{"exact three-digit 100-599", "Sentinel values", "bypass value verification"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("rejection diagnostic %q missing %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveHTTPStatusField: %v", err)
			}
			if field != tt.wantField {
				t.Fatalf("field = %q, want %q", field, tt.wantField)
			}
		})
	}
}

func TestPredominantlyHTTPStatusCodes(t *testing.T) {
	tests := []struct {
		name   string
		counts map[string]int64
		want   bool
	}{
		{name: "status majority with sentinel", counts: map[string]int64{"404": 34, "502": 1, "0": 8}, want: true},
		{name: "missing field values are excluded", counts: map[string]int64{"": 1000, "404": 1}, want: true},
		{name: "status tied with non-status", counts: map[string]int64{"503": 1, "ok": 1}, want: false},
		{name: "padded status only", counts: map[string]int64{" 503": 3}, want: false},
		{name: "empty", counts: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := predominantlyHTTPStatusCodes(tt.counts); got != tt.want {
				t.Fatalf("predominantlyHTTPStatusCodes(%v) = %v, want %v", tt.counts, got, tt.want)
			}
		})
	}
}

func TestResolveHTTPStatusFieldBoundsCandidateVerificationRequests(t *testing.T) {
	const candidateCount = 64
	fields := make(map[string]string, candidateCount)
	for i := 0; i < candidateCount; i++ {
		fields["http_status_"+strconv.Itoa(i)] = "500"
	}
	seriesJSON, err := json.Marshal(map[string]any{"status": "success", "data": []map[string]string{fields}})
	if err != nil {
		t.Fatal(err)
	}
	var aggregateCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			_, _ = w.Write(seriesJSON)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"groupby"`) {
			aggregateCalls.Add(1)
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"outcome":"500","count":"1"}}]}}`)
		}
	}))
	defer server.Close()

	end := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	_, _, err = resolveHTTPStatusField(context.Background(), server.Client(), testLogsConfig(server.URL), GetServiceLogsArgs{ServiceName: "checkout"}, end.Add(-5*time.Minute), end, "")
	if err == nil || !strings.Contains(err.Error(), "candidate verification limit") {
		t.Fatalf("expected ambiguity error, got %v", err)
	}
	if got := aggregateCalls.Load(); got > 8 {
		t.Fatalf("verified %d candidates for one request; want at most 8", got)
	}
}

func TestResolveHTTPStatusFieldDoesNotSelectGenericCandidateBeforeCheckingHTTPNames(t *testing.T) {
	fields := map[string]string{"status": "503"}
	outcomes := map[string][]string{"status": {"503"}}
	for i := 0; i < maxHTTPStatusCandidates; i++ {
		name := "http_status_" + strconv.Itoa(i)
		value := "ok"
		if i == maxHTTPStatusCandidates-1 {
			value = "503"
		}
		fields[name] = value
		outcomes[name] = []string{value}
	}
	seriesJSON, err := json.Marshal(map[string]any{"status": "success", "data": []map[string]string{fields}})
	if err != nil {
		t.Fatal(err)
	}
	server := httpStatusDiscoveryServer(t, string(seriesJSON), outcomes)
	defer server.Close()

	end := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	field, _, err := resolveHTTPStatusField(context.Background(), server.Client(), testLogsConfig(server.URL), GetServiceLogsArgs{ServiceName: "checkout"}, end.Add(-5*time.Minute), end, "")
	if err == nil || !strings.Contains(err.Error(), "candidate verification limit") {
		t.Fatalf("expected cap-exhausted ambiguity, got field=%q err=%v", field, err)
	}
	if field == "attributes['status']" {
		t.Fatalf("selected lower-ranked field %q before checking every HTTP-specific candidate", field)
	}
}

func TestResolveHTTPStatusFieldSelectsGenericCandidateAfterCheckingHTTPNames(t *testing.T) {
	fields := map[string]string{"status": "503"}
	outcomes := map[string][]string{"status": {"503"}}
	for i := 0; i < maxHTTPStatusCandidates-1; i++ {
		name := "http_status_" + strconv.Itoa(i)
		fields[name] = "ok"
		outcomes[name] = []string{"ok"}
	}
	seriesJSON, err := json.Marshal(map[string]any{"status": "success", "data": []map[string]string{fields}})
	if err != nil {
		t.Fatal(err)
	}
	server := httpStatusDiscoveryServer(t, string(seriesJSON), outcomes)
	defer server.Close()

	end := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	field, _, err := resolveHTTPStatusField(context.Background(), server.Client(), testLogsConfig(server.URL), GetServiceLogsArgs{ServiceName: "checkout"}, end.Add(-5*time.Minute), end, "")
	if err != nil {
		t.Fatalf("resolveHTTPStatusField: %v", err)
	}
	if field != "attributes['status']" {
		t.Fatalf("field = %q, want attributes['status']", field)
	}
}

func TestGetServiceLogs_AutoSelectedStatusFieldEmptyResultHasOverrideHint(t *testing.T) {
	server := httpStatusDiscoveryServer(t, `{"status":"success","data":[{"http.status_code":"503"}]}`, map[string][]string{"http.status_code": {"503"}})
	defer server.Close()

	result, _, err := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName: "checkout", LookbackMinutes: 5, HTTPStatusClass: "5xx",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	payload := parseServiceLogsToolResult(t, result)
	hint, _ := payload["hint"].(string)
	for _, want := range []string{"auto-selected", "http_status_field", "get_logs", "parse"} {
		if !strings.Contains(hint, want) {
			t.Errorf("hint %q missing %q", hint, want)
		}
	}
}

func TestGetServiceLogsStatusVerificationPreservesUpstreamError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			_, _ = w.Write([]byte(`{"status":"success","data":[{"status_code":"503"}]}`))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"temporarily unavailable"}`))
	}))
	t.Cleanup(server.Close)

	_, _, err := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))(
		context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
			ServiceName: "checkout", LookbackMinutes: 5, HTTPStatusClass: "5xx",
		},
	)
	if err == nil {
		t.Fatal("expected the upstream query failure")
	}
	if strings.Contains(err.Error(), "no HTTP status field found") {
		t.Fatalf("verification failure was misreported as an invalid field: %v", err)
	}
	if !strings.Contains(err.Error(), "failed to fetch service logs") {
		t.Fatalf("expected the normal upstream fetch error, got: %v", err)
	}
}

func httpStatusDiscoveryServer(t *testing.T, series string, outcomes map[string][]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			_, _ = io.WriteString(w, series)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		for field, values := range outcomes {
			if strings.Contains(string(raw), `"groupby":{"attributes['`+field+`']":"outcome"}`) {
				rows := make([]string, 0, len(values))
				for _, value := range values {
					rows = append(rows, `{"metric":{"outcome":`+strconv.Quote(value)+`,"count":"1"}}`)
				}
				_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[`+strings.Join(rows, ",")+`]}}`)
				return
			}
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
	}))
}

func TestServiceLogsKeepsResourceBodyStatusAmbiguity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			_, _ = io.WriteString(w, `{"status":"success","data":[{"service":"checkout","resource_http_status_code":"200"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"groupby"`) {
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"outcome":"500","count":"1"}}]}}`)
			return
		}
		_, _ = io.WriteString(w, streamsAPIResponse([]logValue{{Timestamp: "1", Message: `{"resource_http_status_code":500}`}}))
	}))
	defer server.Close()

	result, _, err := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "checkout",
		LookbackMinutes: 5,
		HTTPStatusClass: "5xx",
	})
	if err == nil {
		t.Fatalf("expected ambiguity instead of silently choosing one status field; result=%+v", parseServiceLogsToolResult(t, result))
	}
	if !strings.Contains(err.Error(), "multiple HTTP status fields") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestGetServiceLogs_InvalidAttributeSyntaxMakesZeroUpstream(t *testing.T) {
	const uuid = "11111111-2222-3333-4444-555555555555"
	tests := []struct {
		name             string
		index            string
		settingsPath     string
		settingsResponse string
	}{
		{
			name:             "physical ID prefix",
			index:            "physical:physical-1",
			settingsPath:     "/logs_settings/physical_indexes",
			settingsResponse: `{"properties":[{"id":"physical-1","name":"archive-prod"}]}`,
		},
		{
			name:             "rehydration ID prefix",
			index:            "rehydration:rehyd-1",
			settingsPath:     "/logs_settings/rehydration",
			settingsResponse: `{"properties":[{"id":"rehyd-1","block_name":"archive-prod","status":"success"}]}`,
		},
		{
			name:             "UUID-shaped physical qualified form",
			index:            "physical_index:" + uuid,
			settingsPath:     "/logs_settings/physical_indexes",
			settingsResponse: `{"properties":[{"id":"` + uuid + `","name":"archive-prod"}]}`,
		},
		{
			name:             "UUID-shaped rehydration qualified form",
			index:            "rehydration_index:" + uuid,
			settingsPath:     "/logs_settings/rehydration",
			settingsResponse: `{"properties":[{"id":"` + uuid + `","block_name":"archive-prod","status":"success"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests, settingsRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == tt.settingsPath {
					settingsRequests.Add(1)
					_, _ = io.WriteString(w, tt.settingsResponse)
					return
				}
				_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[]}}`)
			}))
			t.Cleanup(server.Close)

			handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
			_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:     "checkout",
				LookbackMinutes: 5,
				Index:           tt.index,
				AttributeFilters: []ServiceLogAttributeFilter{
					{Field: `attributes["user_id"]`, Value: "abc"},
				},
			})
			if err == nil {
				t.Fatal("expected local syntax error")
			}
			if !strings.Contains(err.Error(), "single quotes") {
				t.Fatalf("error %v should mention single quotes", err)
			}
			if got := requests.Load(); got != 0 {
				t.Fatalf("invalid syntax made %d upstream requests, want 0", got)
			}

			_, _, err = handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
				ServiceName:     "checkout",
				LookbackMinutes: 5,
				Index:           tt.index,
				AttributeFilters: []ServiceLogAttributeFilter{
					{Field: `attributes['user_id']`, Value: "abc"},
				},
			})
			if err != nil {
				t.Fatalf("valid control returned error: %v", err)
			}
			if got := settingsRequests.Load(); got != 1 {
				t.Fatalf("valid control made %d settings requests, want 1", got)
			}
		})
	}
}

func TestGetServiceLogs_ExplicitStatusFieldSkipsDiscovery(t *testing.T) {
	var seriesHits, queryRangeHits atomic.Int32
	var capturedPipeline string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, constants.EndpointLogsSeries) {
			seriesHits.Add(1)
			_, _ = w.Write([]byte(`{"status":"success","data":[]}`))
			return
		}
		if r.URL.Path == constants.EndpointLogsQueryRange {
			queryRangeHits.Add(1)
			raw, _ := io.ReadAll(r.Body)
			capturedPipeline = string(raw)
			_, _ = w.Write([]byte(streamsAPIResponse([]logValue{{Timestamp: "1", Message: "ok"}})))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
	}))
	t.Cleanup(server.Close)

	handler := NewGetServiceLogsHandler(server.Client(), testLogsConfig(server.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetServiceLogsArgs{
		ServiceName:     "checkout",
		LookbackMinutes: 5,
		HTTPStatusCode:  "401",
		HTTPStatusField: "attributes['http.status_code']",
	})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	if got := seriesHits.Load(); got != 0 {
		t.Fatalf("explicit field should skip series discovery, got %d", got)
	}
	if queryRangeHits.Load() < 1 {
		t.Fatal("expected query_range")
	}
	if !strings.Contains(capturedPipeline, `attributes['http.status_code']`) || !strings.Contains(capturedPipeline, `"401"`) {
		t.Fatalf("pipeline missing explicit 401 filter: %s", capturedPipeline)
	}
}

func parseServiceLogsToolResult(t *testing.T, result *mcp.CallToolResult) map[string]any {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		t.Fatal("expected tool content")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text content, got %T", result.Content[0])
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatalf("parse result: %v", err)
	}
	return payload
}
