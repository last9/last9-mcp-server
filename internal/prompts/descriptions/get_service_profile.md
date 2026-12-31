Start broad service investigations here (`last9://reference/investigation`). Skip it when a specialized tool directly answers the request. Use `get_apm_service_deviations` for equal-window comparisons, `get_service_performance_details` for snapshots and dashboard tools for dashboard changes.

For log field discovery skip this profile (and do not call did_you_mean first). Call get_log_attributes_for_pipeline directly with ServiceName. Parse Body before grouping by its keys. For severity_set partial or none, parse level_field from Body and omit severity_filters. Copy any discovered parse hint verbatim.

Brief then JSON. Telemetry is present, absent or unknown (undetermined). If logs and traces are absent (outside log field discovery), check spelling with did_you_mean.

Match `domains` and `log_indexes` via `domain_envs` and `log_index_envs`, never infer their environments from `deployment.envs`. Query each matching index separately as physical_index:<name>. Omit default.

Flag conflicts with the cached profile (~15 min). Trust fresh data. freshness.traces_stale means spans stopped while logs continued. Investigate a regression around freshness.traces.last_seen.
