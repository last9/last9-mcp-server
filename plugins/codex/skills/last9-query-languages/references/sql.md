# Telemetry SQL reference

`query_sql` runs read-only ClickHouse SQL against logical telemetry tables. Always pass the query window separately in `start_time_iso` and `end_time_iso`; do not add timestamp bounds to the SQL.

## Tables

### `logs`

- `Timestamp` — UTC `DateTime64(9)`
- `Body` — log body text
- `ServiceName`, `ScopeName` — service and instrumentation scope names
- `TraceId`, `SpanId` — lowercase hexadecimal identifiers when present
- `SeverityText`, `SeverityNumber` — OpenTelemetry severity
- `ResourceAttributes`, `LogAttributes` — `Map(String, String)`

### `spans`

- `Timestamp` — UTC `DateTime64(9)` span start
- `Duration` — span duration in nanoseconds
- `TraceId`, `SpanId`, `ParentSpanId` — lowercase hexadecimal identifiers
- `ServiceName`, `SpanName` — service and operation names
- `StatusCode` — `STATUS_CODE_UNSET`, `STATUS_CODE_OK`, or `STATUS_CODE_ERROR`
- `SpanKind` — `SPAN_KIND_UNSPECIFIED`, `SPAN_KIND_INTERNAL`, `SPAN_KIND_SERVER`, `SPAN_KIND_CLIENT`, `SPAN_KIND_PRODUCER`, or `SPAN_KIND_CONSUMER`
- `ResourceAttributes`, `SpanAttributes` — `Map(String, String)`

## Dialect helpers

Access map values with brackets, for example `LogAttributes['http.status_code']` or `SpanAttributes['db.system']`.

For JSON log bodies, extract strings with `JSONExtractString(Body, 'key')`. Convert potentially missing numeric text with `toFloat64OrNull(...)` so malformed values become `NULL` rather than failing the query.

Durations are nanoseconds. For example, p99 span duration is `quantile(0.99)(Duration)`; divide by `1e6` for milliseconds.

The server rejects writes, multiple statements, `SETTINGS`, and `FORMAT`, and applies the requested row cap after query execution.
