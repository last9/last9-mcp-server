---
name: otel-instrumentation-audit
description: Use when auditing, adding, or fixing OpenTelemetry (OTel) instrumentation in a backend service that sends traces, logs, or metrics to Last9, or when a service, environment, database, dependency, exception, or trace-to-log link is missing or wrong in Last9.
metadata:
  last9-prompt: otel-instrumentation-audit
  last9-toolsets: "traces metrics logs"
---
Workflow: audit the OpenTelemetry instrumentation of service "<service>" in env "<env>" against what Last9 needs, then confirm the findings against the telemetry Last9 actually received.

An audit has two halves. Reading the code shows what the service should send; the Last9 tools show what arrived. Report a finding only when one half supports it, and say which.

## 1. Inventory the code

Find, with file and line:

- **Language and setup**: zero-code agent (Java agent, `opentelemetry-instrument`, Node `--require`/`--import` hook, PHP extension) or SDK set up in code. Read [languages.md](references/languages.md) for the language's traps.
- **Exporter**: endpoint, protocol, and auth header, from environment variables, code, deployment manifests, or a Collector config.
- **Providers**: how many TracerProviders, LoggerProviders, and MeterProviders the process creates, and whether an agent and code both create one.
- **Resource**: `service.name`, `service.version`, and the environment attributes.
- **Instrumentation libraries**: one each for the inbound framework, HTTP clients, database drivers, caches, and messaging clients the service uses.
- **Propagators and sampler**: the configured propagators and `OTEL_TRACES_SAMPLER`.
- **Logs**: whether log records carry trace and span IDs, through an OTel logs bridge or a log formatter.
- **Manual spans**: where code starts spans, sets span kind, records errors, and adds attributes.

## 2. Check the rules

**Endpoint and auth.** Endpoints are region specific. The exact values are under **Integrations > OpenTelemetry** in Last9; the standard ones are:

```text
https://otlp.last9.io           # HTTP, us-east-1
https://otlp-aps1.last9.io      # HTTP, ap-south-1
https://otlp.last9.io:443       # gRPC, us-east-1
https://otlp-aps1.last9.io:443  # gRPC, ap-south-1
```

```bash
export OTEL_SERVICE_NAME="checkout"
export OTEL_RESOURCE_ATTRIBUTES="deployment.environment=production,deployment.environment.name=production,service.version=$GIT_SHA"
export OTEL_EXPORTER_OTLP_ENDPOINT="https://otlp.last9.io"
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Basic <base64-credentials>"
export OTEL_EXPORTER_OTLP_PROTOCOL="http/protobuf"
```

- The header uses the `Basic` scheme. Last9 rejects `Bearer`, and a value without the `Basic ` prefix returns 401. Write a plain space after `Basic`.
- Last9 accepts OTLP over HTTP and gRPC. The protocol must match the endpoint: the base URL with `http/protobuf`, the `:443` URL with `grpc`. A mismatch fails without a clear error in several SDKs. Keep the `https://` scheme on gRPC endpoints too: Java agent 2.x rejects a bare `host:port` as an invalid URL and sends nothing.
- `OTEL_EXPORTER_OTLP_ENDPOINT` takes the base URL; the SDK appends `/v1/traces`, `/v1/logs`, and `/v1/metrics` over HTTP. The per-signal variables, such as `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, take the full path.
- The auth header is a secret. Flag it when it is committed to the repository, baked into an image, or logged at startup; it belongs in the platform's secret store.

**Service identity.** Set `service.name` on every service. Without it SDKs send `unknown_service` or `unknown_service:<process>`, and every service without a name merges into one in Last9. Set `service.version` from the build, such as the git SHA, so deployments can be compared.

**Environment.** Set `deployment.environment` and `deployment.environment.name` to the same value. SDKs and agents disagree on the key, and Last9 reads both: trace and log environment filters read `deployment.environment`, and profiles read `deployment.environment.name`. A service with only one of them shows no environment on one side.

**Semantic convention names.** Last9's service views read these span attributes, under their older names:

| Last9 reads        | Newer instrumentation may emit only |
| ------------------ | ----------------------------------- |
| `db.system`        | `db.system.name`                    |
| `net.peer.name`    | `server.address`                    |
| `http.status_code` | `http.response.status_code`         |
| `rpc.system`       | `rpc.system` (unchanged)            |
| `messaging.system` | `messaging.system` (unchanged)      |

Spans with only the newer names still arrive and can be queried, but the databases list, dependency graph, and per-operation breakdowns can miss them. Confirm with step 3. When they are missing, emit both names by copying the attributes in a Collector. This is the fix for HTTP attributes on the current Java agent and Node instrumentation, which ignore `http/dup`; `OTEL_SEMCONV_STABILITY_OPT_IN=http/dup,database/dup` works only where [languages.md](references/languages.md) says the instrumentation still reads it.

```yaml
processors:
  transform/last9-semconv:
    trace_statements:
      - context: span
        statements:
          - set(attributes["db.system"], attributes["db.system.name"]) where attributes["db.system"] == nil and attributes["db.system.name"] != nil
          - set(attributes["net.peer.name"], attributes["server.address"]) where attributes["net.peer.name"] == nil and attributes["server.address"] != nil and kind == SPAN_KIND_CLIENT
          - set(attributes["http.status_code"], attributes["http.response.status_code"]) where attributes["http.status_code"] == nil and attributes["http.response.status_code"] != nil
```

When writing an attribute by hand, match the names the service's instrumentation libraries already emit rather than mixing releases.

**Span kind.** Inbound requests need `SERVER` spans, outbound calls and database queries `CLIENT`, and queue publish and receive `PRODUCER` and `CONSUMER`. Last9 ranks services by their server spans, so a service whose spans are all `INTERNAL`, the default for a manual span, is missing from the service list. Its downstream calls are missing from the dependency graph unless they are `CLIENT` spans.

**Span names.** Server span names must be low cardinality, such as `GET /users/:id`, never a raw URL with IDs. HTTP instrumentation names spans after `http.route` only when the framework's instrumentation is installed; without it every request is named `GET` or `POST` and collapses into one operation.

**Errors.** On failure, record the exception as a span event and set the span status to `ERROR`. Last9 counts exceptions from `exception` span events (`exception.type`, `exception.message`, `exception.stacktrace`). A status of `ERROR` alone raises the error rate but leaves no exception to group or read. Do not add span processors that drop span events.

**Propagation.** Every hop must carry context, using W3C `tracecontext` and `baggage` unless the whole system agrees on another format. Check:

- the propagator is set; in Go the default is a no-op;
- outbound HTTP and gRPC clients are instrumented, not only servers;
- messages carry context through producer and consumer instrumentation, or manual inject and extract around the message headers;
- work handed to thread pools, goroutines, or async tasks carries the parent context.

A trace that starts mid-request, or a service that only ever appears as a trace root, points at a broken hop.

**One pipeline per signal.** One TracerProvider exports to Last9 once. A zero-code agent plus SDK setup in code, or an app exporter plus a Collector that also receives the app's spans and forwards them twice, duplicates every span. The SDK must start before instrumented libraries load: the agent flag, `--require`/`--import` in Node, `opentelemetry-instrument` in Python.

**Sampling.** Last9 derives request counts, error rates, and latency from the spans that arrive and does not scale them up. A 10% head sampler (`traceidratio`) shows about a tenth of real traffic. Keep `parentbased_always_on` unless volume forces sampling, and then sample in a Collector with tail sampling that keeps errors and slow traces, and say in the report that counts are sampled.

**Export and shutdown.** Use the batch span processor in production, not the simple processor. Flush and shut providers down on exit; short-lived jobs, CLIs, and serverless functions otherwise lose their last spans. Forking servers (gunicorn, uWSGI, Puma, Resque) need the SDK started in each worker after fork.

**Logs.** Each log record needs `trace_id` and `span_id` so Last9 can link a trace to its logs. Use the OTel logs bridge or appender for the logging library, or add the IDs in the log formatter when logs ship by another route. Send logs through one route, not both.

**Metrics.** Export cumulative temporality (`OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE=cumulative`); delta counters from an SDK or a Collector break rate queries. Never put IDs, URLs, or user values in metric attributes.

**Sensitive data.** Instrumentation records SQL text (`db.statement`, `db.query.text`), full URLs with query strings, and sometimes request headers or GenAI prompts. Redact or drop them in the SDK or a Collector before export.

**Packages.** Before adding or upgrading an OTel package, look up its current version in the package registry and match the versions already in the project. OTel packages from different releases often break each other.

## 3. Check what Last9 received

Use a window when the service had traffic. If a tool is not available in this session, say which check you skipped. Audit one environment: the one requested, or one from step 2 when none was. Pass it as `env` wherever a step names it (`environment` for `get_trace_waterfall`); a tool called without it reads every environment mixed together.

1. `get_service_profile` with `service_name`: confirms Last9 knows the service and which signals it sends. An absent signal with code that exports it points at the exporter or auth.
2. `get_service_environments` with `service_name`: an empty list means the environment attribute is missing or uses a key Last9 does not read there.
3. `get_service_summary` with `env`: the service must appear. Missing while traces exist means it has no `SERVER` spans.
4. `get_service_traces` with `service_name` and `env`, then `get_trace_waterfall` with one `trace_id`, the same environment as `environment`, and `max_spans` set to 100 (an unbounded busy trace runs past 100 KB): check parent links, span kinds, span names, and that downstream services join the same trace. Pass `selected_span_id` to read one span's attributes and events, including `exception` events on failed spans.
5. `get_trace_attribute_values` with `tag_name` set to each name of a pair, such as `db.system` and `db.system.name`, and a `pipeline` filtering `ServiceName` to the service: shows which convention names actually arrive. Check the environment keys with step 2 instead; these values may omit resource-level environment attributes. Skip the org-wide attribute catalog; it is too large to read.
6. `get_databases` with `env` (it lists databases for every service, so look for the ones this service calls) and `get_service_dependency_graph` with `service_name` and `env`: a database or downstream service the code calls but these omit points at missing client instrumentation, a missing `CLIENT` kind, or newer-only attribute names.
7. `get_exceptions` with `service_name` and `env`: failures visible in traces but absent here mean errors set the status without recording the exception.
8. `get_related_logs` with a `trace_id` from step 4 and that trace's start time as `timestamp_iso` (the tool requires an anchor timestamp; step 4 returns it in Unix seconds, so convert it to RFC 3339): no logs, while the service sends logs (`get_log_services` with `env`), means log records lack trace IDs.

## 4. Report

List findings by impact:

- **Broken**: data does not reach Last9 or is unusable, such as auth failures, a missing service name, or broken propagation.
- **Misleading**: data arrives but Last9 shows it wrong, such as missing environments, all-`INTERNAL` spans, sampled counts, or newer-only attribute names.
- **Risk**: works today but leaks secrets or sensitive data, duplicates spans, or loses data on shutdown or fork.

For each finding give the file and line or the Last9 evidence, why it matters in Last9, and the smallest fix. Offer to apply the fixes, and after the next deploy rerun step 3 to confirm them.

Additional rendered branches:
Workflow: audit the OpenTelemetry instrumentation of service "<service>" against what Last9 needs, then confirm the findings against the telemetry Last9 actually received.
Workflow: audit the OpenTelemetry instrumentation of this repository's service in env "<env>" against what Last9 needs, then confirm the findings against the telemetry Last9 actually received.
