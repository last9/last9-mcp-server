package traces

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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

func TestQueryRangeRejectsAMissingDataObject(t *testing.T) {
	c := waterfallTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	})
	if _, err := QueryRange(context.Background(), c, QueryRangeInput{Start: 1, End: 2, Limit: 1}); err == nil || !strings.Contains(err.Error(), "missing data") {
		t.Fatalf("err = %v, want a missing-data error rather than zero rows", err)
	}
}
