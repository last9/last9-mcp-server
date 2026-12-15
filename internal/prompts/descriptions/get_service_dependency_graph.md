Trace cascading errors or latency through a service's incoming callers, outgoing dependencies, databases and messaging systems. Requires `service_name`.

Call `get_service_profile` first. Route by `signal_shape` and `telemetry` per `last9://reference/investigation`. If results contradict the profile, use discovery tools (15-minute TTL).

- env: Exact name or anchored literal like `^production$`. Omit or use empty string or `.*` for all. List with `get_service_environments`. Use `get_service_summary` for regex. Check uncertain names with `did_you_mean`.
- lookback_minutes: Defaults to the last 60 minutes (minimum 1). A single RFC3339 start_time_iso or end_time_iso anchors that duration. Supply both for an exact interval.

Each dependency reports throughput and errors per minute, error percentage and latency in milliseconds (p50, p90, p95, average, max). The result includes the matched env and env_requested if different. For operation details, use `get_service_operations_summary`.
	