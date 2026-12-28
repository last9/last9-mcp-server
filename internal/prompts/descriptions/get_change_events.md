Find deployments, rollbacks and config changes. Omit event_name first, then use exact available_event_names. Fractional Unix timestamps are preserved. Match `service_name` first; legacy `service` only when `service_name` is absent. env matches deployment_environment. Verify spelling with did_you_mean.

Each event promotes `summary` (from `summary`, `title`, or `commit_message`) and `change_comment` when present. Events with none set `summary_missing: true` — do not infer what changed from the timestamp alone.

Narrow broad reads over 30,000 bytes by window or exact filters. Prefer lookback_minutes for relative time. ISO bounds override it.
