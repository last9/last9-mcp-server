Use only to restructure most of a dashboard: full replacement: existing dashboard id, same panel/query shape as create_dashboard. Omitted panels removed; do not call create_dashboard.

`log_json`: `window_aggregate` + `window`; plain `aggregate` stage does not satisfy the API's timeslice requirement.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`

## Output shape
Dashboard.

Readonly system dashboards return an error. `dashboard is locked`: `created_by`/admin: `set_dashboard_lock` or `create_dashboard`.
