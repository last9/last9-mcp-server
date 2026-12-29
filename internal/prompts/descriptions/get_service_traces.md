When a trace ID is known, pass `trace_id` alone, even if a service is named. Otherwise pass `service_name` with optional `env`. For services call `get_service_profile` first. Route by signal_shape and telemetry per `last9://reference/investigation`. Rediscover if stale (15 min). RFC3339 start_time_iso and end_time_iso override lookback_minutes. Widen empty trace searches.

**Envelope:** `truncated`, `trimmed_items`, `partial`: disclose; follow `hints`.

**Guardrail (server-configured):** `off` (default) skips checks; `shadow` adds hints without blocking; `enforce` rejects over-limit queries before execution. Follow reason-coded `hints`: narrow the window; do not retry unchanged. `estimate_unavailable` alone never rejects; only the unscoped range cap still applies. Exact `trace_id` lookups bypass the guardrail.

## When to use
One exact trace by `trace_id`, or recent traces for one service.

## When not to use
- Pipeline filters or aggregates over spans: `get_traces`
- A span tree with timing for one trace: `get_trace_waterfall`

## Pairs well with
- `get_exceptions` (find the hot service)
- `get_service_environments` (env values)
- `did_you_mean` (service spelling)

## Output shape
Spans with trace_id, span_id, span_name, span_kind, service_name, duration, timestamp and status_code.

## Known traps
Pass a known `trace_id` alone. Set `region` to match trace discovery; defaults to configured region.

