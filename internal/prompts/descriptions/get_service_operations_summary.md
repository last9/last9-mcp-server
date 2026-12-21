One service's HTTP, DB, messaging, and client operations. For slowest by p95, fetch all (never pass `limit` or `sort_by`), keep requested scope/time filters, sort `response_time["0.95"]` descending, then slice.

Call `get_service_profile` first; follow signal_shape and telemetry (`last9://reference/investigation`); rediscover on conflict (15m TTL). Verify names with `did_you_mean` or `get_service_environments`; use `get_service_summary` for regex. One RFC3339 bound anchors `lookback_minutes`; both set an exact interval.

Units: latency ms; `error_percent` = `error_rate` (%). `total_operations` counts matches before `limit`; `env_requested` appears if different from matched `env`.
