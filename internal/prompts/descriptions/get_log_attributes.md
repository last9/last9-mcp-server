Call directly to list available log attributes for filtering across the whole index (last 15m, no service filter; skip `get_workspace_overview`). For one service, use `get_log_attributes_for_pipeline` scoped to ServiceName. Prefer `lookback_minutes` (relative) or `start_time_iso`/`end_time_iso` (RFC3339).

Index: physical_index:<name> or rehydration_index:<name>. Otherwise query each index matching get_service_profile.log_index_envs separately. Omit index for default or unknown. Never infer index environments from deployment.envs.
