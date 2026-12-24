Summarize one service, including p99 and latency changes between halves of one window. Call `get_service_profile` first. For a latency spike, check the requested percentile in `response_times` over the full requested window before investigating causes. For operations use `get_service_operations_summary`.

Follow signal_shape and telemetry (`last9://reference/investigation`). Rediscover on conflict (15 min TTL).

Verify names with `did_you_mean` or `get_service_environments`. `get_service_summary` ranks all services. One RFC3339 bound anchors lookback_minutes, both define an exact interval.

Returns throughput and HTTP errors per minute, error %, latency quantiles in seconds, apdex and availability %. Idle periods lack latency samples.

Summaries include four series per metric by mean, all latency quantiles, series_omitted, missing_points and up to three change_points. With 6+ valid samples delta_pct compares halves against a nonzero first-half mean. Raw timestamps use Unix seconds.

Maximum 366 days, merged in 35-day chunks with about 200 points per series per chunk. Check partial_errors for failed queries. Read or parse errors fail the call for windows up to 35 days.
