package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func setupTestTracerProvider(t *testing.T) *tracetest.SpanRecorder {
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

func singleEndedSpan(t *testing.T, recorder *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		spans := recorder.Ended()
		if len(spans) == 1 {
			return spans[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("expected 1 ended span, got %d", len(recorder.Ended()))
	return nil
}

func TestWrapHTTPClientTracing_IntentionalCancelDuringRoundTrip(t *testing.T) {
	recorder := setupTestTracerProvider(t)

	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := WrapHTTPClientTracing(srv.Client())
	ctx, cancel := WithIntentionalCancel(context.Background())

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		resp, doErr := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		errCh <- doErr
	}()

	<-started
	cancel()

	doErr := <-errCh
	srv.Close()
	if !errors.Is(doErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", doErr)
	}

	span := singleEndedSpan(t, recorder)
	if span.Status().Code == codes.Error {
		t.Fatalf("expected non-error span status on intentional cancel, got %v (%q)", span.Status().Code, span.Status().Description)
	}
}

func TestWrapHTTPClientTracing_IntentionalCancelDuringBodyRead(t *testing.T) {
	recorder := setupTestTracerProvider(t)

	partialSent := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(partialSent)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := WrapHTTPClientTracing(srv.Client())
	ctx, cancel := WithIntentionalCancel(context.Background())

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do: %v", err)
	}

	readErrCh := make(chan error, 1)
	go func() {
		_, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		readErrCh <- readErr
	}()

	<-partialSent
	cancel()

	readErr := <-readErrCh
	srv.Close()
	if !errors.Is(readErr, context.Canceled) {
		t.Fatalf("expected context.Canceled during body read, got %v", readErr)
	}

	span := singleEndedSpan(t, recorder)
	if span.Status().Code == codes.Error {
		t.Fatalf("expected non-error span status on intentional body-read cancel, got %v (%q)", span.Status().Code, span.Status().Description)
	}
}

func TestWrapHTTPClientTracing_PreservesRealCallerCancel(t *testing.T) {
	recorder := setupTestTracerProvider(t)

	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := WrapHTTPClientTracing(srv.Client())
	callerCtx, callerCancel := context.WithCancel(context.Background())
	// Even when wrapped inside WithIntentionalCancel whose defer runs later,
	// the parent's cancellation cause must win and preserve STATUS_CODE_ERROR.
	childCtx, intentionalStop := WithIntentionalCancel(callerCtx)
	defer intentionalStop()

	req, err := http.NewRequestWithContext(childCtx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		resp, doErr := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		errCh <- doErr
	}()

	<-started
	callerCancel()

	doErr := <-errCh
	srv.Close()
	if !errors.Is(doErr, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", doErr)
	}

	span := singleEndedSpan(t, recorder)
	if span.Status().Code != codes.Error {
		t.Fatalf("expected STATUS_CODE_ERROR on real caller cancel, got %v (%q)", span.Status().Code, span.Status().Description)
	}
}

func TestWrapHTTPClientTracing_PreservesDeadlineExceeded(t *testing.T) {
	recorder := setupTestTracerProvider(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	client := WrapHTTPClientTracing(srv.Client())
	parentCtx, intentionalStop := WithIntentionalCancel(context.Background())
	defer intentionalStop()

	deadlineCtx, cancelDeadline := context.WithTimeout(parentCtx, 25*time.Millisecond)
	defer cancelDeadline()

	req, err := http.NewRequestWithContext(deadlineCtx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	resp, doErr := client.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	srv.Close()
	if !errors.Is(doErr, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", doErr)
	}

	span := singleEndedSpan(t, recorder)
	if span.Status().Code != codes.Error {
		t.Fatalf("expected STATUS_CODE_ERROR on deadline exceeded, got %v (%q)", span.Status().Code, span.Status().Description)
	}
}

func TestWrapHTTPClientTracing_PreservesClientTimeout(t *testing.T) {
	recorder := setupTestTracerProvider(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	rawClient := srv.Client()
	rawClient.Timeout = 25 * time.Millisecond
	client := WrapHTTPClientTracing(rawClient)

	ctx, intentionalStop := WithIntentionalCancel(context.Background())
	defer intentionalStop()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatalf("NewRequestWithContext: %v", err)
	}

	resp, doErr := client.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	srv.Close()
	if doErr == nil {
		t.Fatal("expected timeout error, got nil")
	}

	span := singleEndedSpan(t, recorder)
	if span.Status().Code != codes.Error {
		t.Fatalf("expected STATUS_CODE_ERROR on client timeout, got %v (%q)", span.Status().Code, span.Status().Description)
	}
}

func TestWrapHTTPClientTracing_PreservesUpstreamHTTPErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			recorder := setupTestTracerProvider(t)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer srv.Close()

			client := WrapHTTPClientTracing(srv.Client())
			ctx, intentionalStop := WithIntentionalCancel(context.Background())
			defer intentionalStop()

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
			if err != nil {
				t.Fatalf("NewRequestWithContext: %v", err)
			}

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("client.Do: %v", err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()

			span := singleEndedSpan(t, recorder)
			if span.Status().Code != codes.Error {
				t.Fatalf("expected STATUS_CODE_ERROR for HTTP %d, got %v (%q)", status, span.Status().Code, span.Status().Description)
			}
		})
	}
}
