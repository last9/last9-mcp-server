Create a net-new dashboard. When the user provides only a name, use `panels: []`. Panels use `layout: {x, y, w, h}`; queries use `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`. For `log_json` line, timeseries, or bar panels, use one `window_aggregate` with `window`; grouping by service or environment does not replace the window.

Example: [{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]},{"$eq":["resources['deployment.environment']","prod"]}]}},{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["1","minutes"]}]. For log panels: aggregate expr only, short lookback.

Use a supplied service directly. Create once, keep `dashboard.id`, and do not call create_dashboard again. Use `update_dashboard` for full replacement. Use `validate_dashboard` and run each panel's query before approval. Read `create_dashboard_guide`, `dashboard_examples`, `query_guide`, and `last9://reference/tool_recipes`.

## When to use
Build a net-new dashboard.

## When not to use
- Refine targeted panels: `patch_dashboard`
- Replace an existing dashboard: `update_dashboard`

## Pairs well with
- `validate_dashboard`
- `patch_dashboard` (edit panels by the returned id)

## Output shape
Dashboard and id.

## Known traps
After a timeout or connection error, check by name with list_dashboards before retrying.
