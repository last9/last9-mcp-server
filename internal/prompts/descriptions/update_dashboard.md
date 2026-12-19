Use only to restructure most of a dashboard: full replacement; existing dashboard id; same panel/query shape as create_dashboard; do not call create_dashboard.

A plain `aggregate` stage does not satisfy the API's timeslice requirement.

Readonly system dashboards return an error: "dashboard is locked" includes created_by; use `set_dashboard_lock`.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`
