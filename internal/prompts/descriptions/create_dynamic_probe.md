Arm a bounded, on-demand dynamic capture probe on the configured eBPF sensor (`LAST9_DYNAMIC_PROBES_URL`).

Use this when debugging live issues that need short-lived request metadata or redacted body prefixes without redeploying the service. Probes auto-disarm once `max_captures` or `ttl_seconds` is reached.

Parameters:
- `service_name`: optional service name filter.
- `path_prefix`: optional HTTP path prefix filter (e.g. `/v1/orders`).
- `method`: optional HTTP method filter (e.g. `GET`, `POST`).
- `min_status`: optional minimum HTTP status code (e.g. `500`).
- `min_duration_ms`: optional minimum latency threshold in milliseconds.
- `max_captures`: max captured exchanges before auto-disarm (default `25`, sensor cap `100`).
- `ttl_seconds`: probe lifetime in seconds (default `120`, sensor cap `600`).
- `capture_bodies`: opt-in redacted request/response body prefix capture (default `false`).