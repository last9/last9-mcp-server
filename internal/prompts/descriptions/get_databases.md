Discover databases from spans and infrastructure metrics, busiest first. Filters: exact db_system (e.g. "postgresql"), env regex. Defaults to all engines and environments, 60 minutes (max 7 days).

Check `capabilities` before calling get_database_queries or get_database_slow_queries. Metrics-only rows show activity. Missing trace metrics are unmeasured, never zero.

The `id` can repeat across environments. Follow-up tools do not accept `id` or `database_id`. Reuse db_system and the original `lookback_minutes`, `start_time_iso`, or `end_time_iso`. For slow queries also pass env. Omit the discovery row's `host` unless verified as a trace net_peer_name.

`get_database_server_metrics` scopes instances only by `db_system`. When `resolved_labels` is present, use it in PromQL for a single instance.