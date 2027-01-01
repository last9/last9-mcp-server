package traces

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestQueryRangeRequestAndRows(t *testing.T) {
	var got *http.Request
	var body map[string]any
	c := waterfallTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("body: %v", err)
		}
		_, _ = io.WriteString(w, `{"data":{"result":[{"metric":{"p75":3096,"vital":"Web Vital - LCP"},"values":[]},{"SpanName":"View","TraceId":"abc"}]}}`)
	})

	pipeline := []map[string]any{{"type": "filter"}}
	rows, err := QueryRange(context.Background(), c, QueryRangeInput{Pipeline: pipeline, Start: 100, End: 200, Limit: 7})
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/cat/api/traces/v2/query_range/json" {
		t.Errorf("request = %s %s", got.Method, got.URL)
	}
	for key, want := range map[string]string{"start": "100", "end": "200", "limit": "7", "region": "ap-south-1", "direction": "backward", "order": "Timestamp"} {
		if got.URL.Query().Get(key) != want {
			t.Errorf("query %s = %q, want %q", key, got.URL.Query().Get(key), want)
		}
	}
	if _, ok := body["pipeline"].([]any); !ok {
		t.Errorf("body = %v, want the pipeline under \"pipeline\"", body)
	}
	if len(rows) != 2 || rows[0].Metric["p75"] != 3096.0 || rows[1].Metric != nil || !strings.Contains(string(rows[1].Raw), `"TraceId":"abc"`) {
		t.Errorf("rows = %+v", rows)
	}
}

func TestQueryRangeOrderOption(t *testing.T) {
	var (
		mu         sync.Mutex
		gotOrders  []string
	)
	c := waterfallTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotOrders = append(gotOrders, r.URL.Query().Get("order"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"result":[]}}`)
	})

	if _, err := QueryRange(context.Background(), c, QueryRangeInput{Start: 1, End: 2, Limit: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := QueryRange(context.Background(), c, QueryRangeInput{Start: 1, End: 2, Limit: 5, Order: "Duration"}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotOrders) != 2 || gotOrders[0] != "Timestamp" || gotOrders[1] != "Duration" {
		t.Fatalf("gotOrders = %v, want [Timestamp Duration]", gotOrders)
	}
}

func TestQueryRangeRejectsAMissingDataObject(t *testing.T) {
	c := waterfallTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	if _, err := QueryRange(context.Background(), c, QueryRangeInput{Start: 1, End: 2, Limit: 1}); err == nil || !strings.Contains(err.Error(), "missing data") {
		t.Fatalf("err = %v, want a missing-data error rather than zero rows", err)
	}
}

func TestQueryRangeRowMetricDetectionEdgeCases(t *testing.T) {
	cases := []struct {
		name       string
		raw        string
		wantMetric float64
		hasMetric  bool
		wantErr    bool
	}{
		{
			name:      "nested_metric_in_attributes",
			raw:       `{"SpanName":"GET","attributes":{"metric":"not-top-level"},"events":[{"metric":{"fake":1}}]}`,
			hasMetric: false,
		},
		{
			name:      "metric_value_string_literal",
			raw:       `{"SpanName":"\"metric\":{\"x\":1}","TraceId":"abc"}`,
			hasMetric: false,
		},
		{
			name:      "metric_prefix_key",
			raw:       `{"metric_name":"latency"}`,
			hasMetric: false,
		},
		{
			name:       "top_level_metric_case_insensitive",
			raw:        `{"Metric":{"p95":123}}`,
			hasMetric:  true,
			wantMetric: 123,
		},
		{
			name:       "top_level_metric_unicode_escaped",
			raw:        `{"\u006detric":{"p95":456}}`,
			hasMetric:  true,
			wantMetric: 456,
		},
		{
			name:      "null_row",
			raw:       `null`,
			hasMetric: false,
		},
		{
			name:      "empty_object",
			raw:       `{}`,
			hasMetric: false,
		},
		{
			name:    "non_object_array",
			raw:     `[1,2]`,
			wantErr: true,
		},
		{
			name:    "non_object_string",
			raw:     `"oops"`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := QueryRangeRow{Metric: map[string]any{"stale": true}}
			err := json.Unmarshal([]byte(tc.raw), &row)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", row)
				}
				return
			}
			if err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if (row.Metric != nil) != tc.hasMetric {
				t.Fatalf("Metric = %#v, want hasMetric=%v", row.Metric, tc.hasMetric)
			}
			if tc.hasMetric && row.Metric["p95"] != tc.wantMetric {
				t.Fatalf("Metric[p95] = %#v, want %v", row.Metric["p95"], tc.wantMetric)
			}
			if string(row.Raw) != tc.raw {
				t.Fatalf("Raw = %q, want %q", string(row.Raw), tc.raw)
			}
		})
	}
}
