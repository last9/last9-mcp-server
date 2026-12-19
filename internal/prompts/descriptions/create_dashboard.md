Create net-new. When the user provides only a name, use `panels: []`. Panels: `layout: {x, y, w, h}`; queries: `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`.

For `log_json` line, timeseries, or bar panels: `window_aggregate` needs `window`; a plain `aggregate` stage does not satisfy the API's timeslice requirement, and grouping by service or environment does not replace the window. For log panels: aggregate expr only, short lookback.

Create once; keep `dashboard.id`; do not call create_dashboard again. Use `validate_dashboard`; run each panel's query before approval. Read `create_dashboard_guide`, `dashboard_examples`, `query_guide`; `last9://reference/tool_recipes`.

## When to use
No id.

## When not to use
- Refine targeted panels: `patch_dashboard`
- Full replacement: `update_dashboard`

## Pairs well with
- `patch_dashboard` (edit panels by the returned id)

## Output shape
Dashboard id.

## Known traps
On a timeout or connection error the create may or may not have been applied; check by name with list_dashboards before retrying.
