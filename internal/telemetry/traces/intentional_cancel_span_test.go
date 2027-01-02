package traces

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"last9-mcp/internal/auth"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func setupTracesSpanRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		otel.SetTracerProvider(prev)
		_ = tp.Shutdown(context.Background())
	})
	return recorder
}

func waitForEndedSpans(t *testing.T, recorder *tracetest.SpanRecorder, minCount int) []sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		spans := recorder.Ended()
		if len(spans) >= minCount {
			return spans
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected at least %d ended spans, got %d", minCount, len(recorder.Ended()))
	return nil
}

func TestGetTraces_IntentionalSiblingCancelSpanStatus(t *testing.T) {
	t.Run("SiblingEarlyStopDoesNotSetSpanError", func(t *testing.T) {
		recorder := setupTracesSpanRecorder(t)

		olderStarted := make(chan struct{})
		var olderOnce sync.Once
		release := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 1970-01-01T01:30:00Z in seconds is 5400; the newest chunk has end=5400.
			if r.URL.Query().Get("end") == "5400" {
				select {
				case <-olderStarted:
				case <-time.After(2 * time.Second):
					t.Errorf("timed out waiting for older chunk to start")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(traceAPIResponse(3)))
				return
			}

			olderOnce.Do(func() { close(olderStarted) })
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}))
		defer srv.Close()
		defer close(release)

		handler := NewGetTracesHandler(auth.WrapHTTPClientTracing(srv.Client()), testChunkTracesConfig(srv.URL))
		result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, GetTracesArgs{
			TracejsonQuery: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"ServiceName", ""}}},
			},
			StartTimeISO: "1970-01-01T00:00:00Z",
			EndTimeISO:   "1970-01-01T01:30:00Z",
			Limit:        3,
		})
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if result == nil || result.IsError {
			t.Fatalf("expected non-error tool result, got %+v", result)
		}

		spans := waitForEndedSpans(t, recorder, 2)
		for _, sp := range spans {
			if sp.Status().Code == codes.Error {
				t.Fatalf("expected no STATUS_CODE_ERROR on sibling early-stop, got error on span %q: %s", sp.Name(), sp.Status().Description)
			}
		}
	})

	t.Run("CallerCancelPreservesSpanError", func(t *testing.T) {
		recorder := setupTracesSpanRecorder(t)

		started := make(chan struct{})
		var startedOnce sync.Once
		release := make(chan struct{})

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			startedOnce.Do(func() { close(started) })
			select {
			case <-r.Context().Done():
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}))
		defer srv.Close()
		defer close(release)

		callerCtx, callerCancel := context.WithCancel(context.Background())
		handler := NewGetTracesHandler(auth.WrapHTTPClientTracing(srv.Client()), testChunkTracesConfig(srv.URL))

		type callOutcome struct {
			result *mcp.CallToolResult
			err    error
		}
		outCh := make(chan callOutcome, 1)
		go func() {
			res, _, err := handler(callerCtx, &mcp.CallToolRequest{}, GetTracesArgs{
				TracejsonQuery: []map[string]interface{}{
					{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"ServiceName", ""}}},
				},
				StartTimeISO: "1970-01-01T00:00:00Z",
				EndTimeISO:   "1970-01-01T01:30:00Z",
				Limit:        3,
			})
			outCh <- callOutcome{result: res, err: err}
		}()

		<-started
		callerCancel()

		out := <-outCh
		if out.err == nil && (out.result == nil || !out.result.IsError) {
			t.Fatal("expected error or IsError tool result after caller cancel")
		}

		spans := waitForEndedSpans(t, recorder, 1)
		sawError := false
		for _, sp := range spans {
			if sp.Status().Code == codes.Error {
				sawError = true
				break
			}
		}
		if !sawError {
			t.Fatalf("expected at least one span with STATUS_CODE_ERROR on caller cancel, got %d spans without error", len(spans))
		}
	})
}
