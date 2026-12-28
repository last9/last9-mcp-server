Find deployments, rollbacks and config changes. Omit event_name first, then use exact available_event_names. Fractional Unix timestamps are preserved. Match `service_name` first; legacy `service` only when `service_name` is absent. env matches deployment_environment. Verify spelling with did_you_mean.

`summary` and `change_comment` say what changed; on `summary_missing: true`, never infer it from the timestamp.

Narrow broad reads over 30,000 bytes by window or exact filters. Prefer lookback_minutes for relative time. ISO bounds override it.
