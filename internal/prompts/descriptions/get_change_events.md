Find deployments, rollbacks and config changes. Omit event_name first, then use exact available_event_names. Fractional Unix timestamps are preserved. Match `service_name` first; legacy `service` only when `service_name` is absent. env matches deployment_environment. Verify spelling with did_you_mean.

summary/change_comment say what changed; if summary_missing, don't infer it from timestamps.

Narrow broad reads over 30,000 bytes by window or exact filters. Prefer lookback_minutes for relative time. ISO bounds override it.
