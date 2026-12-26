List available log attributes for filtering, across the whole index (last 15 minutes). No service filter. For one service, use `get_log_attributes_for_pipeline` scoped to ServiceName. Prefer `lookback_minutes` for relative windows and `start_time_iso`/`end_time_iso` (RFC3339) for absolute ones.

Use physical_index:<name>, rehydration_index:<block>, physical:<id> or rehydration:<id>. Else query log_index_envs separately. Omit for default/unknown. Never infer from deployment.envs.
