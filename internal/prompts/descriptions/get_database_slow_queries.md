Find individual slow database executions in traces and logs, longest first. Returns trace ID, service, query pattern, duration, status and timestamp. Use `get_database_queries` for aggregate patterns.

Defaults to 20 results over 60 minutes, min_duration_ms 0. Host filters trace net_peer_name only. Check uncertain names with did_you_mean.