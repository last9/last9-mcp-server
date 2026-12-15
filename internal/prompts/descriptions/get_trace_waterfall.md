# Get Trace Waterfall

Retrieves one exact trace and returns a bounded parent-child waterfall with millisecond timing, interval-correct self-time, graph warnings, slowest spans, largest self-time contributors, and optional selected-span details.

Parameters:
- `trace_id` (required): exact 32-character hexadecimal OpenTelemetry trace ID.
- `environment`: optional exact deployment environment.
- `start_time_iso` / `end_time_iso`: optional RFC3339 bounds.
- `lookback_minutes`: default 4320 for exact lookup.
- `selected_span_id`: include attributes, events, and links for this span only.
- `max_spans`: default 500, maximum 1000; your org's policy may cap it lower.

Self-time subtracts the union of clipped direct-child intervals. The tool does not compute a critical path and does not prove root cause.

The `investigation-evidence/v1` response (`request` scope is the `trace_id` plus any passed `environment`; `evidence`; `interpretation`; the waterfall in `data`) relays the trace service's exact JSON bytes.

Values are redacted on the server under a per-org policy: credentials, query literals, URLs, emails, IPs and user identifiers read `[REDACTED]`, `[REDACTED_EMAIL]` or `[REDACTED_IP]`, and selected-span attributes may be dropped. `sanitizer` names the policy that ran; `evidence.sanitization` counts what it redacted or truncated. If something you need is redacted, ask an org admin to adjust the policy rather than working around it with other tools.

Warning `result reached max_spans; child spans may be missing and self_time_ms may be overstated`: a parent's `self_time_ms` may include unreturned children; do not report it as that span's own time. `span list truncated to satisfy trace-evidence-sanitizer/v1 serialized-byte limit` also means spans are missing; report N from `evidence.sanitization` `{"kind":"serialized_spans","count":N}`. Unsupported, partial, truncated or `insufficient` evidence (no spans found) is terminal: report the limitation and never rebuild the waterfall with other calls.
