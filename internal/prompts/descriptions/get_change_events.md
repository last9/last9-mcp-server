Read deployments, config changes, rollbacks and other `last9_change_events` samples over a time range.

Response: `available_event_names` (valid filters), `change_events` (metric labels and timestamp/value samples), series `count`, and `time_range`.

Fractional Unix timestamps are preserved. Service precedence: `service_name` first; legacy `service` only when `service_name` is absent. `env` maps to `deployment_environment`.

First omit `event_name`, then filter with an exact value from `available_event_names`.

Narrow broad reads with a shorter window or `service_name`, `env`, or `event_name`; results over 30,000 bytes are refused.

Parameters:
- `lookback_minutes`: optional positive minutes; default 60.
- `start_time_iso` / `end_time_iso`: optional RFC3339 bounds. Start alone sets end = start + lookback; neither sets end = now.
- `service_name`, `env`, `event_name`: optional exact filters.

Prefer lookback for relative time; ISO bounds override it. Legacy `YYYY-MM-DD HH:MM:SS` is compatibility-only.

If unsure of `service_name` or `env`, call `did_you_mean` first.
