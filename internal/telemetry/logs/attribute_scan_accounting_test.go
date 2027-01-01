package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/constants"
	"last9-mcp/internal/telemetry/guardrail"
	"last9-mcp/internal/telemetry/guardrail/guardrailtest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// discoveryScanServer estimates the requested query at 100 bytes and the
// broader attribute-discovery sample (the pipeline without the host filter) at
// sampleBytes, recording the pipeline of every estimate and log query.
type discoveryScanServer struct {
	*httptest.Server
	mu              sync.Mutex
	estimates       []string
	queries         []string
	sampleEstimates []string
	samples         []string
}

func newDiscoveryScanServer(t *testing.T, sampleBytes int) *discoveryScanServer {
	t.Helper()
	s := &discoveryScanServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Pipeline json.RawMessage `json:"pipeline"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		pipeline := string(body.Pipeline)
		sample := !strings.Contains(pipeline, "host")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/estimate"):
			s.estimates = append(s.estimates, pipeline)
			cost := 100
			if sample {
				s.sampleEstimates = append(s.sampleEstimates, pipeline)
				cost = sampleBytes
			}
			fmt.Fprintf(w, `{"data":{"bytes":%d,"scoped":true}}`, cost)
		case r.URL.Path == constants.EndpointLogsSeries:
			_, _ = io.WriteString(w, `{"status":"success","data":[{"service":"checkout","host":"api-1"}]}`)
		case r.URL.Path == constants.EndpointLogsQueryRange:
			s.queries = append(s.queries, pipeline)
			if sample {
				s.samples = append(s.samples, pipeline)
			}
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"host":"api-1"},"values":[["1796187600000000000","plain log line"]]}]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *discoveryScanServer) counts() (estimates, queries, sampleEstimates, samples int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.estimates), len(s.queries), len(s.sampleEstimates), len(s.samples)
}

// hostFilterArgs filters on an unparsed attribute, so get_logs first samples the
// service's logs to check the attribute exists.
func hostFilterArgs() GetLogsArgs {
	end := time.Now().Add(-time.Minute).UTC()
	return GetLogsArgs{
		LogjsonQuery: []map[string]interface{}{{"type": "filter", "query": map[string]interface{}{"$and": []interface{}{
			map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}},
			map[string]interface{}{"$eq": []interface{}{"attributes['host']", "api-1"}},
		}}}},
		StartTimeISO: end.Add(-5 * time.Minute).Format(time.RFC3339),
		EndTimeISO:   end.Format(time.RFC3339),
		Limit:        50,
	}
}

func TestAttributeDiscoverySampleIsAdmitted(t *testing.T) {
	tests := []struct {
		mode        string
		sampleBytes int
		wantSamples int
		wantHint    string
	}{
		{mode: guardrail.ModeOff, sampleBytes: 6000, wantSamples: 1},
		{mode: guardrail.ModeShadow, sampleBytes: 6000, wantSamples: 1, wantHint: "query_guardrail[scan_budget_exceeded] would be rejected in enforce mode"},
		{mode: guardrail.ModeEnforce, sampleBytes: 100, wantSamples: 1},
		{mode: guardrail.ModeEnforce, sampleBytes: 6000, wantSamples: 0, wantHint: "query_guardrail[scan_budget_exceeded] attribute discovery skipped its log sample"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s/sample_%d", tt.mode, tt.sampleBytes), func(t *testing.T) {
			s := newDiscoveryScanServer(t, tt.sampleBytes)
			result, _, err := NewGetLogsHandler(s.Client(), guardrailConfig(s.URL, tt.mode))(context.Background(), &mcp.CallToolRequest{}, hostFilterArgs())
			if err != nil {
				t.Fatalf("handler returned error: %v", err)
			}
			if result.IsError {
				t.Fatalf("result is an error: %+v", result.Content)
			}
			estimates, queries, sampleEstimates, samples := s.counts()
			if samples != tt.wantSamples {
				t.Fatalf("samples = %d, want %d", samples, tt.wantSamples)
			}
			if queries != samples+1 {
				t.Fatalf("queries = %d, want the requested query plus %d samples", queries, samples)
			}
			if tt.mode == guardrail.ModeOff {
				if estimates != 0 {
					t.Fatalf("off mode made %d estimate calls", estimates)
				}
				return
			}
			if sampleEstimates != 1 || estimates != 2 {
				t.Fatalf("estimates = %d (sample %d), want the requested query and the sample", estimates, sampleEstimates)
			}
			if samples == 1 && s.samples[0] != s.sampleEstimates[0] {
				t.Fatalf("sample ran %s but estimated %s", s.samples[0], s.sampleEstimates[0])
			}
			if tt.wantHint != "" && guardrailtest.EnvelopeHint(t, result, tt.wantHint) == "" {
				t.Fatalf("no envelope hint starting %q", tt.wantHint)
			}
		})
	}
}

func TestAttributeDiscoveryCacheHitAdmitsNoSample(t *testing.T) {
	s := newDiscoveryScanServer(t, 100)
	handler := NewGetLogsHandler(s.Client(), guardrailConfig(s.URL, guardrail.ModeEnforce))
	for range 2 {
		if _, _, err := handler(context.Background(), &mcp.CallToolRequest{}, hostFilterArgs()); err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
	}
	estimates, queries, sampleEstimates, samples := s.counts()
	if sampleEstimates != 1 || samples != 1 {
		t.Fatalf("sample estimates = %d, samples = %d; a warm cache must not estimate or run another sample", sampleEstimates, samples)
	}
	if estimates != 3 || queries != 3 {
		t.Fatalf("estimates = %d, queries = %d; want two requested queries plus one sample each", estimates, queries)
	}
}
