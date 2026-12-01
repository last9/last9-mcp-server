Create one net-new dashboard. When the user provides only a name, use `panels: []`. Panels use `layout: {x, y, w, h}`; queries use `legend: {type, value}`. Do not use `gridPos` or a panel-level `type`. For `log_json` line, timeseries, or bar panels, use exactly one time-windowed aggregate; grouping by service or environment does not replace the window.

Example: [{"type":"filter","query":{"$and":[{"$eq":["ServiceName","checkout"]},{"$eq":["resources['deployment.environment']","prod"]}]}},{"type":"window_aggregate","function":{"$count":[]},"as":"count","window":["1","minutes"]}]. For log panels: aggregate expr only, short lookback.

Create once, keep `dashboard.id`, and do not call create_dashboard again. Validate first. Full panel and query shapes live in `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, and `last9://reference/query_guide`.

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
