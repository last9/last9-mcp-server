One service's HTTP, DB, messaging, and client ops. Slowest by latency (p95/p99): ALWAYS omit `limit` (`{"service_name":"<service>"}`) and never pass `limit` or `sort_by`, keep scope/time filters, sort `response_time["p95"]` descending (or the requested key) descending locally, then take the requested count. Busiest by throughput: pass `limit: N`.

Call `get_service_profile` first; follow signal_shape and telemetry (`last9://reference/investigation`); rediscover on conflict (15m TTL). Verify names with `did_you_mean` or `get_service_environments`; use `get_service_summary` for regex. One RFC3339 bound anchors `lookback_minutes`; both set an exact interval.

Units: latency ms; `error_percent` = `error_rate` (%). `total_operations` counts matches before `limit`; `env_requested` appears on env mismatch.
