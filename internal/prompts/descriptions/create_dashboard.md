Create net-new. When the user provides only a name, use `panels: []`. Panels: `layout: {x, y, w, h}`. Queries: `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`. For `log_json` line, timeseries, or bar panels, use `window_aggregate` + `window`; a plain `aggregate` stage does not satisfy the API's timeslice requirement; grouping by service or environment does not replace the window.

Example: [{"type":"filter","query":{"$and":[{"$eq":["ServiceName","x"]},{"$eq":["resources['deployment.environment']","y"]}]}},{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["1","minutes"]}]. For log panels: aggregate expr only, short lookback.

If the user supplies a service, use it without calling `get_service_profile`, `get_service_environments`, or `did_you_mean`. Create once; keep dashboard.id; do not call create_dashboard again. Use validate_dashboard; run each panel's query before approval. `create_dashboard_guide`, `dashboard_examples`, `query_guide`, `last9://reference/tool_recipes`.

## When to use
New

## When not to use
- Refine targeted panels: `patch_dashboard`
- Replace an existing dashboard: `update_dashboard`

## Pairs well with
- `validate_dashboard`
- `patch_dashboard` (edit panels by the returned id)

## Output shape
ID.

## Known traps
On a timeout or connection error the create may or may not have been applied; check by name with list_dashboards before retrying.
