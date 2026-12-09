Discover and query server-side database metrics from Prometheus exporters and AWS CloudWatch.

Probes known metric prefixes, then queries key health metrics for each detected database.
For Elasticsearch, exporter naming is preferred when both it and the `amazonaws_com_AWS_ES_`
CloudWatch family are present. CloudWatch metrics are returned per `DomainName`.

Server-side metrics provide a different perspective than client-side traces:
- Connection pool utilization (active, idle, max connections)
- Cache/buffer hit ratios
- Replication lag
- Lock contention
- Disk I/O and tablespace usage
- Query throughput from the server perspective

Parameters:
- db_system: (Optional) Focus on a specific database type (e.g. "postgresql", "mysql", "oracle", "redis", "mongodb", "mssql", "elasticsearch", "aerospike"). If omitted, discovers all available exporters.
- lookback_minutes: (Optional) Time window in minutes (default: 60).
- start_time_iso: (Optional) Start time in RFC3339 format.
- end_time_iso: (Optional) End time in RFC3339 format.

Output: `variant` identifies the metric family. Key metrics are instant samples at `end_time`; PromQL aggregations combine series at that instant. `metrics` lists every key: queries with no finite sample are `null` and named in `missing_metrics`; non-finite instances are omitted. Unavailable requested databases list `probed_prefixes`; `probe_error` distinguishes failed from empty probes.

Example metrics:
- Oracle (oracledb exporter), each an object keyed by `oracledb_instance_name`: active_sessions, executions_per_sec, user_commits_per_sec, user_rollbacks_per_sec, parse_calls_per_sec, hard_parses_per_sec, logical_reads_per_sec, consistent_gets_per_sec, db_block_gets_per_sec, physical_reads_per_sec, cpu_time_seconds_per_sec, tablespace_used_pct (max per instance).
- Aerospike: open_connections, memory_free_pct, namespace_memory_free_pct, namespace_memory_used_bytes, reads_per_sec, writes_per_sec, errors_per_sec, disk_available_pct.
- AWS OpenSearch/Elasticsearch CloudWatch, each an object keyed by `DomainName`: cpu_utilization_pct, jvm_memory_pressure_pct, search_threadpool_queue, search_latency_ms, cluster_status_green, cluster_status_yellow, cluster_status_red.