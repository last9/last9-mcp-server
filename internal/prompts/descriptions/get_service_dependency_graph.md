Trace cascading errors or latency through a service's incoming callers, outgoing dependencies, databases and messaging systems. Requires `service_name`.

Call `get_service_profile` first. Follow signal_shape and telemetry (`last9://reference/investigation`). Rediscover on conflict (15 min TTL).

Verify names with `did_you_mean` or `get_service_environments`. Use `get_service_summary` for regex. One RFC3339 bound anchors lookback_minutes, both define an exact interval.

Each dependency reports throughput and errors per minute, error percentage and latency in milliseconds (p50, p90, p95, average, max). The result includes the matched env and env_requested if different. For operation details, use `get_service_operations_summary`.
	