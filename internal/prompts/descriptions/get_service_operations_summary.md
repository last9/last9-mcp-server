Compare one service's endpoints, DB, producer and client ops. Slowest by latency (p95/p99): ALWAYS omit `limit` (`{"service_name":"<service>"}`) and `sort_by`, sort by that `response_time` key (e.g. `p95`) descending locally, then take the requested count. Busiest by throughput: pass `limit: N`. Keep scope/time filters.

Call `get_service_profile` first. Follow signal_shape and telemetry (`last9://reference/investigation`). Rediscover on conflict (15 min TTL).

Verify names with `did_you_mean` or `get_service_environments`. Use `get_service_summary` for regex. One RFC3339 bound anchors lookback_minutes, both define an exact interval.

Required: service_name. Optional `limit`: top N by throughput (requests/min) only.

Latency in ms; error_percent equals error_rate; env_requested appears on env mismatch.
