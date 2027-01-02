package traces

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestGetTracesSplitIndexContract(t *testing.T) {
	for _, tc := range []struct {
		name  string
		index float64
	}{
		{"first element", 1}, {"zero index", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage := map[string]any{"type": "transform", "transforms": []any{map[string]any{
				"function": map[string]any{"$split": []any{"SpanName", "/", tc.index}}, "as": []any{"part"},
			}}}
			if tc.index == 0 {
				// Hold every slot: validation must reject before admission, not wait for one.
				for range maxConcurrentGetTraces {
					getTracesSlots <- struct{}{}
				}
				defer func() {
					for range maxConcurrentGetTraces {
						<-getTracesSlots
					}
				}()
				ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
				defer cancel()
				body, err := runTraceContractQuery(t, ctx, stage)
				var pipelineErr *tracePipelineError
				if body != nil || !errors.As(err, &pipelineErr) || pipelineErr.Category() != traceCategoryTransformShape {
					t.Fatalf("want local %s error with zero requests; got request %v, error %v", traceCategoryTransformShape, body != nil, err)
				}
				if ctx.Err() != nil {
					t.Fatalf("zero $split index waited for a slot: %v", ctx.Err())
				}
				return
			}
			body, err := runTraceContractQuery(t, context.Background(), stage)
			if err != nil || body == nil || !reflect.DeepEqual(lastStage(t, body), stage) {
				t.Errorf("valid split was not forwarded intact: body %v, error %v", body, err)
			}
		})
	}
}

func runTraceContractQuery(t *testing.T, ctx context.Context, stage map[string]any) (map[string]any, error) {
	t.Helper()
	rec := &selectBodyRecorder{}
	srv := httptest.NewServer(http.HandlerFunc(rec.handler))
	defer srv.Close()
	result, _, err := NewGetTracesHandler(srv.Client(), testChunkTracesConfig(srv.URL))(ctx, &mcp.CallToolRequest{}, GetTracesArgs{
		TracejsonQuery: []map[string]any{stage},
		StartTimeISO:   "2026-01-01T00:00:00Z", EndTimeISO: "2026-01-01T00:01:00Z",
	})
	if result != nil && result.IsError {
		t.Fatalf("unexpected tool error: %v", result.Content)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	switch len(rec.bodies) {
	case 0:
		return nil, err
	case 1:
		return rec.bodies[0], err
	default:
		t.Fatalf("single-minute query made %d requests", len(rec.bodies))
		return nil, nil
	}
}
