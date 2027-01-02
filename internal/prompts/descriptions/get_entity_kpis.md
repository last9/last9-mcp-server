List even unused KPIs by name for one group from get_alert_groups or get_alert_config. For expression_args and indicators_used, never invent a KPI id or reuse another group's id. If the user asked to alert on a Discover chart, skip this tool even with pasted PromQL.

Check query with prometheus_range_query. Thresholds use raw query units because `unit` is a display label only. See `last9://reference/alerting`.

## Pairs well with
- `create_kpi` (when no existing KPI fits)
- `validate_alert_expression` (dry-run an expression over these KPIs)
- `create_alert_from_chart` (Discover-chart alerts; pasted PromQL is not a reason to pick a KPI)
