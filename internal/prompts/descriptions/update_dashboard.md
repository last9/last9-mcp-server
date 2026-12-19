Use only to restructure most of a dashboard: full replacement of the existing dashboard id, with the same panel/query shape as create_dashboard. Omissions remove panels; do not call create_dashboard.

Use `window_aggregate` for log charts; a plain `aggregate` stage does not satisfy the API's timeslice requirement.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`

Readonly system dashboards return an error. For `dashboard is locked`, ask `created_by` to use `set_dashboard_lock`.
