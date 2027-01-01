package changeimpact

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/alerting"
	"last9-mcp/internal/apm"
)

func TestFetchStartedAlerts_ParallelSlicesAndCancel(t *testing.T) {
	t.Run("runs slices concurrently and keeps newest state", func(t *testing.T) {
		var inFlight, peak atomic.Int64
		bothStarted := make(chan struct{})
		olderReturned := make(chan struct{})
		start := time.Unix(1700000000, 0).UTC()
		end := start.Add(120 * time.Minute)
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cur := inFlight.Add(1)
				for {
					p := peak.Load()
					if cur <= p || peak.CompareAndSwap(p, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if cur == 2 {
					close(bothStarted)
				}
				select {
				case <-bothStarted:
				case <-time.After(time.Second):
					t.Errorf("expected 2 concurrent monitor calls")
				}
				ts, _ := strconv.ParseInt(req.URL.Query().Get("timestamp"), 10, 64)
				state := "firing"
				if ts < end.Unix() {
					state = "normal"
					defer close(olderReturned)
				} else {
					<-olderReturned
				}
				body := `{"alert_rules":[{"rule_id":"r1","alert_group_name":"checkout","alerts":[{"state":"` + state + `","since":1700000100,"group_labels":{"service_name":"checkout"}}]}]}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    req,
				}, nil
			}),
		}

		got, err := fetchStartedAlerts(context.Background(), client, benchConfig(), alertScope{
			window: apm.TimeWindow{Start: start, End: end}, services: []string{"checkout"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if peak.Load() != 2 {
			t.Fatalf("peak concurrency = %d, want 2", peak.Load())
		}
		if len(got) != 1 || got[0].State != "firing" {
			t.Fatalf("got %+v, want single alert keeping latest slice state firing", got)
		}
	})

	t.Run("slice failure cancels sibling", func(t *testing.T) {
		var canceled atomic.Int64
		start := time.Unix(1700000000, 0).UTC()
		end := start.Add(120 * time.Minute)
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				ts, _ := strconv.ParseInt(req.URL.Query().Get("timestamp"), 10, 64)
				if ts == end.Unix() {
					return &http.Response{
						StatusCode: http.StatusInternalServerError,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
						Request:    req,
					}, nil
				}
				<-req.Context().Done()
				canceled.Add(1)
				return nil, req.Context().Err()
			}),
		}

		_, err := fetchStartedAlerts(context.Background(), client, benchConfig(), alertScope{
			window: apm.TimeWindow{Start: start, End: end}, services: []string{"checkout"},
		})
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("err = %v, want 500 error", err)
		}
		if canceled.Load() != 1 {
			t.Fatalf("canceled siblings = %d, want 1", canceled.Load())
		}
	})

	t.Run("newest slice error wins when an older slice fails first", func(t *testing.T) {
		start := time.Unix(1700000000, 0).UTC()
		end := start.Add(120 * time.Minute)
		olderFailed := make(chan struct{})
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				status := http.StatusServiceUnavailable
				if ts, _ := strconv.ParseInt(req.URL.Query().Get("timestamp"), 10, 64); ts == end.Unix() {
					<-olderFailed
					if req.Context().Err() != nil {
						t.Error("newest slice was cancelled by an older slice failing")
					}
					status = http.StatusInternalServerError
				} else {
					defer close(olderFailed)
				}
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":"down"}`)),
					Request:    req,
				}, nil
			}),
		}

		_, err := fetchStartedAlerts(context.Background(), client, benchConfig(), alertScope{
			window: apm.TimeWindow{Start: start, End: end}, services: []string{"checkout"},
		})
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("err = %v, want newest slice's 500 error", err)
		}
	})
}

func TestInstanceKey_CanonicalAndCollisionFree(t *testing.T) {
	eq := func(a, b map[string]interface{}) {
		t.Helper()
		ka := instanceKey(alerting.AlertInstance{GroupLabels: a})
		kb := instanceKey(alerting.AlertInstance{GroupLabels: b})
		if ka != kb {
			t.Fatalf("expected equal keys:\n  a=%v -> %q\n  b=%v -> %q", a, ka, b, kb)
		}
	}
	ne := func(a, b map[string]interface{}) {
		t.Helper()
		ka := instanceKey(alerting.AlertInstance{GroupLabels: a})
		kb := instanceKey(alerting.AlertInstance{GroupLabels: b})
		if ka == kb {
			t.Fatalf("expected distinct keys, both %q for a=%v b=%v", ka, a, b)
		}
	}

	eq(map[string]interface{}{"b": "2", "a": "1"}, map[string]interface{}{"a": "1", "b": "2"})
	eq(map[string]interface{}{"m": map[string]interface{}{"y": true, "x": nil}}, map[string]interface{}{"m": map[string]interface{}{"x": nil, "y": true}})
	eq(map[string]interface{}{}, nil)

	ne(map[string]interface{}{"a=b": "c"}, map[string]interface{}{"a": "b=c"})
	ne(map[string]interface{}{"a": "x\x00y"}, map[string]interface{}{"a": "x", "y": ""})
	ne(map[string]interface{}{"a": "1"}, map[string]interface{}{"a": 1})
	ne(map[string]interface{}{"a": 1}, map[string]interface{}{"a": 1.0})
	ne(map[string]interface{}{"a": true}, map[string]interface{}{"a": "true"})
	ne(map[string]interface{}{"a": []interface{}{"x", "y"}}, map[string]interface{}{"a": []interface{}{"xy"}})
	ne(map[string]interface{}{"a": nil}, map[string]interface{}{"a": ""})

	if got := instanceKey(alerting.AlertInstance{LabelHash: "abc"}); got != "hash:abc" {
		t.Fatalf("hash key = %q, want hash:abc", got)
	}
}

func TestMatchService_PriorityCaseAndUnicode(t *testing.T) {
	cases := []struct {
		name        string
		scope       []string
		group       string
		labels      map[string]interface{}
		annotations map[string]interface{}
		want        string
		wantOK      bool
	}{
		{"scope order beats group name", []string{"web", "checkout"}, "checkout", map[string]interface{}{"service": "web"}, nil, "web", true},
		{"group index 0 wins immediately", []string{"checkout", "web"}, "CHECKOUT", map[string]interface{}{"service": "web"}, nil, "checkout", true},
		{"service label overrides annotation", []string{"web"}, "", map[string]interface{}{"service_name": "billing"}, map[string]interface{}{"service": "web"}, "", false},
		{"falls back to annotation without service label", []string{"Web"}, "", map[string]interface{}{"team": "web"}, map[string]interface{}{"service.name": "web"}, "Web", true},
		{"non-string label value", []string{"123"}, "", map[string]interface{}{"service": 123}, nil, "123", true},
		{"unicode fold in candidate", []string{"k"}, "", map[string]interface{}{"service": "\u212a"}, nil, "k", true},
		{"unicode fold in scope", []string{"café"}, "", map[string]interface{}{"service": "CAFÉ"}, nil, "café", true},
		{"empty scope", nil, "checkout", map[string]interface{}{"service": "checkout"}, nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := matchService(alerting.AlertRuleData{AlertGroupName: tc.group}, alerting.AlertInstance{GroupLabels: tc.labels, Annotations: tc.annotations}, tc.scope)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("got (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
