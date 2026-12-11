
Fetches available log attributes (labels) for a specified time window.
Scope is the whole index — it takes no service filter. For attributes on one
service, use `get_log_attributes_for_pipeline` with a pipeline scoped to that
`ServiceName` instead; this tool's global list will not tell you which fields
that service actually emits.
This tool queries the Last9 logs API to retrieve all available attribute names
that can be used for filtering and querying logs within the specified time range.

The attributes returned are field names that exist in the logs during the specified
time window, which can then be used in log queries and filters.

Defaults to the last 15 minutes if no time window is provided.

Returns a list of attribute names like "service", "severity", "body", "level", etc.

Time format rules:
- Prefer lookback_minutes for relative windows.
- Use start_time_iso/end_time_iso for absolute windows.
- start_time_iso/end_time_iso accept RFC3339/ISO8601 (e.g. 2026-02-09T15:04:05Z).
- Legacy format YYYY-MM-DD HH:MM:SS is accepted only for compatibility.

Index rules:
- Pass index when the user names a log index or get_service_profile reports a matching non-default physical index. Match the requested environment using log_index_envs; query matching indexes separately.
- Accepted values are physical_index:<name_or_id>, rehydration_index:<block_name_or_id>, physical:<id>, and rehydration:<id>.
- If the user says "rehydration index X", use rehydration_index:X.
- If the user says "physical index X" or just "index X", use physical_index:X.
- Omit index for default or when neither the user nor the profile identifies one. Never infer index environments from deployment.envs.
