# Language traps for OTel audits

Each section lists what to look for in that language beyond the rules in the skill. Check versions against the project's lockfile before trusting a default: OTel defaults changed across major releases.

## Java

- **Setup**: the Java agent (`-javaagent:opentelemetry-javaagent.jar`, or `JAVA_TOOL_OPTIONS`) instruments frameworks, HTTP clients, JDBC, and messaging. A service that also builds an `OpenTelemetrySdk` in code exports twice; use `GlobalOpenTelemetry` from the agent instead.
- **Protocol**: agent 2.x defaults to `http/protobuf`; agent 1.x defaulted to `grpc`.
- **Endpoint**: agent 2.x rejects an endpoint without a scheme and exports nothing; with `grpc` use `https://otlp.last9.io:443`, not `otlp.last9.io:443`.
- **Conventions**: agent 2.x emits only the new HTTP names (`http.request.method`, `http.response.status_code`) and ignores `http/dup`; copy the old names with the Collector snippet in the skill. Agent 1.x emits both with `OTEL_SEMCONV_STABILITY_OPT_IN=http/dup`.
- **Errors**: `span.recordException(e)` and `span.setStatus(StatusCode.ERROR)`.
- **Logs**: the agent bridges Logback and Log4j to OTLP logs when `OTEL_LOGS_EXPORTER=otlp`; MDC capture adds request context.

## Python

- **Setup**: `opentelemetry-bootstrap -a install` adds instrumentations for installed packages; run the app under `opentelemetry-instrument`. Code that also configures a TracerProvider exports twice.
- **Protocol**: the `opentelemetry-distro` exporter defaults to `grpc`. With an `https://` endpoint set `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf`.
- **Forking servers**: gunicorn and uWSGI workers fork after the SDK starts, and the batch processor thread does not survive the fork. Start the SDK in gunicorn's `post_fork` hook, or run without preload.
- **Conventions**: HTTP and database instrumentations read `OTEL_SEMCONV_STABILITY_OPT_IN` (`http/dup`, `database/dup`) in recent releases; check each package's changelog.
- **Errors**: `span.record_exception(e)`, then mark the span status `Status(StatusCode.ERROR)`. `start_as_current_span` records and marks exceptions that escape its block by default.
- **Logs**: `opentelemetry-instrumentation-logging` exports `logging` records over OTLP with trace and span IDs by default. On SDK 1.46 and later, `OTEL_PYTHON_LOGGING_AUTO_INSTRUMENTATION_ENABLED` must be unset: setting it to `true` skips the instrumentation's log handler and stops log export.

## Node.js

- **Setup**: `node --require @opentelemetry/auto-instrumentations-node/register app.js` for CommonJS. ESM also needs the loader hook, or frameworks such as Express produce no spans: `node --experimental-loader=@opentelemetry/instrumentation/hook.mjs --import @opentelemetry/auto-instrumentations-node/register app.mjs`. The SDK must load before `express`, `http`, or database clients are imported; a `tracing.js` imported halfway down `app.js` instruments nothing loaded before it.
- **Conventions**: current `@opentelemetry/instrumentation-http` emits only the new HTTP names and ignores `http/dup`; copy the old names with the Collector snippet in the skill.
- **Errors**: `span.recordException(err)` and `span.setStatus({ code: SpanStatusCode.ERROR })`.
- **Logs**: the Pino, Winston, and Bunyan instrumentations inject trace IDs and can send records to the OTel logs SDK.

## Go

- **Setup**: no zero-code agent by default (eBPF auto-instrumentation is separate). Wrap handlers and clients with contrib packages: `otelhttp`, `otelgrpc`, and the instrumentation for the database driver in use.
- **Propagator**: the global propagator is a no-op until set. Look for `otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))`; without it, no trace crosses a service boundary.
- **Clients**: an outbound `http.Client` needs `otelhttp.NewTransport`; requests must use `req.WithContext(ctx)` or `http.NewRequestWithContext` so the parent span carries over.
- **Shutdown**: `defer tp.Shutdown(ctx)` in `main`; `log.Fatal` and `os.Exit` skip deferred calls and drop buffered spans.
- **Conventions**: each package pins a `semconv/vX.Y.Z` import; check which names it emits and copy attributes in a Collector when the service views miss them.
- **Errors**: `span.RecordError(err)` and `span.SetStatus(codes.Error, err.Error())`.

## .NET

- **Setup**: `AddOpenTelemetry().WithTracing(...)` with ASP.NET Core, `HttpClient`, and database instrumentation, or the zero-code .NET agent. Not both.
- **Protocol**: the OTLP exporter defaults to `grpc`; set `OtlpExportProtocol.HttpProtobuf` or `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` for an `https://` endpoint.
- **Errors**: `activity.AddException(ex)` and `activity.SetStatus(ActivityStatusCode.Error)`.

## Ruby

- **Setup**: `opentelemetry-instrumentation-all` with `c.use_all` in the SDK configure block, run from an initializer before the app loads.
- **Forking servers**: Puma in cluster mode and Resque fork workers; start the SDK in `on_worker_boot` or the equivalent.
- **Errors**: `span.record_exception(e)` and `span.status = OpenTelemetry::Trace::Status.error(e.message)`.

## PHP

- **Setup**: the `opentelemetry` PECL extension plus `OTEL_PHP_AUTOLOAD_ENABLED=true` and the framework's auto-instrumentation package. Without the extension, auto-instrumentation packages do nothing.
- **Export**: PHP-FPM requests are short; the SDK exports at request end, so a slow exporter adds request latency. Send to a local Collector and let it forward to Last9.
