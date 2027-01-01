Create one net-new dashboard. If the user gives a panel count, `panels` has exactly that many. When the user provides only a name, use `panels: []`. Panels use `layout: {x, y, w, h}`; queries use `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`. For `log_json` line, timeseries, or bar panels, use one `window_aggregate`, not a plain `aggregate`; grouping by service or environment does not replace the window.

Example: [{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]},{"$eq":["resources['deployment.environment']","prod"]}]}},{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["1","minutes"]}]. A `logs` panel takes one filter-only `log_raw` query.

If the user supplies a service, use it without calling `get_service_profile`, `get_service_environments`, or `did_you_mean`. Create once, keep `dashboard.id`, and do not call create_dashboard again. Use `validate_dashboard` and run each panel's query before approval (log panels: aggregate expr only, short lookback). Prompts: `create_dashboard_guide`, `dashboard_examples`, `query_guide`. See `last9://reference/tool_recipes`.

## When to use
No id yet.

## When not to use
- Refine targeted panels: `patch_dashboard`
- Replace an existing dashboard: `update_dashboard`

## Pairs well with
- `validate_dashboard`
- `patch_dashboard` (edit panels by the returned id)

## Output shape
Dashboard with id.

## Known traps
On a timeout or connection error the create may or may not have been applied; check by name with list_dashboards before retrying.
