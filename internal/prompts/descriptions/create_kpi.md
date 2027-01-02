Create only if `get_entity_kpis` has no matching query. Never use a Discover chart's eval_query or pasted PromQL for that chart. Use `create_alert_from_chart`. For custom panels use `get_dashboard`.

Verify data and labels with `prometheus_range_query`. The API rejects only a query that does not parse. Units matter because thresholds use raw values. Confirm name, query and unit first because no MCP tool deletes or edits a KPI.

Create once and keep the returned id. Never call create_kpi again for the same query. Reuse existing IDs on conflict. On a timeout or connection error the create may or may not have been applied; check by name with get_entity_kpis before retrying.

`_meta.reference_url` opens the groups index ("Open alert group" in `_meta.links`). See `last9://reference/alerting`.