Use only to restructure most of a dashboard: full replacement by existing dashboard id, same panel/query shape as create_dashboard. Omitted panels are removed; do not call create_dashboard to refine it.

On line, timeseries and bar panels `log_json` needs `window_aggregate`, not a plain `aggregate`.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`

## Output shape
Replaced dashboard.

Validate first. Shapes: `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, `last9://reference/query_guide`.

Readonly system dashboards return an error. Call get_dashboard first, never in the same turn. If it shows `locked=true` (or `dashboard is locked`), STOP: ask `created_by` or an org admin to unlock via `set_dashboard_lock`, or copy via `create_dashboard`.