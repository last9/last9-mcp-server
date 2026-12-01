Create one net-new dashboard. When the user provides only a name, use `panels: []`. Panels use `layout: {x, y, w, h}`; queries use `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`. For `log_json` line, timeseries, or bar panels, use exactly one `window_aggregate` with `window`; a plain `aggregate` stage does not satisfy the API's timeslice requirement, and grouping by service or environment does not replace the window.

Example: [{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]},{"$eq":["resources['deployment.environment']","prod"]}]}},{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["1","minutes"]}]. For log panels: aggregate expr only, short lookback.

If the user supplies a service, use it without calling `get_service_profile`, `get_service_environments`, or `did_you_mean`. Create once, keep `dashboard.id`, and do not call create_dashboard again. Refine targeted panels with `patch_dashboard`; use `update_dashboard` for full replacement. Use `validate_dashboard` and run each panel's query before approval. Read prompts `create_dashboard_guide`, `dashboard_examples`, and `query_guide`; they are also available at `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, and `last9://reference/query_guide`. Read `last9://reference/tool_recipes` for lifecycle routing.

## When to use
Build a net-new dashboard with no id.

## When not to use
- Edit panels of an existing dashboard: `patch_dashboard`
- Replace an existing dashboard: `update_dashboard`

## Pairs well with
- `validate_dashboard`
- `patch_dashboard` (edit panels by the returned id)

## Output shape
The created dashboard including its id.

## Known traps
On a timeout or connection error the create may or may not have been applied; check by name with list_dashboards before retrying.
