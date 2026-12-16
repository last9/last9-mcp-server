List available log attributes for filtering, across the whole index (last 15 minutes). No service filter. For one service, use `get_log_attributes_for_pipeline` scoped to ServiceName. Prefer `lookback_minutes` for relative windows and `start_time_iso`/`end_time_iso` (RFC3339) for absolute ones.

Use physical_index:<name> for a named index, rehydration_index:<name> for rehydration. Otherwise query each index matching get_service_profile.log_index_envs separately. Omit index for default or unknown. Never infer index environments from deployment.envs.
