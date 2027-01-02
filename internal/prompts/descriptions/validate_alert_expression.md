Required entity_id, expression and indicators_used (map of exact KPI names to UUIDs).

Dry-run KPI arithmetic before saving. Not for Discover charts even with pasted PromQL. For up to three indicators map each KPI's exact name to its UUID from get_entity_kpis. Write names with spaces, dots or dashes as-is. Other names may validate yet fail to save.

Omit adaptive_std_cmp wrappers. Conditions are unchecked. Only multiple indicators trigger a joint-series check over the last hour. Fix valid=false using reason and revalidate. See last9://reference/alerting.

## Pairs well with
- `create_alert`
- `update_alert`
