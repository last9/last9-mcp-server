package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// ErrIntentionalCancel marks child contexts stopped early by in-process fan-out
// so outbound HTTP client spans do not record those cancellations as errors.
var ErrIntentionalCancel = fmt.Errorf("intentional early-stop cancellation: %w", context.Canceled)

// WithIntentionalCancel returns a child context whose cancel function marks
// the cancellation as an intentional early stop.
func WithIntentionalCancel(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	return ctx, func() { cancel(ErrIntentionalCancel) }
}

// IsIntentionalCancel reports whether ctx was canceled due to an intentional
// early-stop rather than a caller cancellation or deadline.
func IsIntentionalCancel(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrIntentionalCancel)
}

// WrapHTTPClientTracing wraps client with OTel HTTP instrumentation that
// suppresses STATUS_CODE_ERROR for intentional early-stop cancellations.
func WrapHTTPClientTracing(client *http.Client) *http.Client {
	return last9mcp.WithHTTPTracingOptions(client, otelhttp.WithTracerProvider(intentionalCancelTracerProvider{}))
}

type intentionalCancelTracerProvider struct {
	embedded.TracerProvider
}

func (intentionalCancelTracerProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return intentionalCancelTracer{name: name, opts: opts}
}

type intentionalCancelTracer struct {
	embedded.Tracer
	name string
	opts []trace.TracerOption
}

func (t intentionalCancelTracer) Start(ctx context.Context, spanName string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	var provider trace.TracerProvider
	if parent := trace.SpanFromContext(ctx); parent.SpanContext().IsValid() {
		provider = parent.TracerProvider()
	} else {
		provider = otel.GetTracerProvider()
	}
	ctx, span := provider.Tracer(t.name, t.opts...).Start(ctx, spanName, opts...)
	return ctx, &intentionalCancelSpan{Span: span, reqCtx: ctx}
}

type intentionalCancelSpan struct {
	trace.Span
	reqCtx context.Context
}

func (s *intentionalCancelSpan) SetStatus(code codes.Code, description string) {
	if code == codes.Error && IsIntentionalCancel(s.reqCtx) && strings.Contains(description, context.Canceled.Error()) {
		return
	}
	s.Span.SetStatus(code, description)
}
