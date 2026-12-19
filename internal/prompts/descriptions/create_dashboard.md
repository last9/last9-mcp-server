Create net-new. With only a name, use `panels: []`. Never use `gridPos` or panel-level `type`. For log panels: aggregate expr only, short lookback; charts require `window_aggregate`, not plain `aggregate`. Create once; keep dashboard.id.

Before approval, use validate_dashboard and test each panel's query. Read prompts `create_dashboard_guide`, `dashboard_examples`, `query_guide`.

## When to use
No id.

## When not to use
- Refine targeted panels: `patch_dashboard`
- Full replacement: `update_dashboard`

## Pairs well with
- `validate_dashboard` (check before approval)
- `patch_dashboard` (refine the returned id)

## Output shape
Dashboard and id.

## Known traps
After a connection failure, check by name with list_dashboards before retrying.
