Network requests a RUM application made from users' browsers or devices, grouped by endpoint template (method plus path, with ids folded to `:id`) and host: request count, failures, error rate, p95 duration, and a sample trace.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- env: (Optional) Exact environment. Default all.
- sort_by: (Optional) `errors` (default), `p95`, or `count`.
- host: (Optional) Exact host to keep, e.g. api.example.com.
- limit: (Optional) Default 20, maximum 100.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days). start_time_iso / end_time_iso override it.

Output: `endpoints[]` with `endpoint`, `host`, `requests`, `errors`, `error_rate_pct`, `p95_ms` (as the client measured it, network included), `cross_origin` (the SDK did not send trace headers to this origin, so the backend trace is not joined), and `sample_trace_id` (the slowest failed request among recent ones, else the slowest). `endpoint_count`, `url`.

Open `sample_trace_id` with `get_trace_waterfall` to see the backend service and its spans. In the SDK's default trace mode one trace holds a whole page view's requests, so endpoints can share a sample trace. Failures with no HTTP status, such as `Failed to fetch`, are usually blocked or cancelled requests, often to third-party hosts.
